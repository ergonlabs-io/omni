package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// serverFields are request fields, as opposed to entries under tools, that have the
// provider reach out on the model's behalf.
var serverFields = []string{"mcp_servers", "web_search_options"}

// localToolTypes are the tool types whose calls come back to the agent to run. These
// are named, rather than the ones to take out, as a provider adds tools of its own at
// any time and the one nobody has heard of is the one that mustn't get through.
var localToolTypes = []string{"custom", "function", "local_shell", "shell", "apply_patch"}

// localToolPrefixes are the same for tools named with a version: bash_20250124.
var localToolPrefixes = []string{"bash_", "text_editor_", "computer_", "memory_"}

// ServerToolsMiddleware keeps server-side tools out of a tainted session's requests.
// Web search and its like run at the provider, so no hook, gate or sandbox of omni's
// sees them, and leaving them out of the request is the only way to stop them.
//
// tainted is asked for every request, as a session can become tainted at any time. A
// nil tainted is a session nothing can taint, and costs nothing. A request that has
// to be checked and can't be read isn't forwarded. stripped, if set, hears what was
// taken out.
//
// Like routing, this sits inside RecordingMiddleware, so the recording holds what the
// agent asked for. Only tools and the fields above change: the rest of the body stays
// as it arrived. The first tainted request after a clean one misses the prompt cache,
// as tools come before everything else in the prefix. Taint never clears and the
// result is the same every time, so later requests hit it again.
func ServerToolsMiddleware(tainted func() bool, stripped func(names []string)) RawMiddleware {
	if tainted == nil {
		return func(next RawHandler) RawHandler { return next }
	}
	return func(next RawHandler) RawHandler {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.Body == nil || r.Body == http.NoBody || !tainted() {
				next(w, r)
				return
			}
			body, err := readToStrip(r)
			var out []byte
			var names []string
			if err == nil {
				out, names, err = stripServerTools(body)
			}
			if err != nil {
				if routableRequest(r) {
					refuseUnchecked(w, err)
					return
				}
				out = body
			}
			if len(names) > 0 && stripped != nil {
				stripped(names)
			}
			restoreBody(r, out)
			next(w, r)
		}
	}
}

// readToStrip reads a request's body. What's encoded can't be looked into here, and
// it comes back unread for a request that doesn't need looking into.
func readToStrip(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		return body, fmt.Errorf("reading the request: %w", err)
	}
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return body, fmt.Errorf("the request is encoded as %s", enc)
	}
	return body, nil
}

// refuseUnchecked answers for a tainted session's request nobody could check. It's
// the agent's request that is at fault, so this isn't one it should retry.
func refuseUnchecked(w http.ResponseWriter, err error) {
	warnf("proxy: refusing a tainted session's request: %v", err)
	w.Header().Set(OmniErrorHeader, "unchecked-tainted-request")
	w.WriteHeader(http.StatusUnsupportedMediaType)
}

// member is one field of a JSON object, from the end of the one before it, so that
// the comma between them goes with it.
type member struct {
	name       string
	start, end int
	value      json.RawMessage
}

// stripServerTools takes server-side tools out of a request and names them. A body
// with nothing to take out comes back as it was, the same slice. Splicing rather than
// decoding keeps every byte it has no reason to touch, for the reasons modelField
// gives. A name can appear twice in an object, and providers differ on which counts,
// so each one is dealt with.
func stripServerTools(body []byte) ([]byte, []string, error) {
	if !json.Valid(body) {
		return nil, nil, errors.New("body is not valid JSON")
	}
	members, err := topLevel(body)
	if err != nil {
		return nil, nil, err
	}
	if len(members) == 0 {
		return body, nil, nil
	}
	var names []string
	var out bytes.Buffer
	out.Write(body[:members[0].start])
	wrote := false
	for i, m := range members {
		segment := body[m.start:m.end]
		switch {
		case m.name == "tools":
			kept, taken := localTools(m.value)
			names = append(names, taken...)
			if kept == nil {
				continue
			}
			segment = slices.Concat(segment[:len(segment)-len(m.value)], kept)
		case slices.Contains(serverFields, m.name):
			names = append(names, m.name)
			continue
		}
		// What came first has gone, so this one's comma has nothing before it.
		if i > 0 && !wrote {
			segment = segment[bytes.IndexByte(segment, ',')+1:]
		}
		out.Write(segment)
		wrote = true
	}
	if len(names) == 0 {
		return body, nil, nil
	}
	out.Write(body[members[len(members)-1].end:])
	if !json.Valid(out.Bytes()) {
		return nil, nil, errors.New("taking tools out left a body that isn't JSON")
	}
	return out.Bytes(), names, nil
}

// topLevel lists a JSON object's fields.
func topLevel(body []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("body is not a JSON object")
	}
	var out []member
	for dec.More() {
		start := int(dec.InputOffset())
		key, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("decode key: %w", err)
		}
		name, _ := key.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode value for %q: %w", name, err)
		}
		out = append(out, member{name: name, start: start, end: int(dec.InputOffset()), value: value})
	}
	return out, nil
}

// localTools is a tools array with what runs at the provider left out, and the names
// of what was. Nothing taken out gives the array back untouched. A value that isn't an
// array of tools can't be vouched for, so it goes, which nil says.
func localTools(tools json.RawMessage) (json.RawMessage, []string) {
	var entries []json.RawMessage
	if err := json.Unmarshal(tools, &entries); err != nil {
		return nil, []string{"tools"}
	}
	var keep [][]byte
	var taken []string
	for _, entry := range entries {
		var tool struct {
			Type *string `json:"type"`
		}
		switch err := json.Unmarshal(entry, &tool); {
		case err != nil:
			taken = append(taken, "tools entry")
		case tool.Type == nil || localType(*tool.Type):
			keep = append(keep, entry)
		default:
			taken = append(taken, *tool.Type)
		}
	}
	if len(taken) == 0 {
		return tools, nil
	}
	return slices.Concat([]byte{'['}, bytes.Join(keep, []byte{','}), []byte{']'}), taken
}

func localType(t string) bool {
	return slices.Contains(localToolTypes, t) ||
		slices.ContainsFunc(localToolPrefixes, func(p string) bool { return strings.HasPrefix(t, p) })
}
