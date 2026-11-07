package benchharness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
)

// FollowUp is the second message of a document task. It is the same in every arm,
// so the arms differ only in what omni tells the model before it answers it.
const FollowUp = "FOLLOW-UP: Is the file ready to send?"

// documentCheckMark opens what omni tells a model its document checks found.
const documentCheckMark = "omni checked the Office files your last turn changed"

// Reactive is a scripted model that hears the guard. Steps are what it does for
// the task, in order. After the follow-up message arrives it does Repair if
// omni's document check has told it about a problem, one step per call, and
// otherwise says it is done. It replays a policy somebody wrote down, so it
// measures what the harness does around a model, not how well a model does.
type Reactive struct {
	Model  string
	Steps  []Step
	Repair []Step
	// Done is what it says when nothing is left to do.
	Done string

	calls atomic.Int64
	// Heard counts calls after the follow-up that had a document check in them.
	Heard atomic.Int64
}

// Calls is how many model calls were served.
func (r *Reactive) Calls() int { return int(r.calls.Load()) }

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// ServeHTTP implements [http.Handler].
func (r *Reactive) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.HasSuffix(req.URL.Path, "/count_tokens") {
		fmt.Fprintf(w, `{"input_tokens":%d}`, len(body)/4)
		return
	}
	var in struct {
		Messages []message `json:"messages"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.calls.Add(1)
	turn, step := r.choose(in.Messages)
	(&Scripted{Model: r.Model}).stream(w, turn, len(body)/4, step)
}

// choose picks the next step from the conversation so far, so a retried call gets
// the same answer. turn is how many assistant messages came before.
func (r *Reactive) choose(msgs []message) (turn int, step Step) {
	follow, lastBefore := -1, -1
	for i, m := range msgs {
		if m.Role == "assistant" {
			turn++
		}
		if follow < 0 && m.Role == "user" && bytes.Contains(m.Content, []byte(FollowUp)) {
			follow = i
		}
	}
	done := Step{Text: r.Done}
	if follow < 0 {
		if turn < len(r.Steps) {
			return turn, r.Steps[turn]
		}
		return turn, done
	}
	for i := follow - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			lastBefore = i
			break
		}
	}
	heard := false
	for _, m := range msgs[lastBefore+1:] {
		if bytes.Contains(m.Content, []byte(documentCheckMark)) {
			heard = true
		}
	}
	after := 0
	for _, m := range msgs[follow+1:] {
		if m.Role == "assistant" {
			after++
		}
	}
	if heard {
		r.Heard.Add(1)
		if after < len(r.Repair) {
			return turn, r.Repair[after]
		}
	}
	return turn, done
}
