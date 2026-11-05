package nudge

import (
	"context"
	"errors"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// PollEvery is how often waiting messages are re-read against the agent's state, so
// that an agent turning idle is noticed.
const PollEvery = 500 * time.Millisecond

// Follow reads the session's log, keeps a tally of the messages the agent hasn't
// taken, and polls n with it on every entry and on a timer, until ctx ends. It reads
// from the start so a resumed session's waiting messages are found. Failing to log is
// no reason to stop.
func Follow(ctx context.Context, log sessionlog.Log, n *Nudger, every time.Duration) error {
	if every <= 0 {
		every = PollEvery
	}
	var tally inbox.Tally
	from := uint64(1)
	for {
		sub, err := log.Subscribe(ctx, from)
		if errors.Is(err, sessionlog.ErrBeyondHead) {
			from = 1
			continue
		}
		if err != nil {
			return err
		}
		err = follow(ctx, sub, &tally, &from, n, every)
		if ctx.Err() != nil {
			return nil
		}
		if !errors.Is(err, sessionlog.ErrGap) {
			return err // the log closed, or failed
		}
	}
}

func follow(ctx context.Context, sub sessionlog.Subscription, tally *inbox.Tally, from *uint64, n *Nudger, every time.Duration) error {
	tick := time.NewTicker(every)
	defer tick.Stop()
	entries := sub.Entries()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-entries:
			if !ok {
				return sub.Err()
			}
			*from = e.Seq + 1
			tally.Add(e)
			if _, mine := e.Item.Body.(event.PeerMessage); mine {
				_ = n.Poll(ctx, tally.Waiting())
			}
		case <-tick.C:
			_ = n.Poll(ctx, tally.Waiting())
		}
	}
}
