package record

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

const (
	// mainThread is the top level of an agent that doesn't name its threads.
	mainThread event.ThreadID = "main"
	// sideChain and otherChain keep requests that aren't part of a conversation
	// out of the threads' request chains. A side request is unlike its neighbours,
	// and has no thread of its own to be stored in.
	sideChain  event.ThreadID = "side"
	otherChain event.ThreadID = "other"

	// sideMaxTokens is the most a side request asks for: quota probes ask for 1.
	// A conversation asks for tens of thousands.
	sideMaxTokens = 4096
)

// classify says which thread a model call belongs to, from its headers and a
// look at its body. Subagents name themselves in a header, and need no look.
// Side requests, such as title generation and quota probes, don't: by headers
// alone they look like the main thread.
//
// A body that can't be read as JSON can't be told from either, so it is filed as
// a side request, which keeps it out of the main chain, and readable is false so
// the caller flags the call rather than leave the guess unmarked.
func classify(provider string, h http.Header, body []byte) (thread event.ThreadID, kind event.ThreadKind, readable bool) {
	if id := h.Get("X-Claude-Code-Agent-Id"); id != "" {
		return event.ThreadID(id), event.ThreadSubagent, true
	}
	thread = mainThread
	if window, _, _ := strings.Cut(h.Get("X-Codex-Window-Id"), ":"); window != "" {
		thread = event.ThreadID(window)
		if h.Get("X-Codex-Parent-Thread-Id") != "" || h.Get("X-Openai-Subagent") != "" {
			return thread, event.ThreadSubagent, true
		}
	}
	side, readable := isSideRequest(provider, body)
	switch {
	case !readable:
		return thread, event.ThreadSide, false
	case side:
		return thread, event.ThreadSide, true
	}
	return thread, event.ThreadMain, true
}

// chainFor picks the request chain a model call is stored in.
func chainFor(call event.ModelCall) event.ThreadID {
	if call.ThreadKind == event.ThreadSide {
		return sideChain
	}
	return call.ThreadID
}

// requestShape is what a request's top-level fields say about what it is for.
type requestShape struct {
	streams   bool  // "stream" is true
	hasStream bool  // "stream" is there at all
	maxTokens int   // "max_tokens", or -1 when absent or not a whole number
	hasTools  bool  // "tools" is a non-empty array
	err       error // the body could not be read as a JSON object
}

// readShape walks body's JSON one token at a time, taking only top-level keys:
// a "stream" or "tools" inside a message, a tool's schema or a string is
// somebody else's field. It stops as soon as it has every field provider needs,
// which for Codex is the first key and for Claude Code is the last.
func readShape(provider string, body []byte) requestShape {
	shape := requestShape{maxTokens: -1}
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil {
		shape.err = err
		return shape
	} else if tok != json.Delim('{') {
		shape.err = errors.New("the body is not a JSON object")
		return shape
	}
	anthropic := provider == ledger.ProviderAnthropic
	var sawStream, sawMax, sawTools bool
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			shape.err = err
			return shape
		}
		key, _ := tok.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			shape.err = err
			return shape
		}
		switch key {
		case "stream":
			sawStream, shape.hasStream = true, true
			shape.streams = string(bytes.TrimSpace(value)) == "true"
		case "max_tokens":
			sawMax = true
			if n, err := strconv.Atoi(string(bytes.TrimSpace(value))); err == nil {
				shape.maxTokens = n
			}
		case "tools":
			sawTools = true
			shape.hasTools = !slices.Contains([]string{"[]", "null"}, string(bytes.TrimSpace(value)))
		}
		if sawStream && (!anthropic || sawMax && sawTools) {
			return shape
		}
	}
	if _, err := dec.Token(); err != nil {
		shape.err = err
	}
	return shape
}

// isSideRequest reads body shape. A conversation streams, and on Anthropic it
// also has tools and room to answer. The second result is false when the body
// could not be read, in which case the first says nothing.
func isSideRequest(provider string, body []byte) (side, readable bool) {
	shape := readShape(provider, body)
	if shape.err != nil {
		return false, false
	}
	if !shape.streams {
		return true, true
	}
	if provider != ledger.ProviderAnthropic {
		return false, true
	}
	if shape.maxTokens >= 0 && shape.maxTokens <= sideMaxTokens {
		return true, true
	}
	return !shape.hasTools, true
}
