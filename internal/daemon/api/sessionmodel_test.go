package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// menuSettings is a daemon whose sessions run on the backend "gw", which serves two
// Claude models and one OpenAI one, and whose Anthropic API lists one more.
type menuSettings struct{ fakeSettings }

func (menuSettings) Models() ModelListResult {
	return ModelListResult{
		Default: "claude-a", Backend: "gw",
		Models: []ModelInfo{
			{Model: "claude-a", Backend: "gw", Provider: "gw"},
			{Model: "claude-b", Backend: "gw", Provider: "gw"},
			{Model: "gpt-c", Backend: "gw", Provider: "gw"},
			{Model: "claude-d", Provider: "anthropic"},
		},
		Providers: []ModelProvider{{Name: "anthropic", Kind: "family"}, {Name: "gw", Kind: "gateway"}},
	}
}

func (menuSettings) EffortFor(_ event.ProjectID, model string) string {
	if model == "claude-b" {
		return "high"
	}
	return ""
}

func styleByName(_ event.ProjectID, model string) (string, bool) {
	switch {
	case strings.HasPrefix(model, "claude-"):
		return "anthropic", true
	case strings.HasPrefix(model, "gpt-"):
		return "openai", true
	}
	return "", false
}

func switches(entries []event.Entry) []event.ModelSwitch {
	var out []event.ModelSwitch
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == loop.NoticeModelSwitched {
			out = append(out, *n.Switch)
		}
	}
	return out
}

func TestSetModelIsLoggedAndShown(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = menuSettings{}
		s.cfg.APIStyle = styleByName
	}
	h.start()
	c := h.client("a")
	s := h.session(c, "a")

	got := rpc[SessionResult](t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "claude-b", ClientMsgID: "m1"}).Session
	if got.Model != "claude-b" {
		t.Fatalf("session says %q", got.Model)
	}
	if sw := switches(logged(t, h, s.ID)); len(sw) != 1 || sw[0] != (event.ModelSwitch{From: "claude-a", To: "claude-b"}) {
		t.Fatalf("switches %+v", sw)
	}
	// The same call again, and a switch to the model it has, add nothing.
	rpc[SessionResult](t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "claude-b", ClientMsgID: "m1"})
	rpc[SessionResult](t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "claude-b", ClientMsgID: "m2"})
	if sw := switches(logged(t, h, s.ID)); len(sw) != 1 {
		t.Fatalf("switches %+v", sw)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session; got.Model != "claude-b" {
		t.Fatalf("session.get says %q", got.Model)
	}

	menu := rpc[SessionModelsResult](t, c, "session.models", SessionRef{SessionID: s.ID})
	if !menu.Switchable || menu.Current != "claude-b" || menu.Effort != "high" || menu.Backend != "gw" {
		t.Fatalf("menu %+v", menu)
	}
	// Only the backend sessions run on: claude-d is the Anthropic API's.
	var names []string
	for _, m := range menu.Models {
		names = append(names, m.Model)
		if m.Default != (m.Model == "claude-b") {
			t.Errorf("%s default %v", m.Model, m.Default)
		}
	}
	if strings.Join(names, ",") != "claude-a,claude-b,gpt-c" {
		t.Fatalf("models %v", names)
	}
	if len(menu.Providers) != 1 || menu.Providers[0].Name != "gw" {
		t.Fatalf("providers %+v", menu.Providers)
	}
}

func TestSetModelRefusesWhatCantRun(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = menuSettings{}
		s.cfg.APIStyle = styleByName
		s.cfg.ModelAllowed = func(_ event.ProjectID, model string) error {
			if model == "claude-banned" {
				return errors.New("the organization's policy doesn't allow the model claude-banned")
			}
			return nil
		}
	}
	h.start()
	c := h.client("a")
	s := h.session(c, "a")
	before := len(logged(t, h, s.ID))
	refused(t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "claude-banned", ClientMsgID: "x1"}, CodeNotPermitted)
	refusedRPC(t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "mystery", ClientMsgID: "x2"}, rpcInvalidParams)
	refusedRPC(t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: " ", ClientMsgID: "x3"}, rpcInvalidParams)
	if n := len(logged(t, h, s.ID)); n != before {
		t.Fatalf("a refused switch reached the log: %d entries, then %d", before, n)
	}
}

func TestSetModelRefusesAWrappedSession(t *testing.T) {
	h := newHarness(t)
	h.srv.cfg.Settings = menuSettings{}
	l, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: "ses_wrapped", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer l.Close()
	c := h.client("c")
	e := refused(t, c, "session.setModel", SetSessionModelParams{SessionID: "ses_wrapped", Model: "claude-b", ClientMsgID: "x"}, CodeNotNative)
	if !strings.Contains(e.Message, "picks its own model") {
		t.Fatalf("message %q", e.Message)
	}
	menu := rpc[SessionModelsResult](t, c, "session.models", SessionRef{SessionID: "ses_wrapped"})
	if menu.Switchable || menu.Reason == "" || menu.Agent != "wrapped:claude" || len(menu.Models) != 0 {
		t.Fatalf("menu %+v", menu)
	}
}

