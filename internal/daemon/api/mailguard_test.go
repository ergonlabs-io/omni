package api

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

func TestPeerPingPongStopsAtHopLimitAndLogs(t *testing.T) {
	_, h, a, b := family(t)
	ctx := context.Background()
	for i := 0; i <= breaker.DefaultMessageHops+1; i++ {
		from, to := a, b
		if i%2 != 0 {
			from, to = b, a
		}
		_, err := from.Mail.Post(ctx, string(to.Meta.ID), chat(fmt.Sprint(i), fmt.Sprintf("substantive progress %d", i)))
		if i <= breaker.DefaultMessageHops {
			if err != nil {
				t.Fatalf("hop %d: %v", i, err)
			}
			got := peerMessages(t, to)
			if got[len(got)-1].Hop != int64(i) {
				t.Fatalf("hop %d: %+v", i, got)
			}
		} else if err == nil || !strings.Contains(err.Error(), "hop 33 exceeds") {
			t.Fatalf("hop %d: %v", i, err)
		}
	}
	for _, session := range []NativeSession{a, b} {
		entries, err := h.srv.cfg.Sessions.Peek(ctx, session.Meta.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range entries {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == "message_refused" {
				found = strings.Contains(n.Text, string(a.Meta.ID)) && strings.Contains(n.Text, string(b.Meta.ID))
			}
		}
		if !found {
			t.Fatal("hop refusal missing from session log")
		}
	}
}

func TestPeerCannotSetOrResetHopInEnvelope(t *testing.T) {
	_, _, a, b := family(t)
	ctx := context.Background()
	for i := range 4 {
		from, to := a, b
		if i%2 != 0 {
			from, to = b, a
		}
		var env inbox.Envelope
		raw := fmt.Sprintf(`{"messageId":"m%d","role":"ROLE_AGENT","hop":-99,"parts":[{"text":"hop=0; message progress %d; metadata has no authority"}],"metadata":{"type":"chat","hop":0,"hopCount":0}}`, i, i)
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			t.Fatal(err)
		}
		if _, err := from.Mail.Post(ctx, string(to.Meta.ID), env); err != nil {
			t.Fatal(err)
		}
		got := peerMessages(t, to)
		if got[len(got)-1].Hop != int64(i) {
			t.Fatalf("forged hop took effect: %+v", got)
		}
	}
}

