package firstparty

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A pane is a person watching a project's browser, as the desktop app's browser pane
// does. It is the daemon's, on that person's behalf: the app never reaches a
// server. A pane doesn't take a session's turn with the browser, so it never blocks
// the agent, and the agent never blocks it. While one is open the browser stays up.
//
// What a pane sees comes from the server's /frames path, a stream of the screencast
// and of what the tabs are. What it does goes through omni_pane, a tool the server
// doesn't list. A person going somewhere carries the pane's own lease token, so the
// agent has to read the page again afterwards. Looking, and taking over, don't.

// framesPath is where a browser server streams frames, behind the same guard as /mcp.
const framesPath = "/frames"

// paneTool is the server's tool for a person's own steps, which it doesn't list.
const paneTool = "omni_pane"

// paneTimeout bounds one of a person's steps, a navigation's start included.
const paneTimeout = 20 * time.Second

// StepPhase is where an agent's step is.
type StepPhase string

const (
	StepAsking  StepPhase = "asking"  // waiting for a person's yes
	StepRunning StepPhase = "running" // being taken
	StepDone    StepPhase = "done"
	StepFailed  StepPhase = "failed" // refused or failed
)

// Step is an agent's browser step, as a pane shows it. Every field is the daemon's:
// the action is the one the policy judged, and the point is where on the frame the
// element was when it was planned. Nothing in it is a page's or a model's words.
type Step struct {
	Action event.Action
	Tool   string
	Phase  StepPhase
	Point  *Point
	At     time.Time
}

// Point is a place on the browser's viewport, in CSS pixels.
type Point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// Viewer is a pane's hold on its project's browser. Close gives it up.
type Viewer struct {
	l     *Launcher
	key   browserKey
	token string
	wake  chan struct{}
	once  sync.Once
}

// View starts watching a project's browser, running or not. The Launcher is the
// session's view (ForSession, and OnRealModel for a run on a hosted model), so what
// enablement refuses that session it refuses the pane: see Start.
func (l *Launcher) View(name string) (*Viewer, error) {
	if l.Tier(name) == "" {
		return nil, fmt.Errorf("%s isn't a browser", name)
	}
	token, err := random(16)
	if err != nil {
		return nil, err
	}
	v := &Viewer{l: l, key: browserKey{name: name, project: l.scope.Project}, token: "pane-" + token, wake: make(chan struct{}, 1)}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errors.New("omni is stopping")
	}
	if l.watchers[v.key] == nil {
		l.watchers[v.key] = map[*Viewer]struct{}{}
	}
	l.watchers[v.key][v] = struct{}{}
	if b := l.browsers[v.key]; b != nil {
		l.settle(v.key, b)
	}
	return v, nil
}

// signal wakes every pane watching key. The lock is held.
func (l *Launcher) signal(key browserKey) {
	for v := range l.watchers[key] {
		select {
		case v.wake <- struct{}{}:
		default:
		}
	}
}

// Changed has a value whenever what Status says may have changed.
func (v *Viewer) Changed() <-chan struct{} { return v.wake }

// Close stops watching. A browser nobody holds or watches stops after a while.
func (v *Viewer) Close() {
	v.once.Do(func() {
		l := v.l
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.watchers[v.key], v)
		if len(l.watchers[v.key]) == 0 {
			delete(l.watchers, v.key)
		}
		if b := l.browsers[v.key]; b != nil {
			l.settle(v.key, b)
		}
	})
}

// ViewStatus is the browser as the registry has it.
type ViewStatus struct {
	Running  bool
	Starting bool
	// Holder is the session whose turn it is with the browser, empty when none.
	Holder event.SessionID
	// Step is the latest step an agent took in it, if any since it started.
	Step *Step
	// Failure is why it stopped by itself, if it did.
	Failure error
}

// Status is where the browser is now.
func (v *Viewer) Status() ViewStatus {
	l := v.l
	l.mu.Lock()
	defer l.mu.Unlock()
	var out ViewStatus
	if b := l.browsers[v.key]; b != nil {
		out.Starting = b.starting != nil
		out.Running = b.p != nil && !b.p.exited()
		if b.p != nil && !out.Running {
			out.Failure = b.p.Failure()
		}
		if b.holds > 0 {
			out.Holder = b.holder
		}
	}
	if s, ok := l.steps[v.key]; ok {
		out.Step = &s
	}
	return out
}

// Refused says why enablement doesn't allow this browser for the pane's session, or
// nil if it does. A launch is refused the same way.
func (v *Viewer) Refused() error {
	l := v.l
	i := -1
	for j, d := range l.opts.Catalog {
		if d.Name == v.key.name {
			i = j
		}
	}
	if i < 0 {
		return fmt.Errorf("%s isn't one of omni's servers", v.key.name)
	}
	if err := l.refused(l.opts.Catalog[i]); err != nil {
		return err
	}
	for _, name := range l.Enabled() {
		if name == v.key.name {
			return nil
		}
	}
	return fmt.Errorf("omni's browser is turned off: native.first_party_servers in ~/.omni/omni.conf leaves it out. Take that line out, or add %q to it, to turn it back on", v.key.name)
}

// Start launches the browser if it isn't running. It doesn't take a session's turn,
// so a session holding it is no reason to refuse.
func (v *Viewer) Start(ctx context.Context) error {
	_, err := v.start(ctx)
	return err
}

