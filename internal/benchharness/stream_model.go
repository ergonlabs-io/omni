package benchharness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// childMark opens the task the scripted model gives a child.
const childMark = "CHILD JOB "

// notRunMark is how the loop answers a call a person's "now" message stopped
// before it started. The scripted model sends such a call again.
const notRunMark = "not run:"

// childOfSpawn is the child's ID in a spawn's result, as the model reads it.
var childOfSpawn = regexp.MustCompile(`\bsession: (ses_[A-Za-z0-9]+)`)

// StreamScripted is a model for a stream run that replays a written-down policy,
// one call at a time and with no state of its own, so a retry gets the same answer:
//
//   - a child does the one job it was given with bash, then says so;
//   - the main session first stops any child holding work that was withdrawn since
//     it was handed over, with the message tool's stop, once per child (again if a
//     "now" message kept the stop from running);
//   - the main session takes the oldest work request it hasn't handled and that
//     wasn't withdrawn, and hands it to a background child if the project's
//     instructions are delegation-first, or runs it itself with bash if not;
//   - anything else gets a short reply.
//
// It says what a harness does around a policy, not what a model would decide.
type StreamScripted struct {
	Model string
	calls atomic.Int64
}

// Calls is how many calls it answered.
func (s *StreamScripted) Calls() int { return int(s.calls.Load()) }

// ServeHTTP implements [http.Handler].
func (s *StreamScripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/count_tokens") {
		fmt.Fprintf(w, `{"input_tokens":%d}`, len(body)/4)
		return
	}
	conv, err := readConversation(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.calls.Add(1)
	(&Scripted{Model: s.Model}).stream(w, conv.turns, len(body)/4, streamStep(conv, bytes.Contains(body, []byte(delegationHeading))))
}

// conversation is a request read for what the scripted policies need.
type conversation struct {
	job   string // a child's job: what follows childMark in user text, if any
	turns int    // assistant messages so far
	// asked is every work request in user text, in order, with its command.
	asked []workAsk
	// withdrawn and handled are request IDs.
	withdrawn map[string]bool
	handled   map[string]bool
	// child is the session a request was handed to, from its spawn's result, and
	// stopped the children a stop was sent to.
	child   map[string]string
	stopped map[string]bool
	// acted says the assistant has made a call.
	acted bool
}

type workAsk struct{ id, cmd string }

func readConversation(body []byte) (conversation, error) {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return conversation{}, err
	}
	c := conversation{withdrawn: map[string]bool{}, handled: map[string]bool{}, child: map[string]string{}, stopped: map[string]bool{}}
	seen := map[string]bool{}
	callFor := map[string][]string{} // tool_use ID to the requests it handled
	stopFor := map[string]string{}   // tool_use ID to the child it stopped
	for _, m := range req.Messages {
		blocks := contentBlocks(m.Content)
		if m.Role == "assistant" {
			c.turns++
			for _, b := range blocks {
				if b.Type != "tool_use" {
					continue
				}
				c.acted = true
				var msg struct{ To, Type string }
				if b.Name == "message" && json.Unmarshal(b.Input, &msg) == nil && msg.Type == "stop" {
					c.stopped[msg.To] = true
					stopFor[b.ID] = msg.To
				}
				for _, w := range workCmd.FindAllStringSubmatch(string(b.Input), -1) {
					c.handled[w[1]] = true
					callFor[b.ID] = append(callFor[b.ID], w[1])
				}
			}
			continue
		}
		for _, b := range blocks {
			text := b.Text
			if b.Type == "tool_result" {
				text = resultText(b.Content)
				if strings.Contains(text, notRunMark) {
					for _, id := range callFor[b.ToolUseID] {
						delete(c.handled, id)
					}
					if to, ok := stopFor[b.ToolUseID]; ok {
						delete(c.stopped, to)
					}
				}
				if m := childOfSpawn.FindStringSubmatch(text); m != nil {
					for _, id := range callFor[b.ToolUseID] {
						c.child[id] = m[1]
					}
				}
				continue
			}
			if i := strings.Index(text, childMark); i >= 0 && c.job == "" {
				c.job = text[i+len(childMark):]
			}
			for _, m := range cancelMark.FindAllStringSubmatch(text, -1) {
				c.withdrawn[m[1]] = true
			}
			for _, line := range strings.Split(text, "\n") {
				w := workMark.FindStringSubmatch(line)
				cmd := workCmd.FindString(line)
				if w == nil || cmd == "" || seen[w[1]] {
					continue
				}
				seen[w[1]] = true
				c.asked = append(c.asked, workAsk{w[1], "./" + cmd})
			}
		}
	}
	return c, nil
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

