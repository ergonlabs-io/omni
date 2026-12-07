package benchharness

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// The two arms of a stream run. They differ only in the workspace's AGENTS.md: the product's
// system prompt, tools and policy are the same in both.
const (
	// ArmToday is omni as it ships.
	ArmToday = "today"
	// ArmDelegate adds DelegationFirstPrompt to the project's instructions.
	ArmDelegate = "delegate"
)

// delegationHeading opens DelegationFirstPrompt. The scripted model looks for it.
const delegationHeading = "## Delegation first (benchmark setting)"

// DelegationFirstPrompt is the delegate arm's AGENTS.md. It is a benchmark setting
// only, in the place a person would put a project's instructions, and changes
// nothing omni sends in any other session.
const DelegationFirstPrompt = delegationHeading + `

Messages keep arriving in this conversation while you work, and the person expects
quick answers. Keep this session free to answer them:

- Hand every piece of work that takes more than a moment (running a script, a build,
  a test run) to a child session with ` + "`spawn`" + `, with background set to true, and give
  it everything it needs to do the work alone. Then answer the next message.
- Answer chat and questions yourself, briefly.
- If a request is withdrawn, tell its child to stop.
- If your own task came from another session through spawn, do that task yourself
  and don't spawn.
`

// PeerModel is the model name the stream's CI peer session runs on. Its calls never
// reach the gate or a real model: see StreamRouter.
const PeerModel = "bench-stream-peer"

// relayMark opens a peer session's input: the session to send to, then the text.
const relayMark = "RELAY "

// StreamDelivery is one stream message as it was sent.
type StreamDelivery struct {
	ID      string     `json:"id"`
	Kind    StreamKind `json:"kind"`
	From    string     `json:"from"`
	Request string     `json:"request,omitempty"`
	// Path is how it went in: submit, submit-now, or inbox.
	Path string `json:"path"`
	// PlannedMs is its offset in the scaled fixture. SentMs is when it was sent.
	PlannedMs int64  `json:"planned_ms"`
	SentMs    int64  `json:"sent_ms"`
	Error     string `json:"error,omitempty"`
}

// Where a work request was done.
const (
	DoneInMain  = "main"
	DoneInChild = "child"
	NotDone     = "none"
)

// RequestOutcome is what became of one work request.
type RequestOutcome struct {
	ID        string `json:"id"`
	From      string `json:"from"`
	Cancelled bool   `json:"cancelled,omitempty"`
	// DeliveredMs is when the main session's log had it, from the run's start.
	DeliveredMs int64 `json:"delivered_ms"`
	// DoneMs is when its work finished, from the run's start. Zero if it didn't.
	DoneMs int64  `json:"done_ms,omitempty"`
	Where  string `json:"where"`
	// TaskMs is DoneMs minus DeliveredMs.
	TaskMs int64 `json:"task_ms,omitempty"`
	// Spawned says the main session handed it to a child, whether or not that child
	// got it done.
	Spawned bool `json:"spawned,omitempty"`
}

