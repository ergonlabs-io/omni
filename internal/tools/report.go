package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// CallInfo is how a call shows up in the log, so a client can render it
// without knowing the tool.
type CallInfo struct {
	Kind      event.ToolKind
	Title     string
	Locations []event.Location
	// Browsing says the call drives a browser, so any web address in its input is
	// logged with its query string and fragment taken out (event.ScrubURL), and the
	// text of a browser_type call is replaced by its length. The model's own copy of
	// what it asked for isn't this one.
	Browsing bool
	// LogInput, when set, says how a browsing call's input is logged, as the tool's
	// own InputLogger does: every entry for the call is written through it, not only
	// the first the loop writes.
	LogInput func(json.RawMessage) json.RawMessage
}

// CallItemID is the log item that holds a call. Everything said about the
// call updates this one item, so the latest entry is its state.
func CallItemID(id event.ToolCallID) event.ItemID {
	return event.ItemID("tool:" + id)
}

// Report runs fn with the call on the log: in progress before it starts, then
// its outcome. A tool's own Run goes through here, so a call that fails on
// bad input is on the log too. With no Sink, or one that refuses the call,
// nothing runs, because an unrecorded call must not happen.
func Report(call Call, env Env, info CallInfo, fn func() (Result, error)) (Result, error) {
	return reportProcess(call, env, info, func(func(event.ProcessRef) error) (Result, error) { return fn() })
}

// reportProcess is Report for a tool that starts a process. fn calls started with
// what it started, which is on the log when that returns. An error means the
// process must not be left running.
func reportProcess(call Call, env Env, info CallInfo, fn func(started func(event.ProcessRef) error) (Result, error)) (Result, error) {
	if env.Sink == nil {
		return Result{}, fmt.Errorf("tools: %s: no sink to report to", call.Name)
	}
	item := event.ToolCall{
		ToolCallID:  call.ID,
		Tool:        call.Name,
		ToolKind:    info.Kind,
		Title:       info.Title,
		Locations:   info.Locations,
		Status:      event.ToolInProgress,
		RawInput:    rawInput(call.Input),
		StartedAtMs: time.Now().UnixMilli(),
	}
	if info.Browsing {
		// Text typed into a page is a person's or a model's own, and may be a secret:
		// it is withheld here, before the driver has judged the field (BR-44).
		if info.LogInput != nil {
			item.RawInput = info.LogInput(item.RawInput)
		} else {
			item.RawInput = event.ScrubJSON(event.WithholdTypedCall(item.RawInput))
		}
		item.Title = event.ScrubURLs(item.Title)
	}
	emit := func() error {
		return env.Sink.Emit(event.Item{ID: CallItemID(call.ID), Version: event.Version, Body: item})
	}
	if err := emit(); err != nil {
		return Result{}, fmt.Errorf("tools: %s: the call could not be logged, so it did not run: %w", call.Name, err)
	}

	res, err := fn(func(ref event.ProcessRef) error {
		item.Process = &ref
		return emit()
	})

	done := time.Now().UnixMilli()
	item.CompletedAtMs = &done
	item.RawOutput = res.Output
	item.Status = callStatus(res, err)
	if item.Status == event.ToolCompleted {
		item.Images, item.Seen = res.Images, res.Seen
	}
	if res.Capture {
		item.RawOutput = keepCapture(&item, res.Output, env.Captures)
	}
	return res, errors.Join(err, emit())
}

// keepCapture puts a capture's text in the session's captures and says what the log
// holds in its place. Whatever happens, the text itself isn't that.
func keepCapture(item *event.ToolCall, output json.RawMessage, store *CaptureStore) json.RawMessage {
	if len(output) == 0 {
		return output
	}
	ref, err := store.Keep(output)
	if err != nil {
		return uncapturedNote(len(output), err)
	}
	item.Capture = &ref
	return captureNote(ref)
}

func callStatus(res Result, err error) event.ToolStatus {
	switch {
	case res.Unknown:
		return event.ToolUnknown
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return event.ToolCancelled
	case err != nil, res.IsError:
		return event.ToolFailed
	}
	return event.ToolCompleted
}

