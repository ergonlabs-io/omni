package api

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// peekCounter counts the whole-log reads the guard could make through the store.
type peekCounter struct {
	sessionlog.Store
	peeks atomic.Int64
}

func (p *peekCounter) Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error) {
	p.peeks.Add(1)
	return p.Store.Peek(ctx, id, from)
}

// A peer delivery is answered from the writers' folds, so it reads no log, however
// long the logs are and whether or not the message names one it answers.
func TestAPeerDeliveryReadsNoWholeLog(t *testing.T) {
	var count *peekCounter
	_, _, a, b := family(t, func(s *Server) {
		count = &peekCounter{Store: s.cfg.Sessions}
		s.cfg.Sessions = count
	})
	ctx := context.Background()
	// Grow both logs well past anything a bounded read would cover.
	for i := range 300 {
		if _, err := a.Log.Append(ctx, a.Lease.Epoch(), event.Item{ID: event.ItemID(fmt.Sprintf("pad-a-%d", i)), Body: event.UserMessage{Source: event.SourceHuman}}); err != nil {
			t.Fatal(err)
		}
	}
	before := count.peeks.Load()
	var last string
	for i := range 6 {
		from, to := a, b
		if i%2 == 1 {
			from, to = b, a
		}
		id := fmt.Sprintf("m%d", i)
		meta := inbox.Metadata{Type: inbox.Chat, ReplyTo: last}
		if _, err := from.Mail.Post(ctx, string(to.Meta.ID), inbox.New(id, "hello "+id, meta)); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		last = id
	}
	if got := count.peeks.Load() - before; got != 0 {
		t.Fatalf("peer deliveries read a whole log %d times", got)
	}
}

// What a wake fork did is read from where its history stops, not from the start.
func TestAWakeReadsOnlyWhatItDidItself(t *testing.T) {
	_, h, a, _ := family(t)
	ctx := context.Background()
	l, err := h.srv.hub.use(ctx, a.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer h.srv.hub.done(l)
	w, err := localWriter(ctx, l.w)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		if _, err := w.once(ctx, event.Item{ID: event.ItemID(fmt.Sprintf("old-%d", i)), Body: event.UserMessage{Source: event.SourceHuman}}, guardNone); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.once(ctx, noticeItem(wakeBoundary, noticeForked, "forked"), guardNone); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := w.once(ctx, event.Item{ID: event.ItemID(fmt.Sprintf("own-%d", i)), Body: event.UserMessage{Source: event.SourceSystem}}, guardNone); err != nil {
			t.Fatal(err)
		}
	}
	own, err := ownEntries(ctx, l.w)
	if err != nil {
		t.Fatal(err)
	}
	if len(own) != 3 || own[0].Item.ID != "own-0" {
		t.Fatalf("read %d entries after the fork notice, want its own 3", len(own))
	}
}
