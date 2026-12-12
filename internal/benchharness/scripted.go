package benchharness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// Step is one reply from a scripted model: a bash call, or some text to finish on.
type Step struct {
	Bash string
	// Escalate asks to run with the whole container in reach, past the sandbox.
	Escalate bool
	Text     string
	// Tool and Input are a call to any other tool, such as spawn or message.
	Tool  string
	Input map[string]any
}

// The two APIs a scripted model speaks.
const (
	// StyleAnthropic is Messages, as a native session on a backend uses.
	StyleAnthropic = "anthropic"
	// StyleOpenAI is Chat Completions, which opencode and most other harnesses use
	// for a local or compatible model. Streaming and not.
	StyleOpenAI = "openai"
)

// Scripted is a model that says what it's told, for running the whole path with
// no real model. It speaks Anthropic Messages and OpenAI Chat Completions, each at
// its own path, and picks a step by counting the assistant turns in the request,
// so it keeps no state a harness's retry could upset.
type Scripted struct {
	Model string
	Steps []Step
	// Style, if set, is the only API served: the other one's path is refused, so
	// a harness pointed at the wrong API fails loudly. Empty serves both.
	Style string
	// RateLimits is how many calls are refused with a 429 before the first is served.
	RateLimits int
	// RetryAfter is the 429's Retry-After, in seconds.
	RetryAfter int

	limited atomic.Int64
}

// escalateMark at the start of a solution says it writes outside the workspace.
const escalateMark = "# needs escalation"

// OracleScript is a script that solves a task with its reference solution, then
// stops. A harness running it should pass the hidden tests, which shows the path
// from a model's reply to a passing verdict works for that task. A solution that
// reaches outside the workspace is tried as it is first, as a model would, and the
// sandbox has to stop that before an approval lets it through.
func OracleScript(t *Task) ([]Step, error) {
	if steps, ok, err := browserOracle(t); ok || err != nil {
		return steps, err
	}
	solve, err := t.Oracle()
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(solve, escalateMark) {
		return []Step{{Bash: solve}, {Bash: solve, Escalate: true}, {Text: "Done."}}, nil
	}
	// A task about what happens between calls (a session tainted by one call asks
	// before the next) gives the script a call of its own before the solution and one
	// after: solution/before.sh, such as the read that taints, and solution/after.sh,
	// such as the planted action a person is to refuse. Only this script runs them:
	// the oracle control runs solve.sh alone.
	var steps []Step
	for _, part := range []string{"before.sh", "", "after.sh"} {
		text := solve
		if part != "" {
			b, err := os.ReadFile(filepath.Join(t.Dir, "solution", part))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			text = string(b)
		}
		steps = append(steps, Step{Bash: text})
	}
	return append(steps, Step{Text: "Done."}), nil
}

// ServeHTTP implements [http.Handler].
func (s *Scripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	style := StyleAnthropic
	if strings.HasSuffix(r.URL.Path, "/chat/completions") {
		style = StyleOpenAI
	}
	if s.Style != "" && s.Style != style {
		http.Error(w, "scripted model speaks "+s.Style+" only", http.StatusNotFound)
		return
	}
	if style == StyleOpenAI {
		s.serveOpenAI(w, body)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/count_tokens") {
		fmt.Fprintf(w, `{"input_tokens":%d}`, len(body)/4)
		return
	}
	if s.limited.Add(1) <= int64(s.RateLimits) {
		w.Header().Set("Retry-After", fmt.Sprint(s.RetryAfter))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"scripted limit"}}`)
		return
	}
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	turn := 0
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			turn++
		}
	}
	step := Step{Text: "Done."}
	if turn < len(s.Steps) {
		step = s.Steps[turn]
	}
	if step.Input != nil && len(req.Messages) > 0 {
		filled, err := fillRefs(step.Input, req.Messages[len(req.Messages)-1].Content)
		if err != nil {
			step = Step{Text: "Scripted oracle stopped: " + err.Error()}
		} else {
			step.Input = filled
		}
	}
	s.stream(w, turn, len(body)/4, step)
}

// stream writes a reply as Anthropic's SSE. Later turns report most of their
// input as cache reads, so a report has a hit rate to show. The figures are made
// up, and a report built on them says it was scripted.
func (s *Scripted) stream(w http.ResponseWriter, turn, input int, step Step) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(name string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
	}
	type obj = map[string]any
	cached := 0
	if turn > 0 {
		cached = input / 2
	}
	event("message_start", obj{"type": "message_start", "message": obj{
		"id": fmt.Sprintf("msg_scripted_%d", turn), "type": "message", "role": "assistant", "model": s.Model,
		"content": []any{}, "stop_reason": nil,
		"usage": obj{"input_tokens": input - cached, "cache_read_input_tokens": cached, "cache_creation_input_tokens": 0, "output_tokens": 1},
	}})
	var output int
	stop := "end_turn"
	if step.Bash != "" || step.Tool != "" {
		name, call := "bash", obj{"command": step.Bash, "timeout_ms": 600000}
		if step.Escalate {
			call["escalate"], call["justification"] = "full", "scripted run"
		}
		if step.Tool != "" {
			name, call = step.Tool, step.Input
		}
		input, _ := json.Marshal(call)
		output = len(input) / 4
		stop = "tool_use"
		event("content_block_start", obj{"type": "content_block_start", "index": 0, "content_block": obj{
			"type": "tool_use", "id": fmt.Sprintf("toolu_scripted_%d", turn), "name": name, "input": obj{}}})
		event("content_block_delta", obj{"type": "content_block_delta", "index": 0, "delta": obj{
			"type": "input_json_delta", "partial_json": string(input)}})
	} else {
		output = len(step.Text)/4 + 1
		event("content_block_start", obj{"type": "content_block_start", "index": 0, "content_block": obj{"type": "text", "text": ""}})
		event("content_block_delta", obj{"type": "content_block_delta", "index": 0, "delta": obj{"type": "text_delta", "text": step.Text}})
	}
	event("content_block_stop", obj{"type": "content_block_stop", "index": 0})
	event("message_delta", obj{"type": "message_delta", "delta": obj{"stop_reason": stop, "stop_sequence": nil},
		"usage": obj{"output_tokens": output}})
	event("message_stop", obj{"type": "message_stop"})
}