// rawInput makes input safe to log. Arguments cut off mid-stream aren't JSON,
// and an item holding them could never be marshalled, so they go in as a
// string.
func rawInput(input json.RawMessage) json.RawMessage {
	if len(input) == 0 || json.Valid(input) {
		return input
	}
	quoted, err := json.Marshal(string(input))
	if err != nil {
		return nil
	}
	return quoted
}

// decode reads a call's arguments. Unknown fields are refused so a mistyped
// option is an error the model can fix, not an option that silently does
// nothing. A number or true/false sent as a string ("10", "true") is read as what
// was meant, for the integer and boolean fields of the struct, as models send
// those often. Anything else that doesn't fit is refused in a line that names the
// field and what it has to be.
func decode(input json.RawMessage, v any) error {
	err := decodeStrict(input, v)
	var bad *json.UnmarshalTypeError
	if !errors.As(err, &bad) {
		if err != nil {
			return fmt.Errorf("invalid arguments: %w", err)
		}
		return nil
	}
	if fixed, ok := unquoteScalars(input, v); ok {
		if err2 := decodeStrict(fixed, v); err2 == nil {
			return nil
		} else if !errors.As(err2, &bad) {
			return fmt.Errorf("invalid arguments: %w", err2)
		}
	}
	return fmt.Errorf("invalid arguments: %s must be %s, not %s", bad.Field, typeWords(bad.Type), valueWords(bad.Value))
}

func decodeStrict(input json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(input)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// unquoteScalars rewrites the top-level string values that stand for an integer
// or a boolean field of v. ok is false if there was nothing to rewrite.
func unquoteScalars(input json.RawMessage, v any) (json.RawMessage, bool) {
	rt := reflect.TypeOf(v)
	if rt == nil || rt.Kind() != reflect.Pointer || rt.Elem().Kind() != reflect.Struct {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return nil, false
	}
	kinds := map[string]reflect.Kind{}
	for i := 0; i < rt.Elem().NumField(); i++ {
		f := rt.Elem().Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		kinds[name] = f.Type.Kind()
	}
	changed := false
	for name, raw := range fields {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			continue
		}
		s = strings.TrimSpace(s)
		switch kinds[name] {
		case reflect.Int:
			if n, err := strconv.Atoi(s); err == nil {
				fields[name], changed = json.RawMessage(strconv.Itoa(n)), true
			}
		case reflect.Bool:
			if s == "true" || s == "false" {
				fields[name], changed = json.RawMessage(s), true
			}
		}
	}
	if !changed {
		return nil, false
	}
	out, err := json.Marshal(fields)
	return out, err == nil
}

func typeWords(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Int, reflect.Int64:
		return "a whole number"
	case reflect.Bool:
		return "true or false"
	case reflect.String:
		return "a string"
	case reflect.Slice:
		return "a list"
	}
	return "an object"
}

// valueWords turns encoding/json's name for a value ("string", "number 1.5") into
// what a model reads back.
func valueWords(v string) string {
	kind, rest, _ := strings.Cut(v, " ")
	switch kind {
	case "string":
		return "a string"
	case "number":
		if rest != "" {
			return rest
		}
		return "a number"
	case "bool":
		return "true or false"
	case "array":
		return "a list"
	case "object":
		return "an object"
	}
	return v
}

// success encodes v as a tool's output.
func success(v any) (Result, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return Result{}, err
	}
	return Result{Output: out}, nil
}

// failure is an error the model gets to read and act on, as opposed to a Go
// error from Run, which means the call itself broke down.
func failure(format string, args ...any) (Result, error) {
	res, err := success(struct {
		Error string `json:"error"`
	}{fmt.Sprintf(format, args...)})
	res.IsError = true
	return res, err
}

func title(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	const maxTitle = 120
	if len(line) > maxTitle {
		return cutRune(line[:maxTitle]) + "…"
	}
	return line
}

func plural(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.FormatInt(n, 10) + " " + noun + "s"
}