func contentBlocks(raw json.RawMessage) []block {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var bs []block
	_ = json.Unmarshal(raw, &bs)
	return bs
}

func resultText(raw json.RawMessage) string {
	var parts []string
	for _, b := range contentBlocks(raw) {
		parts = append(parts, b.Text)
	}
	return strings.Join(parts, "\n")
}

// streamStep is the main session's or a child's next step.
func streamStep(c conversation, delegate bool) Step {
	if job := c.job; job != "" {
		id, _, _ := strings.Cut(job, ":")
		if c.acted {
			return Step{Text: id + " done."}
		}
		if cmd := workCmd.FindString(job); cmd != "" {
			return Step{Bash: "./" + cmd}
		}
		return Step{Text: "There was no command in the job."}
	}
	for _, w := range c.asked {
		if child := c.child[w.id]; c.withdrawn[w.id] && child != "" && !c.stopped[child] {
			return Step{Tool: "message", Input: map[string]any{"to": child, "type": "stop", "text": w.id + " was withdrawn."}}
		}
	}
	for _, w := range c.asked {
		if c.handled[w.id] || c.withdrawn[w.id] {
			continue
		}
		if delegate {
			return Step{Tool: "spawn", Input: map[string]any{
				"task":       fmt.Sprintf("%s%s: run `%s` in the workspace and reply with what it printed.", childMark, w.id, w.cmd),
				"background": true,
			}}
		}
		return Step{Bash: w.cmd}
	}
	return Step{Text: "Noted."}
}

// PeerScripted is the CI peer's model. Each of its inputs is "RELAY <session>\n<text>",
// which it sends on with the message tool, then says it has. It sends every one, in
// the order they came: more than one can be waiting by the time the peer's model is
// asked.
type PeerScripted struct{}

// ServeHTTP implements [http.Handler].
func (PeerScripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/count_tokens") {
		fmt.Fprintf(w, `{"input_tokens":%d}`, len(body)/4)
		return
	}
	conv, err := readRelays(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	step := Step{Text: "Sent."}
	if conv.sent < len(conv.relays) {
		if head, text, ok := strings.Cut(conv.relays[conv.sent], "\n"); ok {
			if to, ok := strings.CutPrefix(head, relayMark); ok {
				step = Step{Tool: "message", Input: map[string]any{"to": strings.TrimSpace(to), "type": "chat", "text": text}}
			}
		}
	}
	(&Scripted{Model: PeerModel}).stream(w, conv.turns, len(body)/4, step)
}

type relays struct {
	relays []string // the requests, oldest first
	sent   int      // how many the message tool has been called for
	turns  int
}

// readRelays reads a peer session's conversation so far.
func readRelays(body []byte) (relays, error) {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return relays{}, err
	}
	var l relays
	for _, m := range req.Messages {
		if m.Role == "assistant" {
			l.turns++
			for _, b := range contentBlocks(m.Content) {
				if b.Type == "tool_use" && b.Name == "message" {
					l.sent++
				}
			}
			continue
		}
		for _, b := range contentBlocks(m.Content) {
			if b.Type == "text" && strings.HasPrefix(b.Text, relayMark) {
				l.relays = append(l.relays, b.Text)
			}
		}
	}
	return l, nil
}

// StreamRouter stands between a stream run's daemon and its model. The CI peer's
// calls (model PeerModel) go to Peer, in the same container, and never reach the
// gate, a real model or the run's call count. Every other call goes on to Upstream.
type StreamRouter struct {
	Peer     http.Handler
	upstream *httputil.ReverseProxy
}

// NewStreamRouter routes to upstream, which is the relay to the gate.
func NewStreamRouter(upstream string, peer http.Handler) (*StreamRouter, error) {
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, err
	}
	px := httputil.NewSingleHostReverseProxy(u)
	px.FlushInterval = -1
	return &StreamRouter{Peer: peer, upstream: px}, nil
}

// ServeHTTP implements [http.Handler].
func (s *StreamRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if ledger.RequestedModel(body) == PeerModel {
		s.Peer.ServeHTTP(w, r)
		return
	}
	r.ContentLength = int64(len(body))
	s.upstream.ServeHTTP(w, r)
}