func TestForkAfterASwitchGoesOnWithIt(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = menuSettings{}
		s.cfg.APIStyle = styleByName
	}
	h.start()
	c := h.client("a")
	s := h.session(c, "a")
	before := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq
	rpc[SessionResult](t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "claude-b", ClientMsgID: "m1"})

	after := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f1"}).Session
	if after.Model != "claude-b" {
		t.Fatalf("a fork after the switch is on %q", after.Model)
	}
	from := before
	earlier := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f2", FromSeq: &from}).Session
	if earlier.Model != s.Model {
		t.Fatalf("a fork from before the switch is on %q, not %q", earlier.Model, s.Model)
	}
	named := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f3", Model: "claude-a"}).Session
	if named.Model != "claude-a" {
		t.Fatalf("a fork that names a model is on %q", named.Model)
	}
	// The copied switch is the source's: the fork's own model is on its record.
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: named.ID}).Session.Model; got != "claude-a" {
		t.Fatalf("the named fork says %q", got)
	}
}

// refusedRPC is refused, for an error with no omni code: only JSON-RPC's.
func refusedRPC(t *testing.T, c *Client, method string, params any, code int) *Error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	err := c.Call(ctx, method, params, nil)
	var e *Error
	if !errors.As(err, &e) || e.RPC != code {
		t.Fatalf("%s: got %v, want JSON-RPC %d", method, err, code)
	}
	return e
}

func TestSetModelRefusesAnUnpricedModelUnderADollarCap(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = menuSettings{}
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{DayDollars: 5}, nil }
	}
	h.start()
	c := h.client("a")
	s := h.session(c, "a")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	err := c.Call(ctx, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "claude-nobody-prices-this", ClientMsgID: "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "no price") {
		t.Fatalf("got %v", err)
	}
	if sw := switches(logged(t, h, s.ID)); len(sw) != 0 {
		t.Fatalf("switches %+v", sw)
	}
}

// projectSettings answers for the project a session is in: its own backend, where
// only claude-p runs.
type projectSettings struct{ menuSettings }

func (projectSettings) ModelsIn(project event.ProjectID) ModelListResult {
	backend := "proj:" + string(project)
	return ModelListResult{Default: "claude-p", Backend: backend,
		Models:    []ModelInfo{{Model: "claude-p", Backend: backend, Provider: "p"}, {Model: "claude-a", Backend: "gw", Provider: "gw"}},
		Providers: []ModelProvider{{Name: "p"}, {Name: "gw"}}}
}

func TestTheMenuAndTheSwitchGoByTheSessionsProject(t *testing.T) {
	var asked []event.ProjectID
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = projectSettings{}
		s.cfg.APIStyle = func(p event.ProjectID, model string) (string, bool) {
			asked = append(asked, p)
			return styleByName(p, model)
		}
	}
	h.start()
	c := h.client("a")
	s := h.session(c, "a")
	menu := rpc[SessionModelsResult](t, c, "session.models", SessionRef{SessionID: s.ID})
	if menu.Backend != "proj:"+string(s.ProjectID) || menu.Current != "claude-p" || len(menu.Models) != 1 || menu.Models[0].Model != "claude-p" {
		t.Fatalf("menu %+v", menu)
	}
	rpc[SessionResult](t, c, "session.setModel", SetSessionModelParams{SessionID: s.ID, Model: "claude-q", ClientMsgID: "m"})
	if len(asked) == 0 || asked[len(asked)-1] != s.ProjectID {
		t.Fatalf("API style asked in %v, want %q", asked, s.ProjectID)
	}
	if sw := switches(logged(t, h, s.ID)); len(sw) != 1 || sw[0].From != "claude-p" {
		t.Fatalf("switches %+v", sw)
	}
}

// A switch goes in only on the model its caller saw, so its From is never stale, and
// never on a session that has ended.
func TestASwitchGoesInOnlyOnTheModelItSaw(t *testing.T) {
	item := event.Item{Body: event.Notice{Code: loop.NoticeModelSwitched}}
	if err := switchGuard("").check(&fold{}, item); err != nil {
		t.Fatalf("first switch: %v", err)
	}
	if err := switchGuard("").check(&fold{switched: "claude-b"}, item); err == nil {
		t.Fatal("a switch went in over one it didn't see")
	}
	if err := switchGuard("claude-b").check(&fold{switched: "claude-b"}, item); err != nil {
		t.Fatalf("switch on what it saw: %v", err)
	}
	if err := switchGuard("").check(&fold{ended: true}, item); err == nil {
		t.Fatal("a switch went in on an ended session")
	}
}
