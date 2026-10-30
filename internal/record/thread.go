package record

import (
	"bytes"
	"net/http"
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

	// signalWindow is how much of each end of a body is searched for the fields
	// that give a side request away. Bodies run to megabytes and this is on the
	// way out to the model, but the agents put these fields at the ends: Claude
	// Code last, after messages, and Codex first.
	signalWindow = 16 << 10
	// sideMaxTokens is the most a side request asks for: quota probes ask for 1.
	// A conversation asks for tens of thousands.
	sideMaxTokens = 4096
)

// classify says which thread a model call belongs to, from its headers and a
// glance at its body. Subagents name themselves in a header. Side requests, such
// as title generation and quota probes, don't: by headers alone they look like
// the main thread. A call with no clear signal is main.
func classify(provider string, h http.Header, body []byte) (event.ThreadID, event.ThreadKind) {
	if id := h.Get("X-Claude-Code-Agent-Id"); id != "" {
		return event.ThreadID(id), event.ThreadSubagent
	}
	thread := mainThread
	if window, _, _ := strings.Cut(h.Get("X-Codex-Window-Id"), ":"); window != "" {
		thread = event.ThreadID(window)
		if h.Get("X-Codex-Parent-Thread-Id") != "" || h.Get("X-Openai-Subagent") != "" {
			return thread, event.ThreadSubagent
		}
	}
	if isSideRequest(provider, body) {
		return thread, event.ThreadSide
	}
	return thread, event.ThreadMain
}

// chainFor picks the request chain a model call is stored in.
func chainFor(call event.ModelCall) event.ThreadID {
	if call.ThreadKind == event.ThreadSide {
		return sideChain
	}
	return call.ThreadID
}

// isSideRequest reads body shape. A conversation streams, and on Anthropic it
// also has tools and room to answer. These are byte searches rather than a parse,
// so a nested key can be mistaken for a top-level one, which at worst calls a
// side request main.
func isSideRequest(provider string, body []byte) bool {
	stream, ok := bodyField(body, "stream")
	if ok && !bytes.HasPrefix(stream, []byte("true")) {
		return true
	}
	// A body larger than the windows can hide the field, so its absence says
	// nothing. Evidence is only ever needed to call a request side.
	if !ok && len(body) <= 2*signalWindow {
		return true
	}
	if provider != ledger.ProviderAnthropic {
		return false
	}
	if value, ok := bodyField(body, "max_tokens"); ok {
		digits := value[:len(value)-len(bytes.TrimLeft(value, "0123456789"))]
		if n, err := strconv.Atoi(string(digits)); err == nil && n <= sideMaxTokens {
			return true
		}
	}
	return !hasTools(body)
}

// bodyField returns what follows a key's colon, searching the end of the body
// first. Quotes inside a JSON string are escaped, so a match is always a key.
func bodyField(body []byte, key string) ([]byte, bool) {
	quoted := []byte(`"` + key + `"`)
	tail := body[max(0, len(body)-signalWindow):]
	if i := bytes.LastIndex(tail, quoted); i >= 0 {
		return afterColon(tail[i+len(quoted):]), true
	}
	head := body[:min(len(body), signalWindow)]
	if i := bytes.Index(head, quoted); i >= 0 {
		return afterColon(head[i+len(quoted):]), true
	}
	return nil, false
}

func afterColon(b []byte) []byte {
	return bytes.TrimLeft(bytes.TrimLeft(bytes.TrimLeft(b, " \t\r\n"), ":"), " \t\r\n")
}

func hasTools(body []byte) bool {
	quoted := []byte(`"tools"`)
	i := bytes.Index(body, quoted)
	return i >= 0 && !bytes.HasPrefix(afterColon(body[i+len(quoted):]), []byte("[]"))
}