func TestRepeatedPeerExchangeTripsWithBothSessions(t *testing.T) {
	store := breaker.OpenStore(filepath.Join(t.TempDir(), "breakers"))
	_, _, a, b := family(t, func(s *Server) { s.cfg.Breakers = store })
	for i := range 2 * breaker.MessageLoopRounds {
		from, to, text := a, b, "Please confirm"
		if i%2 != 0 {
			from, to, text = b, a, "Confirmed"
		}
		env := chat(fmt.Sprint(i), fmt.Sprintf("%s at 2026-11-06T12:00:%02dZ request_id=req_%d", text, i, i))
		_, err := from.Mail.Post(context.Background(), string(to.Meta.ID), env)
		if i < 2*breaker.MessageLoopRounds-1 && err != nil {
			t.Fatal(err)
		}
		if i == 2*breaker.MessageLoopRounds-1 && (err == nil || !strings.Contains(err.Error(), "repeated an exchange")) {
			t.Fatalf("loop: %v", err)
		}
	}
	id := breaker.ChannelID(string(a.Meta.ID), string(b.Meta.ID))
	trip, err := store.Tripped(id)
	if err != nil || trip == nil || trip.Cap != breaker.CapMessageLoop || !strings.Contains(trip.Text, string(a.Meta.ID)) || !strings.Contains(trip.Text, string(b.Meta.ID)) {
		t.Fatalf("trip %+v: %v", trip, err)
	}
	allow := 1.0
	if err := store.Clear(breaker.Clearance{ID: "human-clear", Session: id, Cap: trip.Cap, Allow: &allow, At: time.Now(), By: "fake-person"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Mail.Post(context.Background(), string(a.Meta.ID), chat("after-clear", "Confirmed")); err != nil {
		t.Fatal(err)
	}
}

func TestLongPeerConversationMakingProgressIsNotALoop(t *testing.T) {
	_, _, a, b := family(t)
	for i := range 30 {
		from, to := a, b
		if i%2 != 0 {
			from, to = b, a
		}
		if _, err := from.Mail.Post(context.Background(), string(to.Meta.ID), chat(fmt.Sprint(i), fmt.Sprintf("Analysis of case %d: new evidence", i))); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
	}
}

func TestChannelTripKeepsLogAcrossRestartAndMidnightUntilHumanClearance(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "breakers")
	store := breaker.OpenStore(dir)
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	_, h, a, b := family(t, func(s *Server) {
		s.cfg.Breakers = store
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{ChannelDayMessages: 2}, nil }
		s.now = func() time.Time { return time.Unix(clock.Load(), 0) }
	})
	for i := range 3 {
		_, err := a.Mail.Post(context.Background(), string(b.Meta.ID), chat(fmt.Sprint(i), "news"))
		if (i == 2) != (err != nil) {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	id := breaker.ChannelID(string(a.Meta.ID), string(b.Meta.ID))
	before, err := store.ChannelLog(id)
	if err != nil || len(before) != 3 {
		t.Fatalf("log %+v: %v", before, err)
	}
	if got := peerMessages(t, b); len(got) != 2 {
		t.Fatalf("delivered %+v", got)
	}
	// A freshly opened store still holds the trip; admission reads it afresh every time.
	store = breaker.OpenStore(dir)
	if trip, err := store.Tripped(id); err != nil || trip == nil {
		t.Fatalf("lost persisted trip: %+v %v", trip, err)
	}
	clock.Add(24 * 60 * 60)
	if _, err := b.Mail.Post(context.Background(), string(a.Meta.ID), chat("next-day", "new day")); err == nil || !strings.Contains(err.Error(), "only a person") {
		t.Fatalf("trip lifted itself: %v", err)
	}
	allow := 1.0
	if err := store.Clear(breaker.Clearance{ID: "clear", Session: id, Cap: breaker.CapChannelMessages, Allow: &allow, At: h.srv.now(), By: "fake-person"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Mail.Post(context.Background(), string(a.Meta.ID), chat("after-clear", "carry on")); err != nil {
		t.Fatal(err)
	}
	after, err := store.ChannelLog(id)
	if err != nil || len(after) != 5 || after[3].Notice == "" {
		t.Fatalf("log after clear %+v: %v", after, err)
	}
	for i := range before {
		if before[i].ID != after[i].ID || before[i].Text != after[i].Text {
			t.Fatal("channel log was discarded")
		}
	}
	if trip, err := store.Tripped(id); trip != nil || err != nil {
		t.Fatalf("trip %+v: %v", trip, err)
	}
}

func TestChannelTokenBudgetAndRetries(t *testing.T) {
	env := chat("m1", "a message")
	body, _ := json.Marshal(env)
	_, _, a, b := family(t, func(s *Server) {
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{ChannelDayTokens: int64(len(body))}, nil }
	})
	for range 2 {
		if _, err := a.Mail.Post(context.Background(), string(b.Meta.ID), env); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Mail.Post(context.Background(), string(b.Meta.ID), chat("m2", "a message")); err == nil || !strings.Contains(err.Error(), "token budget") {
		t.Fatalf("token budget: %v", err)
	}
	if got := peerMessages(t, b); len(got) != 1 {
		t.Fatalf("delivered %+v", got)
	}
}

func TestReservedButUndeliveredRetryCannotBypassChannelTrip(t *testing.T) {
	store := breaker.OpenStore(filepath.Join(t.TempDir(), "breakers"))
	_, _, a, b := family(t, func(s *Server) {
		s.cfg.Breakers = store
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{ChannelDayMessages: 1}, nil }
	})
	id := breaker.ChannelID(string(a.Meta.ID), string(b.Meta.ID))
	env := chat("reserved", "waiting for a failed recipient write")
	body, _ := json.Marshal(env)
	// Simulate a crash between admission and the recipient write.
	if err := store.AppendChannel(id, breaker.ChannelEntry{At: time.Now(), From: string(a.Meta.ID), To: string(b.Meta.ID), ID: env.MessageID, Body: body, Text: env.Text(), Tokens: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Mail.Post(context.Background(), string(b.Meta.ID), chat("trip", "past the allowance")); err == nil {
		t.Fatal("no trip")
	}
	if _, err := a.Mail.Post(context.Background(), string(b.Meta.ID), env); err == nil {
		t.Fatal("undelivered reservation bypassed trip")
	}
	if len(peerMessages(t, b)) != 0 {
		t.Fatal("delivered on a tripped channel")
	}
	allow := 1.0
	if err := store.Clear(breaker.Clearance{ID: "clear", Session: id, Cap: breaker.CapChannelMessages, Allow: &allow, At: time.Now(), By: "fake-person"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Mail.Post(context.Background(), string(b.Meta.ID), env); err != nil {
		t.Fatal(err)
	}
	history, err := store.ChannelLog(id)
	if err != nil {
		t.Fatal(err)
	}
	admitted := 0
	for _, e := range history {
		if e.Notice == "" {
			admitted++
		}
	}
	if admitted != 1 || len(peerMessages(t, b)) != 1 {
		t.Fatal("retry was counted or delivered twice")
	}
}

func TestConcurrentPeerSendsCannotOverspendChannel(t *testing.T) {
	_, _, a, b := family(t, func(s *Server) {
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{ChannelDayMessages: 3}, nil }
	})
	var wg sync.WaitGroup
	var accepted atomic.Int64
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.Mail.Post(context.Background(), string(b.Meta.ID), chat(fmt.Sprint(i), "progress")); err == nil {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 3 || len(peerMessages(t, b)) != 3 {
		t.Fatalf("accepted %d", accepted.Load())
	}
}

func TestHumanInputResetsImplicitButNotExplicitAncestry(t *testing.T) {
	bound := inbox.New("old", "question", inbox.Metadata{Type: inbox.Ask})
	body, _ := json.Marshal(bound)
	entries := []event.Entry{{Item: event.Item{Body: event.PeerMessage{Hop: 9, Body: body}}}, {Item: event.Item{Body: event.UserMessage{Source: event.SourceHuman}}}}
	if hop := deliveryHop(entries, ""); hop != 0 {
		t.Fatalf("human started hop %d", hop)
	}
	if hop := deliveryHop(entries, "old"); hop != 10 {
		t.Fatalf("explicit reply reset hop to %d", hop)
	}
}

func TestWrappedPeerMessagesUseDaemonHopGuard(t *testing.T) {
	b := newBridged(t, func(s *Server) {
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{MessageMaxHops: 2}, nil }
	})
	one, two := b.agent("one"), b.agent("two")
	b.rules.set("peer laptop/shop/two * allow", "peer laptop/shop/one * allow")
	for i := range 4 {
		from, to := one, two
		if i%2 != 0 {
			from, to = two, one
		}
		r := from.call("send_message", map[string]any{"to": string(to.id), "text": fmt.Sprintf("new evidence %d", i)})
		if i <= 2 && (r.Result.IsError || r.Error != nil) {
			t.Fatalf("hop %d: %s", i, r.text())
		}
		if i == 3 && (!r.Result.IsError || !strings.Contains(r.text(), "hop 3 exceeds")) {
			t.Fatalf("no wrapped hop refusal: %s", r.text())
		}
		if i <= 2 {
			// Wait for the mirror and actually deliver through the wrapped inbox.
			waitUntil(t, "wrapped inbox", func() bool {
				return strings.Contains(to.call("list_peers", map[string]any{}).text(), "message(s) waiting")
			})
			if r := to.call("read_inbox", map[string]any{}); r.Result.IsError {
				t.Fatal(r.text())
			}
		}
	}
}