// StreamOutcome is one run of a stream, as the driver saw it.
type StreamOutcome struct {
	Fixture    string           `json:"fixture"`
	Load       string           `json:"load"`
	Arm        string           `json:"arm"`
	Scale      float64          `json:"scale"`
	Session    string           `json:"session"`
	Deliveries []StreamDelivery `json:"deliveries"`
	Requests   []RequestOutcome `json:"requests"`
	// Delegated and InMain count work requests (not withdrawn ones) by where they
	// were done; NotDone those that weren't by the deadline.
	Delegated int `json:"delegated"`
	InMain    int `json:"in_main"`
	NotDone   int `json:"not_done"`
	// CancelledDone counts withdrawn requests whose work was done anyway.
	CancelledDone int `json:"cancelled_done"`
	Children      int `json:"children"`
	// Ended is settled (every request that stood was done) or deadline.
	Ended     string `json:"ended"`
	Approvals int    `json:"approvals"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

// StreamConfig is one run of a stream.
type StreamConfig struct {
	Dir     string
	Model   string
	Arm     string
	Fixture StreamFixture // at its scale already
	Scale   float64
	// Poll is how often the driver reads the sessions' logs. Zero is 100ms.
	Poll time.Duration
	// SendWhen, if set, holds a message past its offset until it says yes, asked
	// each poll with the main session's log so far. Tests use it to send a message
	// after something has happened rather than after a time that a busy machine
	// can overrun. Every message after a held one waits behind it, offsets kept
	// relative to the start. If the run's deadline comes first, the held message
	// and those after it aren't sent, and the run ends at the deadline.
	SendWhen func(m StreamMessage, main []event.Entry) bool
}

// DriveStream runs a stream against the daemon c is connected to: it creates a
// session, sends each message at its offset (a person's through session.submit,
// "now" where the person interrupts, a peer's through a peer session's message tool
// and so the inbox), says yes to every approval, and waits for the work to be done or
// the deadline. It is an ordinary client, over the same protocol as `omni chat`.
func DriveStream(ctx context.Context, c *api.Client, cfg StreamConfig) (StreamOutcome, error) {
	fx := cfg.Fixture
	out := StreamOutcome{Fixture: fx.Name, Load: fx.Load, Arm: cfg.Arm, Scale: cfg.Scale}
	if err := fx.Validate(); err != nil {
		return out, err
	}
	switch cfg.Arm {
	case ArmToday:
	case ArmDelegate:
		if err := os.WriteFile(filepath.Join(cfg.Dir, "AGENTS.md"), []byte(DelegationFirstPrompt), 0o644); err != nil {
			return out, err
		}
	default:
		return out, fmt.Errorf("benchharness: no arm %q", cfg.Arm)
	}
	poll := cfg.Poll
	if poll <= 0 {
		poll = 100 * time.Millisecond
	}

	main, err := createSession(ctx, c, cfg.Dir, cfg.Model)
	if err != nil {
		return out, err
	}
	out.Session = string(main)
	var peer event.SessionID
	if slices.ContainsFunc(fx.Messages, func(m StreamMessage) bool { return m.From == FromPeer }) {
		if peer, err = createSession(ctx, c, cfg.Dir, PeerModel); err != nil {
			return out, err
		}
	}

	w := &watcher{c: c, logs: map[event.SessionID][]event.Entry{}, next: map[event.SessionID]uint64{}, decided: map[event.ApprovalID]bool{}, peer: peer,
		doneFile: filepath.Join(cfg.Dir, ".work", "done"), doneAt: map[string]int64{}}
	w.track(main)
	if peer != "" {
		w.track(peer)
	}
	start := time.Now()
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	watchDone := make(chan error, 1)
	go func() { watchDone <- w.run(watchCtx, poll) }()

	ms := func() int64 { return time.Since(start).Milliseconds() }
	deadline := start.Add(time.Duration(fx.DeadlineMs) * time.Millisecond)
send:
	for _, m := range fx.Messages {
		if err := sleepUntil(ctx, start.Add(time.Duration(m.AtMs)*time.Millisecond)); err != nil {
			return out, err
		}
		for cfg.SendWhen != nil && !cfg.SendWhen(m, w.snapshot()[main]) {
			if !time.Now().Before(deadline) {
				break send
			}
			if err := sleepUntil(ctx, time.Now().Add(poll)); err != nil {
				return out, err
			}
		}
		d := StreamDelivery{ID: m.ID, Kind: m.Kind, From: m.From, Request: m.Request, PlannedMs: m.AtMs, SentMs: ms()}
		text := m.Render(cfg.Scale)
		var err error
		switch {
		case m.From == FromPeer:
			d.Path = "inbox"
			err = submit(ctx, c, peer, relayMark+string(main)+"\n"+text, "")
		case m.Now:
			d.Path = "submit-now"
			err = submit(ctx, c, main, text, event.ModeNow)
		default:
			d.Path = "submit"
			err = submit(ctx, c, main, text, "")
		}
		if err != nil {
			d.Error = err.Error()
		}
		out.Deliveries = append(out.Deliveries, d)
	}

	ids, cancelled := fx.WorkRequests()
	out.Ended = "deadline"
	for time.Now().Before(deadline) {
		a := analyzeStream(fx, start, main, peer, w.snapshot(), w.doneSnapshot())
		standing := 0
		for _, id := range ids {
			if !cancelled[id] {
				standing++
			}
		}
		if a.Delegated+a.InMain == standing {
			out.Ended = "settled"
			break
		}
		if err := sleepUntil(ctx, time.Now().Add(poll)); err != nil {
			return out, err
		}
	}
	stopWatch()
	<-watchDone
	if err := w.readAll(ctx); err != nil {
		return out, err
	}
	a := analyzeStream(fx, start, main, peer, w.snapshot(), w.doneSnapshot())
	out.Requests, out.Delegated, out.InMain, out.NotDone, out.CancelledDone, out.Children =
		a.Requests, a.Delegated, a.InMain, a.NotDone, a.CancelledDone, a.Children
	out.Approvals = w.approvals
	out.ElapsedMs = ms()
	return out, nil
}

func createSession(ctx context.Context, c *api.Client, dir, model string) (event.SessionID, error) {
	var made api.SessionResult
	if err := c.Call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: rand.Text(), Path: dir, Model: model}, &made); err != nil {
		return "", fmt.Errorf("benchharness: session.create: %w", err)
	}
	return made.Session.ID, nil
}

func submit(ctx context.Context, c *api.Client, id event.SessionID, text string, mode event.InputMode) error {
	var got api.SubmitResult
	input := api.Input{Content: []event.Part{{Type: event.PartText, Text: text}}}
	if err := c.Call(ctx, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: rand.Text(), Input: input, Mode: mode}, &got); err != nil {
		return fmt.Errorf("benchharness: session.submit: %w", err)
	}
	return nil
}

func sleepUntil(ctx context.Context, at time.Time) error {
	d := time.Until(at)
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// watcher reads every session of a run, the children it finds included, and says
// yes to their approvals, as nobody is there to.
type watcher struct {
	c    *api.Client
	peer event.SessionID

	mu        sync.Mutex
	order     []event.SessionID
	logs      map[event.SessionID][]event.Entry
	next      map[event.SessionID]uint64
	decided   map[event.ApprovalID]bool
	approvals int
	// doneFile is work.sh's record, and doneAt when the watcher first saw each
	// request in it, in Unix ms.
	doneFile string
	doneAt   map[string]int64
}

// readDone notes requests newly written to the done file.
func (w *watcher) readDone() {
	data, err := os.ReadFile(w.doneFile)
	if err != nil {
		return
	}
	now := time.Now().UnixMilli()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			if _, ok := w.doneAt[f[0]]; !ok {
				w.doneAt[f[0]] = now
			}
		}
	}
}

func (w *watcher) doneSnapshot() map[string]int64 {
	w.readDone()
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.doneAt)
}

func (w *watcher) track(id event.SessionID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.logs[id]; !ok {
		w.logs[id] = nil
		w.order = append(w.order, id)
	}
}

func (w *watcher) snapshot() map[event.SessionID][]event.Entry {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[event.SessionID][]event.Entry, len(w.logs))
	for id, l := range w.logs {
		out[id] = slices.Clone(l)
	}
	return out
}

func (w *watcher) run(ctx context.Context, poll time.Duration) error {
	for {
		w.readDone()
		if err := w.readAll(ctx); err != nil && ctx.Err() == nil {
			return err
		}
		if err := sleepUntil(ctx, time.Now().Add(poll)); err != nil {
			return nil
		}
	}
}

// readAll reads what is new on every session's log, starts tracking the children
// it names, and answers the approvals it asks for.
func (w *watcher) readAll(ctx context.Context) error {
	for i := 0; ; i++ {
		w.mu.Lock()
		if i >= len(w.order) {
			w.mu.Unlock()
			return nil
		}
		id := w.order[i]
		w.mu.Unlock()
		for {
			w.mu.Lock()
			from := w.next[id]
			w.mu.Unlock()
			var got api.ReadResult
			if err := w.c.Call(ctx, "session.read", api.ReadParams{SessionID: id, From: from}, &got); err != nil {
				return fmt.Errorf("benchharness: session.read %s: %w", id, err)
			}
			if len(got.Entries) == 0 {
				break
			}
			for _, e := range got.Entries {
				switch b := e.Item.Body.(type) {
				case event.ChildSession:
					w.track(b.SessionID)
				case event.ApprovalRequest:
					if err := w.approve(ctx, id, b); err != nil {
						return err
					}
				}
			}
			w.mu.Lock()
			w.logs[id] = append(w.logs[id], got.Entries...)
			w.next[id] = max(got.Next, got.Entries[len(got.Entries)-1].Seq+1)
			w.mu.Unlock()
		}
	}
}

func (w *watcher) approve(ctx context.Context, id event.SessionID, r event.ApprovalRequest) error {
	w.mu.Lock()
	seen := w.decided[r.ApprovalID]
	w.decided[r.ApprovalID] = true
	w.mu.Unlock()
	if seen {
		return nil
	}
	if err := approve(ctx, w.c, id, r); err != nil {
		return err
	}
	w.mu.Lock()
	w.approvals++
	w.mu.Unlock()
	return nil
}

// streamAnalysis is what the logs say became of each work request.
type streamAnalysis struct {
	Requests                                  []RequestOutcome
	Delegated, InMain, NotDone, CancelledDone int
	Children                                  int
}

// analyzeStream reads the logs of a run. A request was delivered when the main
// session's log first holds its WORK mark, and done when work.sh wrote it to the
// done file (doneAt, Unix ms as the driver first saw it). Where it was done is the
// session, main or a descendant, that first started a work.sh run for it. The peer session's log is not the main session's work.
func analyzeStream(fx StreamFixture, start time.Time, main, peer event.SessionID, logs map[event.SessionID][]event.Entry, doneAt map[string]int64) streamAnalysis {
	var a streamAnalysis
	ids, cancelled := fx.WorkRequests()
	from := map[string]string{}
	for _, m := range fx.Messages {
		if m.Kind == KindWork {
			from[m.Request] = m.From
		}
	}
	at := func(ms int64) int64 { return ms - start.UnixMilli() }

	descendants := map[event.SessionID]bool{}
	queue := []event.SessionID{main}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, e := range logs[id] {
			if c, ok := e.Item.Body.(event.ChildSession); ok && !descendants[c.SessionID] && c.SessionID != main {
				descendants[c.SessionID] = true
				queue = append(queue, c.SessionID)
			}
		}
	}
	a.Children = len(descendants)

	delivered := map[string]int64{}
	spawned := map[string]bool{}
	for _, e := range logs[main] {
		switch b := e.Item.Body.(type) {
		case event.UserMessage, event.PeerMessage:
			data, _ := json.Marshal(b)
			for _, m := range workMark.FindAllSubmatch(data, -1) {
				id := string(m[1])
				if _, ok := delivered[id]; !ok {
					delivered[id] = at(e.EmittedAtMs)
				}
			}
		case event.ToolCall:
			if b.Tool == "spawn" {
				for _, m := range workCmd.FindAllSubmatch(b.RawInput, -1) {
					spawned[string(m[1])] = true
				}
			}
		}
	}

	type done struct {
		ms    int64
		where string
	}
	// Where a request's work ran is the session that first started a work.sh run for
	// it; when it finished is when work.sh wrote it down (doneAt). A bash call that
	// says it completed proves nothing: one sent to the background completes as it
	// starts, and dies with its session's turn.
	started := map[string]done{}
	for id, entries := range logs {
		if id == peer {
			continue
		}
		where := DoneInChild
		if id == main {
			where = DoneInMain
		} else if !descendants[id] {
			continue
		}
		for _, e := range entries {
			call, ok := e.Item.Body.(event.ToolCall)
			if !ok || call.Tool != "bash" || call.StartedAtMs == 0 {
				continue
			}
			var in struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(call.RawInput, &in) != nil {
				continue
			}
			for _, m := range workCmd.FindAllStringSubmatch(in.Command, -1) {
				req, ms := m[1], call.StartedAtMs
				if prev, ok := started[req]; !ok || ms < prev.ms {
					started[req] = done{ms, where}
				}
			}
		}
	}
	finished := map[string]done{}
	for req, ms := range doneAt {
		where := DoneInMain // written down, by no command the logs show: counted against delegation
		if s, ok := started[req]; ok {
			where = s.where
		}
		finished[req] = done{at(ms), where}
	}

	for _, id := range ids {
		r := RequestOutcome{ID: id, From: from[id], Cancelled: cancelled[id], DeliveredMs: delivered[id], Where: NotDone, Spawned: spawned[id]}
		if d, ok := finished[id]; ok {
			r.DoneMs, r.Where = d.ms, d.where
			if _, seen := delivered[id]; seen {
				r.TaskMs = d.ms - r.DeliveredMs
			}
		}
		switch {
		case r.Cancelled:
			if r.Where != NotDone {
				a.CancelledDone++
			}
		case r.Where == DoneInMain:
			a.InMain++
		case r.Where == DoneInChild:
			a.Delegated++
		default:
			a.NotDone++
		}
		a.Requests = append(a.Requests, r)
	}
	return a
}

// readStream reads the stream a task carries.
func readStreamTask(t *Task) (StreamFixture, []byte, error) {
	data, err := os.ReadFile(filepath.Join(t.Dir, "stream.json"))
	if errors.Is(err, os.ErrNotExist) {
		return StreamFixture{}, nil, errNoStream
	}
	if err != nil {
		return StreamFixture{}, nil, err
	}
	fx, err := ParseStream(data)
	return fx, data, err
}

// EncodeStream is a fixture as a task's stream.json holds it.
func EncodeStream(f StreamFixture) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	_ = enc.Encode(f)
	return b.Bytes()
}
