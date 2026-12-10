package daemon

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func modelOf(t *testing.T, request []byte) string {
	t.Helper()
	var r struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(request, &r); err != nil {
		t.Fatal(err)
	}
	return r.Model
}

// A switch applies from the next turn, in the run that is still going: it ends,
// and the next one freezes a prefix for the model a person chose.
func TestSetModelAppliesFromTheNextTurn(t *testing.T) {
	pick := func(m event.SessionMeta, url string) (provider.Provider, error) {
		if strings.HasPrefix(m.Model, "gpt-") {
			return provider.NewOpenAI(provider.Options{BaseURL: url})
		}
		return provider.NewAnthropic(provider.Options{BaseURL: url})
	}
	style := func(model string) (string, bool) {
		if strings.HasPrefix(model, "gpt-") {
			return provider.FamilyOpenAI, true
		}
		return provider.FamilyAnthropic, true
	}
	home := tempHome(t)
	backend := replaybackend.Script(anthropicReply("first", ""), anthropicReply("second", ""))
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	c := startServer(t, home, upstream.URL, pick, func(cfg *api.Config) { cfg.APIStyle = style }).client
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))

	input := say("one")
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{ClientMsgID: "c1", Path: folder(t), Model: "claude-test", Input: &input}).Session
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })

	// Another API style can't take this history.
	if e := callErr(t, c, "session.setModel", api.SetSessionModelParams{SessionID: created.ID, Model: "gpt-test", ClientMsgID: "s0"}); !strings.Contains(e.Message, "format") {
		t.Fatalf("a switch to another API style: %v", e)
	}
	got := nativeCall[api.SessionResult](t, c, "session.setModel", api.SetSessionModelParams{SessionID: created.ID, Model: "claude-other", ClientMsgID: "s1"}).Session
	if got.Model != "claude-other" {
		t.Fatalf("session says %q", got.Model)
	}
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: created.ID, ClientMsgID: "m2", Input: say("two")})
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return len(backend.Requests()) >= 2 }) {
		t.Fatal("the second turn never asked the model")
	}
	reqs := backend.Requests()
	if a, b := modelOf(t, reqs[0]), modelOf(t, reqs[1]); a != "claude-test" || b != "claude-other" {
		t.Fatalf("turns ran on %s then %s", a, b)
	}
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle })
	entries, err := store.Peek(t.Context(), created.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, e := range entries {
		if p, ok := e.Item.Body.(event.ContextPrefix); ok {
			reasons = append(reasons, p.Model+":"+p.Reason)
		}
	}
	if strings.Join(reasons, ",") != "claude-test:,claude-other:switched to claude-other" {
		t.Fatalf("prefixes %v", reasons)
	}
	if hasNotice(t, store, created.ID, loop.NoticeCannotRun) {
		t.Fatal("the switched session said it couldn't run")
	}
}