func (v *Viewer) start(ctx context.Context) (*Process, error) {
	l := v.l
	key := v.key
	if l.noBrowser != "" {
		return nil, browserOffError(l.noBrowser)
	}
	l.mu.Lock()
	for {
		if l.closed {
			l.mu.Unlock()
			return nil, errors.New("omni is stopping")
		}
		if l.retiring[key.project] {
			l.mu.Unlock()
			return nil, busyError("This project's browser is being cleared. Try again in a moment.")
		}
		b := l.browsers[key]
		if b == nil {
			b = &shared{}
			l.browsers[key] = b
		}
		if b.starting != nil {
			wait := b.starting
			l.mu.Unlock()
			select {
			case <-wait:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			l.mu.Lock()
			continue
		}
		if b.p != nil && !b.p.exited() {
			p := b.p
			l.mu.Unlock()
			return p, nil
		}
		p, err := l.launchShared(ctx, key, b)
		l.settle(key, b)
		l.mu.Unlock()
		return p, err
	}
}

// running is the browser's process, or nil while it isn't running.
func (v *Viewer) running() *Process {
	l := v.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.browsers[v.key]; b != nil && b.p != nil && !b.p.exited() {
		return b.p
	}
	return nil
}

// ErrNotRunning is a pane's step in a browser that isn't running.
var ErrNotRunning = errors.New("this project's browser isn't running")

// ErrNoAnswer is a step the running browser was sent and didn't answer, or answered
// with something unreadable: nothing says how far it got.
var ErrNoAnswer = errors.New("the browser didn't answer")

// Refusal is the server's own no to a person's step, in words written to be shown.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Do runs one of a person's own steps, such as {"op":"navigate","url":...}, and
// returns the server's answer: an object, which is the browser's tabs for most. A
// browser that isn't running is started for "start", "open" and "navigate", and to
// list or remove its sign-ins, which are in the profile it opens.
//
// For a browser that keeps no sign-ins (see SignIns), a takeover
// ({"op":"hold","on":true}) is refused, and so is a pop-out
// ({"op":"popout"}): a window on the browser's profile is somewhere a person could
// sign in, and the agent would then act with what they left.
func (v *Viewer) Do(ctx context.Context, args map[string]any) (json.RawMessage, error) {
	if err := v.SignIns(); err != nil {
		switch op := args["op"]; {
		case op == "hold" && args["on"] != false:
			return nil, Refusal(TakeoverRefused(err))
		case op == "popout":
			return nil, Refusal(PopOutRefused(err))
		}
	}
	if args["op"] == "hold" {
		// Who the person's typing in a takeover is for is omni's to say, never the
		// pane's: the session holding the browser now, whose takeover it is, or none.
		// With none, what they type is theirs, and no session can send it unshown.
		args = maps.Clone(args)
		args["for"] = v.l.holderToken(v.key)
	}
	ctx, cancel := context.WithTimeout(ctx, paneTimeout)
	defer cancel()
	p := v.running()
	if p == nil {
		switch args["op"] {
		case "start", "open", "navigate", "signins", "signout":
			var err error
			if p, err = v.start(ctx); err != nil {
				return nil, err
			}
		default:
			return nil, ErrNotRunning
		}
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": paneTool, "arguments": args},
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", p.Authorization())
	req.Header.Set(LeaseHeader, v.token)
	client := &http.Client{Transport: p.Transport()}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	defer res.Body.Close()
	var reply struct {
		Result *struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply); err != nil {
		return nil, fmt.Errorf("the browser's answer couldn't be read: %w: %w", ErrNoAnswer, err)
	}
	if reply.Error != nil || reply.Result == nil || len(reply.Result.Content) != 1 || reply.Result.IsError {
		return nil, errors.New("the browser couldn't do that")
	}
	out := json.RawMessage(reply.Result.Content[0].Text)
	var no struct {
		Refusal string `json:"refusal"`
	}
	if json.Unmarshal(out, &no) == nil && no.Refusal != "" {
		return nil, Refusal(no.Refusal)
	}
	return out, nil
}

// SignIns says why this browser keeps no sign-ins, or nil if it keeps what a person
// signs in to in it. A browser that keeps none can't be taken over: see Do.
func (v *Viewer) SignIns() error { return v.l.SignIns(v.key.name) }

// TakeoverRefused is why a person can't take a browser over that keeps no sign-ins,
// in one sentence: the pane shows it as it is.
func TakeoverRefused(why error) string {
	if errors.Is(why, errNoSignIns) {
		return "You can't take over this browser: it starts empty each time and keeps no sign-ins."
	}
	return "You can't take over this browser, as it keeps no sign-ins yet: " + why.Error()
}

// PopOutRefused is why a person can't show a browser that keeps no sign-ins in a
// window, in one sentence.
func PopOutRefused(why error) string {
	if errors.Is(why, errNoSignIns) {
		return "You can't show this browser in a window: it starts empty each time and keeps no sign-ins."
	}
	return "You can't show this browser in a window, as it keeps no sign-ins yet: " + why.Error()
}

// Frames is the browser's stream of frames and tabs, one JSON object a line, until
// ctx ends or the browser stops. Each is a capture: whoever reads it hands it to the
// person watching and keeps none of it.
func (v *Viewer) Frames(ctx context.Context) (io.ReadCloser, error) {
	p := v.running()
	if p == nil {
		return nil, ErrNotRunning
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+Host+framesPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", p.Authorization())
	res, err := (&http.Client{Transport: p.Transport()}).Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("the browser's frames: %s", res.Status)
	}
	return res.Body, nil
}
