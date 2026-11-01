package api

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

func compactParams(id event.SessionID, msg string) CompactParams {
	return CompactParams{SessionID: id, ClientMsgID: msg}
}

func TestCompactNeedsThePromptGrant(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.client("owner"), "a")
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	refused(t, h.client("watcher"), "session.compact", compactParams(s.ID, "x"), CodeNotPermitted)
	entries, err := h.store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if loop.CompactionWanted(entries) {
		t.Error("the request went on the log")
	}
}

func TestCompactNeedsAKey(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "a")
	refused(t, c, "session.compact", SessionRef{SessionID: s.ID}, CodeInvalidParams)
	refused(t, c, "session.compact", compactParams("ses_none", "x"), CodeNotFound)
}

func TestCompactRefusesAWrappedSession(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	l, lease, err := h.store.Create(ctx, event.SessionMeta{ID: "ses_wrapped", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer l.Close()
	e := refused(t, h.client("c"), "session.compact", compactParams("ses_wrapped", "x"), CodeNotNative)
	if e.Message == "" {
		t.Error("no reason")
	}
}

func TestCompactWithoutARunner(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "a")
	refused(t, c, "session.compact", compactParams(s.ID, "x"), CodeCompactionFailed)
}

func TestCompactRefusesAClosedSession(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("c")
	s, f := h.nativeSession(c)
	f.finish <- nil
	say(t, c, s.ID, "m", "hi")
	started(t, f)
	waitState(t, c, s.ID, StateIdle)
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "stop"})
	waitState(t, c, s.ID, StateEnded)
	refused(t, c, "session.compact", compactParams(s.ID, "x"), CodeSessionBusy)
}

// Input nobody has run yet isn't this request's to start, as a run would go on to it.
func TestCompactRefusesToStartATurn(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("c")
	s, f := h.nativeSession(c)
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	<-h.served
	h.seed(s.ID, event.UserMessage{Content: textParts("left waiting"), Source: event.SourceHuman})
	h.start()
	c = h.client("again")
	refused(t, c, "session.compact", compactParams(s.ID, "x"), CodeSessionBusy)
	if got := f.runCount(); got != 0 {
		t.Errorf("%d runs", got)
	}
}

func waitForCompact(t *testing.T, c *Client, p CompactParams) (<-chan CompactResult, <-chan error) {
	t.Helper()
	results, failures := make(chan CompactResult, 1), make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		var out CompactResult
		if err := c.Call(ctx, "session.compact", p, &out); err != nil {
			failures <- err
			return
		}
		results <- out
	}()
	return results, failures
}

func waitForRequest(t *testing.T, s NativeSession, n int) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		entries, err := s.Log.Read(context.Background(), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, e := range entries {
			if b, ok := e.Item.Body.(event.Notice); ok && b.Code == noticeCompact {
				found++
			}
		}
		if found >= n {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("no request on the log")
}

func settleOnLog(t *testing.T, s NativeSession, body event.Body) {
	t.Helper()
	id, err := randomItemID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Log.Append(context.Background(), s.Lease.Epoch(), event.Item{ID: id, Body: body}); err != nil {
		t.Fatal(err)
	}
}

// A call that waits can't take the connection with it, or the client couldn't stop
// the turn it is waiting for. A retry of it is the same request, and gets the same
// answer, for as long as the log lasts.
func TestCompactAnswersLateAndLeavesTheConnectionFree(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("c")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m", "hi")
	run := started(t, f)
	waitState(t, c, s.ID, StateRunning)

	p := compactParams(s.ID, "x")
	results, failures := waitForCompact(t, c, p)
	waitForRequest(t, run, 1)
	again, _ := waitForCompact(t, h.client("other"), compactParams(s.ID, "y"))
	waitForRequest(t, run, 2)
	rpc[Empty](t, c, "session.interrupt", InterruptParams{SessionID: s.ID}) // this connection still answers
	select {
	case got := <-results:
		t.Fatalf("answered early: %+v", got)
	case err := <-failures:
		t.Fatal(err)
	case <-time.After(10 * time.Millisecond):
	}

	settleOnLog(t, run, event.Compaction{Summarises: event.SeqRange{From: 1, To: 2}, Summary: "short", TokensBefore: 90, TokensAfter: 9})
	for _, ch := range []<-chan CompactResult{results, again} {
		select {
		case got := <-ch:
			if !got.Compacted || got.TokensBefore != 90 || got.TokensAfter != 9 {
				t.Errorf("result = %+v", got)
			}
		case err := <-failures:
			t.Fatal(err)
		case <-time.After(testTimeout):
			t.Fatal("no answer")
		}
	}
	if got := rpc[CompactResult](t, c, "session.compact", p); !got.Compacted {
		t.Errorf("retry = %+v", got)
	}
	f.finish <- nil
}

func TestCompactReportsAFailure(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("c")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m", "hi")
	run := started(t, f)
	_, failures := waitForCompact(t, c, compactParams(s.ID, "x"))
	waitForRequest(t, run, 1)
	settleOnLog(t, run, event.Notice{Level: "warn", Code: loop.NoticeCompactionFailed, Text: "could not compact: no"})
	select {
	case err := <-failures:
		var e *Error
		if !errors.As(err, &e) || e.Data.Code != CodeCompactionFailed || e.Message != "could not compact: no" {
			t.Errorf("err = %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("no answer")
	}
	f.finish <- nil
}

// A run that ends with a request unanswered leaves nobody to answer it but the daemon,
// or the client would wait for ever.
func TestARunThatEndsAnswersWhatItLeft(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("c")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m", "hi")
	run := started(t, f)
	_, failures := waitForCompact(t, c, compactParams(s.ID, "x"))
	waitForRequest(t, run, 1)
	// Someone asking means a failed run gets one more go, which fails as well.
	f.finish <- errors.New("the provider can't be reached")
	f.finish <- errors.New("the provider can't be reached")
	select {
	case err := <-failures:
		var e *Error
		if !errors.As(err, &e) || e.Data.Code != CodeCompactionFailed {
			t.Errorf("err = %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("no answer")
	}
}

// Going away while waiting frees everything the call held.
func TestACompactCallEndsWithItsClient(t *testing.T) {
	h := newNativeHarness(t, newFakeNative())
	c := h.client("c")
	s, f := h.nativeSession(c)
	say(t, c, s.ID, "m", "hi")
	run := started(t, f)
	var wg sync.WaitGroup
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		_ = c.Call(ctx, "session.compact", compactParams(s.ID, "x"), nil)
	})
	waitForRequest(t, run, 1)
	c.Close()
	wg.Wait()
	f.finish <- nil
}
