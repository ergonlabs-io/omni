package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

var summaryText = "Goal: the parser. Done: most of it. Next: the tests." + strings.Repeat(" More detail on all of that.", 20)

// longAnswer is enough for a summary to be worth having. What a person typed stays
// word for word, so it has to be the model's.
var longAnswer = strings.Repeat("a long answer about the parser ", 4000)

func compactedSession(t *testing.T, c *api.Client) api.Session {
	t.Helper()
	s := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1",
		Path:        folder(t),
		Model:       "claude-test",
		Input:       &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	waitForState(t, c, s.ID, func(got api.Session) bool {
		return got.State == api.StateIdle && got.LastTurn != nil
	})
	return s
}

func compactCalls(entries []event.Entry) (compactions []event.Compaction, turns int) {
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.Compaction:
			compactions = append(compactions, b)
		case event.Notice:
			if b.Code == loop.NoticeTurnStarted {
				turns++
			}
		}
	}
	return compactions, turns
}

func TestCompactOverTheClientProtocol(t *testing.T) {
	c, store, backend := nativeDaemon(t, anthropicReply(longAnswer, ""), anthropicReply(summaryText, ""))
	s := compactedSession(t, c)

	got := nativeCall[api.CompactResult](t, c, "session.compact", api.CompactParams{SessionID: s.ID, ClientMsgID: "x"})
	if !got.Compacted || got.TokensAfter == 0 || got.TokensAfter >= got.TokensBefore {
		t.Fatalf("result = %+v", got)
	}
	entries, err := store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	made, turns := compactCalls(entries)
	if len(made) != 1 || !made[0].Requested || turns != 1 {
		t.Errorf("%d turns, compactions %+v", turns, made)
	}

	// A second request has nothing to do, and a retry of the first is still the first.
	if again := nativeCall[api.CompactResult](t, c, "session.compact", api.CompactParams{SessionID: s.ID, ClientMsgID: "y"}); again.Compacted {
		t.Errorf("second = %+v", again)
	}
	if retry := nativeCall[api.CompactResult](t, c, "session.compact", api.CompactParams{SessionID: s.ID, ClientMsgID: "x"}); !retry.Compacted {
		t.Errorf("retry = %+v", retry)
	}
	if n := len(backend.Requests()); n != 2 {
		t.Errorf("%d model requests", n)
	}
}

// stoppedAfterATurn is a session on a new daemon: finished with, and with no run.
func stoppedAfterATurn(t *testing.T, pick func(event.SessionMeta, string) (provider.Provider, error), script ...replaybackend.Exchange) (*api.Client, event.SessionID, *replaybackend.Backend, sessionlog.Store) {
	t.Helper()
	home := tempHome(t)
	backend := replaybackend.Script(script...)
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	first := startServer(t, home, upstream.URL, anthropicOnly)
	s := compactedSession(t, first.client)
	first.client.Close()
	first.stop()
	next := startServer(t, home, upstream.URL, pick)
	return next.client, s.ID, backend, sessionlog.NewStore(filepath.Join(home, "sessions"))
}

func TestCompactStartsARunForAnIdleSession(t *testing.T) {
	c, id, _, store := stoppedAfterATurn(t, anthropicOnly, anthropicReply(longAnswer, ""), anthropicReply(summaryText, ""))
	got := nativeCall[api.CompactResult](t, c, "session.compact", api.CompactParams{SessionID: id, ClientMsgID: "x"})
	if !got.Compacted {
		t.Fatalf("result = %+v", got)
	}
	entries, err := store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if made, turns := compactCalls(entries); len(made) != 1 || turns != 1 {
		t.Errorf("%d turns, compactions %+v", turns, made)
	}
}

func TestAFailedCompactIsReported(t *testing.T) {
	refusal := replaybackend.Exchange{
		Status:   http.StatusBadRequest,
		Header:   http.Header{"Content-Type": {"application/json"}},
		Response: []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"no"}}`),
	}
	c, store, _ := nativeDaemon(t, anthropicReply(longAnswer, ""), refusal, anthropicReply("still here", ""))
	s := compactedSession(t, c)
	err := c.Call(ctxFor(t), "session.compact", api.CompactParams{SessionID: s.ID, ClientMsgID: "x"}, nil)
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeCompactionFailed {
		t.Fatalf("err = %v", err)
	}
	entries, err := store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if made, _ := compactCalls(entries); len(made) != 0 {
		t.Errorf("compactions %+v", made)
	}

	// The session goes on.
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "more"}}}})
	waitForState(t, c, s.ID, func(got api.Session) bool {
		return got.LastTurn != nil && got.State == api.StateIdle && got.LastSeq > uint64(len(entries))
	})
}

// A compaction is a model call, so whatever keeps a session from its provider keeps
// this from it too. Holding back real credentials works that way: a run is refused it,
// with the reason, and that reaches the caller. See Models.Provider.
func TestCompactIsHeldLikeAnyModelCall(t *testing.T) {
	held := func(event.SessionMeta, string) (provider.Provider, error) { return nil, errHeld }
	c, id, backend, store := stoppedAfterATurn(t, held, anthropicReply(longAnswer, ""))
	asked := len(backend.Requests())

	err := c.Call(ctxFor(t), "session.compact", api.CompactParams{SessionID: id, ClientMsgID: "x"}, nil)
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeCompactionFailed || !strings.Contains(refused.Message, errHeld.Error()) {
		t.Fatalf("err = %v", err)
	}
	if got := len(backend.Requests()); got != asked {
		t.Errorf("%d model requests, was %d", got, asked)
	}
	if !hasNotice(t, store, id, loop.NoticeCannotRun) {
		t.Error("no notice on the log")
	}
}

var errHeld = errors.New("native sessions don't get real credentials yet")

func ctxFor(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	t.Cleanup(cancel)
	return ctx
}
