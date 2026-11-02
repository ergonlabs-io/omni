package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// Everything a server sends passes through here before the SDK decodes it. The SDK
// trusts what it's given in places: null in a sampling request's messages panics on
// a goroutine of its own, and nothing outside it can recover that, so one message
// from any server could otherwise end the daemon. That kind of thing has to stop
// before a decoder sees it. The rule is broad on purpose. A request from a server, a
// notification and an input request have no business holding a null anywhere, so
// none of them get to hold one.

// noParams are the methods a server can send with no params. The SDK reads params
// for anything else without checking they came.
var noParams = map[string]bool{
	"ping": true, "roots/list": true,
	"notifications/tools/list_changed": true, "notifications/prompts/list_changed": true,
	"notifications/resources/list_changed": true, "notifications/subscriptions/acknowledged": true,
}

// harmless looks over one message. It returns the message to pass on, which is the
// same one unless it had to be replaced, and whether to pass anything at all. A
// request is dropped, as there's no reply to it worth sending. A result that can't
// be trusted becomes an error for whoever is waiting on it.
func harmless(raw []byte) ([]byte, bool) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method json.RawMessage `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(bytes.TrimSpace(raw), &m) != nil {
		return raw, true // not a message, which the SDK can refuse by itself
	}
	if len(m.Method) > 0 {
		var method string
		if json.Unmarshal(m.Method, &method) != nil {
			return nil, false
		}
		if len(m.Params) == 0 {
			return raw, noParams[method]
		}
		return raw, bytes.HasPrefix(bytes.TrimSpace(m.Params), []byte("{")) && !hasNull(m.Params)
	}
	if !bytes.Contains(m.Result, []byte("inputRequests")) {
		return raw, true
	}
	var result struct {
		InputRequests json.RawMessage `json:"inputRequests"`
	}
	if json.Unmarshal(m.Result, &result) != nil || (len(result.InputRequests) > 0 && !wellFormedInput(result.InputRequests)) {
		replaced, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID,
			"error": &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the server's request for input was malformed"}})
		return replaced, err == nil
	}
	return withParams(raw), true
}

// withParams gives each request for input that came without params an empty set. The
// spec lets roots/list leave them out, and the SDK fails the whole result if one does.
func withParams(raw []byte) []byte {
	var message map[string]json.RawMessage
	var result map[string]json.RawMessage
	var requests map[string]map[string]json.RawMessage
	if json.Unmarshal(raw, &message) != nil || json.Unmarshal(message["result"], &result) != nil ||
		json.Unmarshal(result["inputRequests"], &requests) != nil {
		return raw
	}
	added := false
	for _, r := range requests {
		if _, ok := r["params"]; !ok {
			r["params"] = json.RawMessage("{}")
			added = true
		}
	}
	if !added {
		return raw
	}
	inputs, err := json.Marshal(requests)
	if err != nil {
		return raw
	}
	result["inputRequests"] = inputs
	if message["result"], err = json.Marshal(result); err != nil {
		return raw
	}
	out, err := json.Marshal(message)
	if err != nil {
		return raw
	}
	return out
}

// wellFormedInput checks requests for input the way harmless checks a request.
func wellFormedInput(raw []byte) bool {
	if hasNull(raw) {
		return false
	}
	var requests map[string]struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(raw, &requests) != nil {
		return false
	}
	for _, r := range requests {
		if len(r.Params) == 0 && !noParams[r.Method] {
			return false
		}
	}
	return true
}

// hasNull reports whether JSON holds a null at any depth. JSON too deep to read counts.
func hasNull(raw []byte) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return true
	}
	return nullIn(v)
}

func nullIn(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case []any:
		for _, item := range v {
			if nullIn(item) {
				return true
			}
		}
	case map[string]any:
		for _, item := range v {
			if nullIn(item) {
				return true
			}
		}
	}
	return false
}

// watchedBody passes an event stream through, whole events at a time. Consecutive
// data lines make one message however they're split, so that's what gets looked at:
// a message can't be broken up to get past this.
type watchedBody struct {
	in      *bufio.Reader
	closer  io.Closer
	message func([]byte) []byte
	group   [][]byte
	size    int
	pending bytes.Buffer
	failed  error
}

func (w *watchedBody) Read(p []byte) (int, error) {
	for w.pending.Len() == 0 {
		if w.failed != nil {
			w.flush()
			if w.pending.Len() == 0 {
				return 0, w.failed
			}
			break
		}
		line, err := w.in.ReadBytes('\n')
		if err != nil {
			w.failed = err
		}
		if len(line) > 0 {
			w.line(line)
		}
	}
	return w.pending.Read(p)
}

func (w *watchedBody) line(line []byte) {
	key, value, _ := bytes.Cut(bytes.TrimRight(line, "\r\n"), []byte(":"))
	if string(key) != "data" {
		w.flush()
		w.pending.Write(line)
		return
	}
	if w.size += len(value); w.size > maxMessage {
		w.failed = errors.New("the server sent a message over the size limit")
		w.group = nil
		return
	}
	w.group = append(w.group, bytes.TrimPrefix(value, []byte(" ")))
}

func (w *watchedBody) flush() {
	if len(w.group) == 0 {
		return
	}
	out := w.message(bytes.Join(w.group, []byte("\n")))
	w.group, w.size = nil, 0
	if out == nil {
		return
	}
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		fmt.Fprintf(&w.pending, "data: %s\n", line)
	}
}

func (w *watchedBody) Close() error { return w.closer.Close() }

// watch puts a response under the filter. tasks is set for a request that can come
// back as a task handle, and follows one. A failed task ends its stream.
func watch(ctx context.Context, resp *http.Response, tasks *follower) error {
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var failure error
	message := func(raw []byte) []byte {
		clean, keep := harmless(raw)
		if !keep {
			return nil
		}
		if tasks == nil {
			return clean
		}
		id, handle, ok := handleIn(clean)
		if !ok {
			return clean
		}
		final, err := safely(func() ([]byte, error) { return tasks.finish(ctx, id, handle) })
		if err != nil {
			failure = err
			return nil
		}
		return final
	}
	if kind == "text/event-stream" {
		body := &watchedBody{in: bufio.NewReaderSize(resp.Body, 64<<10), closer: resp.Body, message: func(raw []byte) []byte {
			out := message(raw)
			return out
		}}
		resp.Body = body
		return nil
	}
	if strings.HasPrefix(kind, "text/") {
		return nil // an error page, for the SDK to report
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}
	data = message(data)
	if failure != nil {
		return failure
	}
	resp.ContentLength = int64(len(data))
	resp.Header.Del("Content-Length")
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return nil
}
