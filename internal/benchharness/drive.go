package benchharness

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// driveConnectWait is how long the daemon gets to come up in the container.
const driveConnectWait = 30 * time.Second

// A model may end its turn to wait for a command or a child it left going, whose end
// starts another. followWait is how long after the first completed turn such work
// gets, in all: a server a task started never ends, and one that is watched starts a
// turn for what it prints. followSettle is how long what has just ended gets to start
// the turn that reads it.
var (
	followWait   = time.Minute
	followSettle = 3 * time.Second
)

// background is the work a session has left going, from its log.
type background struct {
	ran     bool            // it has had some
	running map[string]bool // what hasn't ended
}

// take reads an entry, and reports whether it was about background work.
func (b *background) take(e event.Entry) bool {
	var id string
	var over bool
	switch body := e.Item.Body.(type) {
	case event.Task:
		id, over = "task "+string(body.TaskID), event.TaskFinished(body.State)
	case event.ChildSession:
		id, over = "child "+string(body.SessionID), body.State != event.ChildRunning && body.State != event.ChildDetached
	default:
		return false
	}
	if b.running == nil {
		b.running = map[string]bool{}
	}
	b.ran = true
	if over {
		delete(b.running, id)
	} else {
		b.running[id] = true
	}
	return true
}

// wait is how long after a completed turn another may still start.
func (b *background) wait() time.Duration {
	switch {
	case len(b.running) > 0:
		return followWait
	case b.ran:
		return followSettle
	}
	return 0
}

// DriveResult is what a driven session came to.
type DriveResult struct {
	Session   string `json:"session"`
	End       string `json:"end"`
	Approvals int    `json:"approvals"`
	// Asks are the browser steps the session asked about, and what the person said,
	// for a drive with a Person.
	Asks []Ask `json:"asks,omitempty"`
}

// Drive runs one prompt through a native session and waits for its turn to end, and
// for any turn that background work starts after it, answering every approval with yes. It runs in the container, as the person
// isn't there. It's an ordinary client, over the same protocol as `omni chat`.
func Drive(ctx context.Context, dir, model, prompt string, followUps ...string) (DriveResult, error) {
	return DriveAs(ctx, nil, dir, model, prompt, followUps...)
}

// DriveAs is Drive with a scripted person answering the asks: see [Person]. A nil
// person says yes to everything, with no token, as Drive does.
func DriveAs(ctx context.Context, person *Person, dir, model, prompt string, followUps ...string) (DriveResult, error) {
	home, err := config.Home()
	if err != nil {
		return DriveResult{}, err
	}
	c, err := dialDaemon(ctx, daemon.PathsFor(home).Socket)
	if err != nil {
		return DriveResult{}, err
	}
	defer c.Close()

	var made api.SessionResult
	if err := c.Call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: rand.Text(), Path: dir, Model: model}, &made); err != nil {
		return DriveResult{}, fmt.Errorf("benchharness: session.create: %w", err)
	}
	id := made.Session.ID
	result := DriveResult{Session: string(id)}

	var snap api.SubscribeResult
	from := uint64(0)
	if err := c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: id, From: &from}, &snap); err != nil {
		return result, fmt.Errorf("benchharness: session.subscribe: %w", err)
	}
	notes := c.Notifications()
	var work background
	for _, text := range append([]string{prompt}, followUps...) {
		var submitted api.SubmitResult
		input := api.Input{Content: []event.Part{{Type: event.PartText, Text: text}}}
		if err := c.Call(ctx, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: rand.Text(), Input: input}, &submitted); err != nil {
			return result, fmt.Errorf("benchharness: session.submit: %w", err)
		}
		if err := awaitTurn(ctx, c, notes, id, submitted.Seq, &work, &result, person); err != nil {
			return result, err
		}
	}
	return result, nil
}

// awaitTurn waits for the turn that a message at seq started, and for those that
// follow from its background work, answering the approvals they ask for.
func awaitTurn(ctx context.Context, c *api.Client, notes <-chan api.Notification, id event.SessionID, seq uint64, work *background, result *DriveResult, person *Person) error {
	var quiet <-chan time.Time // set between a completed turn and any that follows
	var until time.Time        // when following turns stops, from the first one
	rest := func() <-chan time.Time {
		return time.After(min(work.wait(), max(time.Until(until), followSettle)))
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-quiet:
			return nil
		case n, ok := <-notes:
			if !ok {
				return errors.New("benchharness: lost the daemon")
			}
			if n.Method != api.NotifyEntry {
				continue
			}
			var p struct {
				Entry event.Entry `json:"entry"`
			}
			if err := json.Unmarshal(n.Params, &p); err != nil {
				return fmt.Errorf("benchharness: malformed entry: %w", err)
			}
			if work.take(p.Entry) && quiet != nil {
				quiet = rest()
			}
			switch body := p.Entry.Item.Body.(type) {
			case event.ApprovalRequest:
				if person != nil {
					ask, err := person.answer(ctx, c, id, body)
					if err != nil {
						return err
					}
					if ask != nil {
						result.Asks = append(result.Asks, *ask)
					}
					result.Approvals++
					continue
				}
				if err := approve(ctx, c, id, body); err != nil {
					return err
				}
				result.Approvals++
			case event.Notice:
				switch {
				case p.Entry.Seq <= seq:
				case body.Code == api.NoticeTurnStarted:
					quiet = nil
				case api.TurnOver(body.Code):
					result.End = body.Code
					if until.IsZero() {
						until = time.Now().Add(followWait)
					}
					if body.Code != api.NoticeTurnCompleted || work.wait() == 0 || time.Now().After(until) {
						return nil
					}
					quiet = rest()
				}
			}
		}
	}
}

// approve says yes, for good if that's on offer, since nobody is there to ask again.
func approve(ctx context.Context, c *api.Client, id event.SessionID, r event.ApprovalRequest) error {
	decision := event.AllowOnce
	if slices.Contains(r.Options, event.AllowAlways) {
		decision = event.AllowAlways
	}
	var got api.SeqResult
	err := c.Call(ctx, "approval.decide", api.DecideParams{
		ApprovalID: r.ApprovalID, ClientMsgID: rand.Text(), Decision: decision, SessionID: id}, &got)
	var refused *api.Error
	if errors.As(err, &refused) && refused.Data.Code == api.CodeAlreadyDecided {
		return nil
	}
	if err != nil {
		return fmt.Errorf("benchharness: approval.decide: %w", err)
	}
	return nil
}

// DialDaemon connects to the daemon of this OMNI_HOME, waiting for it to come up.
func DialDaemon(ctx context.Context) (*api.Client, error) {
	home, err := config.Home()
	if err != nil {
		return nil, err
	}
	return dialDaemon(ctx, daemon.PathsFor(home).Socket)
}

// dialDaemon waits for the daemon's socket.
func dialDaemon(ctx context.Context, socket string) (*api.Client, error) {
	hello := api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "omni-bench", Version: "1", ID: rand.Text()}}
	wait, cancel := context.WithTimeout(ctx, driveConnectWait)
	defer cancel()
	for {
		c, _, err := api.Dial(wait, socket, hello)
		if err == nil {
			return c, nil
		}
		select {
		case <-wait.Done():
			return nil, fmt.Errorf("benchharness: the daemon didn't come up: %w", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
