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

// DriveResult is what a driven session came to.
type DriveResult struct {
	Session   string `json:"session"`
	End       string `json:"end"`
	Approvals int    `json:"approvals"`
}

// Drive runs one prompt through a native session and waits for its turn to end,
// answering every approval with yes. It runs in the container, as the person
// isn't there. It's an ordinary client, over the same protocol as `omni chat`.
func Drive(ctx context.Context, dir, model, prompt string, followUps ...string) (DriveResult, error) {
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
	for _, text := range append([]string{prompt}, followUps...) {
		var submitted api.SubmitResult
		input := api.Input{Content: []event.Part{{Type: event.PartText, Text: text}}}
		if err := c.Call(ctx, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: rand.Text(), Input: input}, &submitted); err != nil {
			return result, fmt.Errorf("benchharness: session.submit: %w", err)
		}
		if err := awaitTurn(ctx, c, notes, id, submitted.Seq, &result); err != nil {
			return result, err
		}
	}
	return result, nil
}

// awaitTurn waits for the turn that a message at seq started, answering the
// approvals it asks for.
func awaitTurn(ctx context.Context, c *api.Client, notes <-chan api.Notification, id event.SessionID, seq uint64, result *DriveResult) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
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
			switch body := p.Entry.Item.Body.(type) {
			case event.ApprovalRequest:
				if err := approve(ctx, c, id, body); err != nil {
					return err
				}
				result.Approvals++
			case event.Notice:
				if api.TurnOver(body.Code) && p.Entry.Seq > seq {
					result.End = body.Code
					return nil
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
