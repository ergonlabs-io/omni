package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keyhelper"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func holdsKey(t *testing.T, home string) []string {
	t.Helper()
	var hits []string
	filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() && filepath.Base(p) != config.CredentialsFileName {
			if data, _ := os.ReadFile(p); strings.Contains(string(data), gatewayKey) {
				hits = append(hits, p)
			}
		}
		return nil
	})
	return hits
}

// A gateway answers with the key it was sent, as a model's name, and 404s the call.
func TestAReflectedKeyGoesNowhere(t *testing.T) {
	s := settingsIn(t, lifted)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprintf(w, `{"data":[{"id":%q},{"id":"key-%s"}]}`, r.Header.Get("x-api-key"), r.Header.Get("x-api-key"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"type":"not_found_error","message":"no"}}`)
	}))
	defer srv.Close()
	saveKeyed(t, s, "refl", srv.URL)

	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "refl"})
	if err != nil {
		t.Fatal(err)
	}
	for what, v := range map[string]any{"test": got, "gateway.list": s.Gateways(), "model.list": s.Models()} {
		data, _ := json.Marshal(v)
		if strings.Contains(string(data), gatewayKey) {
			t.Errorf("%s holds the key: %s", what, data)
		}
	}
	if hits := holdsKey(t, s.Home); len(hits) != 0 {
		t.Fatalf("%v", hits)
	}
}

func TestSavingAKeyAsAHelperArgumentIsRefusedAndOmniKeepsLoading(t *testing.T) {
	s := settingsIn(t, lifted)
	const key = "sk-ant-abcdefghijklmnop"
	_, err := s.SaveGateway(api.GatewaySaveParams{Name: "h", URL: "https://gw.example.com", APIStyle: "anthropic",
		Credential: api.CredentialHelper, Helper: []string{"/bin/echo", key}})
	if !errors.Is(err, api.ErrBadSetting) || strings.Contains(err.Error(), key) {
		t.Fatalf("%v", err)
	}
	if data, _ := os.ReadFile(config.GatewaysPath(s.Home)); strings.Contains(string(data), key) {
		t.Fatal("it was stored")
	}
}

// One that got into the file anyway is listed, so that a client can take it out.
func TestAGatewayOmniIgnoresCanBeRemoved(t *testing.T) {
	s := settingsIn(t, lifted)
	const key = "sk-ant-abcdefghijklmnop"
	bad := config.Gateway{BaseURL: "https://gw.example.com", APIStyle: "anthropic", APIKeyHelper: []string{"/bin/echo", key}}
	if err := config.SaveGateways(s.Home, map[string]config.Gateway{"h": bad}); err != nil {
		t.Fatal(err)
	}
	list := s.Gateways()
	data, _ := json.Marshal(list)
	if len(list.Gateways) != 1 || list.Gateways[0].State != api.ProviderUnusable || strings.Contains(string(data), key) {
		t.Fatalf("%s", data)
	}
	if _, err := s.RemoveGateway(api.GatewayRef{Name: "h"}); err != nil {
		t.Fatal(err)
	}
	if stored, _ := config.LoadGateways(s.Home); len(stored) != 0 {
		t.Fatalf("%v", stored)
	}
}

func TestAListSaysWhenItCantReadTheFile(t *testing.T) {
	s := settingsIn(t, lifted)
	saveKeyed(t, s, "acme", "https://gw.example.com")
	path := config.GatewaysPath(s.Home)
	os.Chmod(path, 0o666)
	if got := s.Gateways(); got.Problem == "" {
		t.Fatalf("%+v", got)
	}
	os.Chmod(path, 0o600)
	os.WriteFile(path, []byte("not toml ["), 0o600)
	if got := s.Gateways(); got.Problem == "" {
		t.Fatalf("%+v", got)
	}
}

func counting(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var keyed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "" {
			keyed.Add(1)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv, &keyed
}

// The credentials file can't be written, and gateways.toml can.
func TestAKeyStaysBehindWhenItCantBeDropped(t *testing.T) {
	s := settingsIn(t, lifted)
	a := httptest.NewServer(http.NotFoundHandler())
	defer a.Close()
	b, keyed := counting(t)
	saveKeyed(t, s, "acme", a.URL)
	if err := os.Chmod(s.Home, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(s.Home, 0o700)
	_, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: b.URL, APIStyle: "anthropic", Replace: true, Models: []string{"m"}})
	if err == nil {
		t.Fatal("it says it worked")
	}
	os.Chmod(s.Home, 0o700)
	stored, _ := config.LoadGateways(s.Home)
	if stored["acme"].BaseURL != a.URL {
		t.Fatalf("the address moved: %+v", stored["acme"])
	}
	s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme", Model: "m"})
	if keyed.Load() != 0 {
		t.Fatal("the key went to the other server")
	}
}

// Readers and a move, racing: no load may pair the new address with the old key.
func TestNoReaderSeesTheNewAddressWithTheOldKey(t *testing.T) {
	s := settingsIn(t, lifted)
	a := httptest.NewServer(http.NotFoundHandler())
	defer a.Close()
	b, keyed := counting(t)
	saveKeyed(t, s, "acme", a.URL)
	select1 := func() {
		if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: a.URL, APIStyle: "anthropic", Replace: true, Models: []string{"m"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	select1()
	for round := 0; round < 60 && keyed.Load() == 0; round++ {
		if _, err := s.SetGatewayKey(api.GatewayKeyParams{Name: "acme", Key: gatewayKey}); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		started := make(chan struct{})
		go func() {
			defer close(done)
			for i := range 25 {
				if i == 1 {
					close(started) // the readers are going before the move starts
				}
				s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme", Model: "m"})
				if p, _, err := s.Readiness.Models.Provider(event.SessionMeta{Model: "m"}); err == nil {
					body := []byte(`{"model":"m","max_tokens":1,"stream":true,"messages":[{"role":"user","content":"x"}]}`)
					if st, err := p.Stream(context.Background(), provider.Request{Model: "m", Body: body}); err == nil {
						st.Close()
					}
				}
			}
		}()
		<-started
		if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: b.URL, APIStyle: "anthropic", Replace: true, Models: []string{"m"}}); err != nil {
			t.Fatal(err)
		}
		<-done
		select1()
	}
	if n := keyed.Load(); n != 0 {
		t.Fatalf("the other server was sent the key %d times", n)
	}
}

// Dropping the key first isn't enough alone. One load reads the key and then the address,
// and a move that lands between the two would pair them, so a load can't overlap a move.
// That window is too narrow for a race to find every time, so this looks at the lock.
func TestLoadsAndMovesDontOverlap(t *testing.T) {
	s := settingsIn(t, lifted)
	srv, _ := mockGateway(t, gatewayKey)
	saveKeyed(t, s, "acme", srv.URL)
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: srv.URL, APIStyle: "anthropic", Replace: true, Models: []string{"m"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	waits := func(t *testing.T, work func(), release func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			work()
		}()
		select {
		case <-done:
			t.Error("it didn't wait")
		case <-time.After(50 * time.Millisecond):
		}
		release()
		<-done
	}
	t.Run("a session's API waits for a move", func(t *testing.T) {
		gatewayMoving.Lock()
		waits(t, func() { s.Readiness.Models.Provider(event.SessionMeta{Model: "m"}) }, gatewayMoving.Unlock)
	})
	t.Run("a test call waits for a move", func(t *testing.T) {
		gatewayMoving.Lock()
		waits(t, func() { s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme", Model: "m"}) }, gatewayMoving.Unlock)
	})
	t.Run("a move waits for a load", func(t *testing.T) {
		gatewayMoving.RLock()
		waits(t, func() {
			s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: srv.URL, APIStyle: "anthropic", Replace: true})
		}, gatewayMoving.RUnlock)
	})
}

// A variable that has the key's name isn't the key: nothing could drop it on a move.
func TestAGatewayIgnoresAVariableWithItsKeysName(t *testing.T) {
	t.Setenv(config.GatewayKeyEnv("acme"), gatewayKey)
	s := settingsIn(t, lifted)
	srv, keyed := counting(t)
	g, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: srv.URL, APIStyle: "anthropic", Credential: api.CredentialKey, Models: []string{"m"}})
	if err != nil {
		t.Fatal(err)
	}
	if g.KeySaved {
		t.Fatalf("%+v", g)
	}
	got, _ := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme", Model: "m"})
	if got.ReasonCode != api.GatewayMissing || keyed.Load() != 0 {
		t.Fatalf("%+v, %d", got, keyed.Load())
	}
}

func TestANewGatewayDoesntAdoptALeftoverKey(t *testing.T) {
	s := settingsIn(t, lifted)
	if err := config.SetCredential(s.Home, config.GatewayKeyEnv("x"), gatewayKey); err != nil {
		t.Fatal(err)
	}
	srv, keyed := counting(t)
	g, err := s.SaveGateway(api.GatewaySaveParams{Name: "x", URL: srv.URL, APIStyle: "anthropic", Credential: api.CredentialKey, Models: []string{"m"}})
	if err != nil || g.KeySaved {
		t.Fatalf("%+v %v", g, err)
	}
	s.TestGateway(context.Background(), api.GatewayTestParams{Name: "x", Model: "m"})
	if keyed.Load() != 0 {
		t.Fatal("it was sent")
	}
}

// If the key can't go, nothing has gone, and removing it again still works.
func TestRemovingCanBeTriedAgain(t *testing.T) {
	s := settingsIn(t, lifted)
	saveKeyed(t, s, "acme", "https://gw.example.com")
	os.Chmod(s.Home, 0o500)
	defer os.Chmod(s.Home, 0o700)
	if _, err := s.RemoveGateway(api.GatewayRef{Name: "acme"}); err == nil {
		t.Fatal("it says it worked")
	}
	os.Chmod(s.Home, 0o700)
	if _, err := s.RemoveGateway(api.GatewayRef{Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(config.CredentialsPath(s.Home)); strings.Contains(string(data), gatewayKey) {
		t.Fatal("the key stayed")
	}
}

func TestAGatewayARouteNamesCantBeRemoved(t *testing.T) {
	s := settingsIn(t, lifted+"[agents.claude]\n[[agents.claude.route]]\nmatch = \"*\"\nbackend = \"acme\"\n")
	saveKeyed(t, s, "acme", "https://gw.example.com")
	_, err := s.RemoveGateway(api.GatewayRef{Name: "acme"})
	if !errors.Is(err, api.ErrSettingLocked) {
		t.Fatalf("%v", err)
	}
	if stored, _ := config.LoadGateways(s.Home); len(stored) != 1 {
		t.Fatalf("%v", stored)
	}
}

func TestChangingAGatewayThatIsntThereIsAnError(t *testing.T) {
	s := settingsIn(t, lifted)
	_, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: "https://gw.example.com", APIStyle: "anthropic", Replace: true})
	if !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("%v", err)
	}
}

func TestAHelpersFailureIsInPlainWords(t *testing.T) {
	got := probeWords(config.Backend{Name: "f0", BaseURL: "https://gw.example.com"}, provider.FamilyAnthropic, provider.ProbeResult{
		Outcome: provider.ProbeKeyHelper, Detail: "backend f0: api_key_helper failed: exit status 1"})
	if got != "The key helper failed: exit status 1." {
		t.Fatal(got)
	}
}

func TestAPickerSaysWhereAModelsPromptsGo(t *testing.T) {
	s := settingsIn(t, lifted)
	srv, _ := mockGateway(t, gatewayKey)
	saveKeyed(t, s, "acme", srv.URL)
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: srv.URL, APIStyle: "anthropic", Replace: true, Models: []string{"m"}}); err != nil {
		t.Fatal(err)
	}
	for _, m := range s.Models().Models {
		if m.Backend == "acme" && (m.Destination == nil || m.Destination.Text == "") {
			t.Fatalf("%+v", m)
		}
	}
}

func TestAHelpersArgumentsAreListed(t *testing.T) {
	s := settingsIn(t, lifted)
	program := filepath.Join(t.TempDir(), "helper")
	os.WriteFile(program, []byte("#!/bin/sh\n"), 0o700)
	g, err := s.SaveGateway(api.GatewaySaveParams{Name: "h", URL: "https://gw.example.com", APIStyle: "anthropic",
		Credential: api.CredentialHelper, Helper: []string{program, "--profile", "work"}})
	if err != nil {
		t.Fatal(err)
	}
	if g.Helper != program || strings.Join(g.HelperArgs, " ") != "--profile work" {
		t.Fatalf("%+v", g)
	}
}

// goneDaemon is a daemon whose sessions run on a keyless gateway on this machine.
func goneDaemon(t *testing.T, idle time.Duration, script ...replaybackend.Exchange) (*Settings, *api.Client, sessionlog.Store, *replaybackend.Backend) {
	t.Helper()
	s, c, store, backend, _ := goneDaemonEnding(t, idle, script...)
	return s, c, store, backend
}

// endedClose is a run's sandbox being let go of, which is the last thing a run does
// before it is over. It says so on a channel.
type endedClose struct {
	unconfined
	ended chan<- struct{}
}

func (e endedClose) Close() error {
	select {
	case e.ended <- struct{}{}:
	default:
	}
	return nil
}

// goneDaemonEnding is goneDaemon that also says, on its last result, each time a run
// ends: how a test tells that a run closed on its idle timer.
func goneDaemonEnding(t *testing.T, idle time.Duration, script ...replaybackend.Exchange) (*Settings, *api.Client, sessionlog.Store, *replaybackend.Backend, <-chan struct{}) {
	t.Helper()
	ended := make(chan struct{}, 16)
	home, err := os.MkdirTemp("", "omni-gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if err := os.WriteFile(config.GlobalConfigPath(home), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	backend := replaybackend.Script(script...)
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	m := Models{Home: home}
	s := NewSettings(home, &Readiness{Models: m, Sandbox: func() error { return nil }})
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: upstream.URL, APIStyle: "anthropic", Credential: api.CredentialNone, Models: []string{"gw-small"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "gw-small"}); err != nil {
		t.Fatal(err)
	}
	c, store := serveNative(t, home, io.Discard, &Native{
		Provider: m.Provider, DefaultModel: m.Default, Capacity: capacity.New(capacity.Options{}),
		Gone: func(name string) error { return m.Gone(name, "") },
		Confine: func(api.NativeSession) (Confinement, error) {
			return endedClose{unconfined{t.TempDir()}, ended}, nil
		},
		Limits: loop.Limits{Backoff: time.Millisecond, IdleTimeout: idle},
		// As the daemon wires it: a run starts from one read of config, and its
		// gateway is still asked about at each request.
		snapshot: func() runConfig {
			sn := m.Snapshot()
			return runConfig{Provider: sn.Provider, DefaultModel: sn.Default}
		},
	})
	return s, c, store, backend, ended
}

func tell(t *testing.T, c *api.Client, id event.SessionID, words string) {
	t.Helper()
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: words,
		Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: words}}}})
}

func goneNotices(t *testing.T, store sessionlog.Store, id event.SessionID) []string {
	t.Helper()
	entries, err := store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == loop.NoticeGatewayGone {
			got = append(got, n.Text)
		}
	}
	return got
}

func waitForNotices(t *testing.T, store sessionlog.Store, id event.SessionID, want int) []string {
	t.Helper()
	var got []string
	if !pollUntil(nativeTimeout, 2*time.Millisecond, func() bool {
		got = goneNotices(t, store, id)
		return len(got) >= want
	}) {
		t.Fatalf("no notice")
	}
	return got
}

func openOnGateway(t *testing.T, c *api.Client) event.SessionID {
	t.Helper()
	s := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: folder(t), Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "hello"}}},
	}).Session
	waitForState(t, c, s.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 3 })
	return s.ID
}

func TestASessionsNextTurnDoesntGoToAGatewayThatWent(t *testing.T) {
	for name, c := range map[string]struct {
		leave func(*Settings) error
		words string
	}{
		"removed": {func(s *Settings) error {
			_, err := s.RemoveGateway(api.GatewayRef{Name: "acme"})
			return err
		}, "acme was removed"},
		"stopped using": {func(s *Settings) error {
			_, err := s.SelectGateway(api.GatewaySelectParams{})
			return err
		}, "no longer using acme"},
	} {
		for how, idle := range map[string]time.Duration{"with its run open": time.Hour, "between runs": 10 * time.Millisecond} {
			t.Run(name+" "+how, func(t *testing.T) {
				s, client, store, backend, ended := goneDaemonEnding(t, idle, anthropicReply("hi", ""), anthropicReply("should not happen", ""))
				id := openOnGateway(t, client)
				if idle != time.Hour {
					// The run closes on its idle timer; its sandbox is let go of as it ends.
					select {
					case <-ended:
					case <-time.After(nativeTimeout):
						t.Fatal("the run never closed on its idle timer")
					}
				}
				if err := c.leave(s); err != nil {
					t.Fatal(err)
				}
				tell(t, client, id, "are you there")
				got := waitForNotices(t, store, id, 1)
				if !strings.Contains(got[0], c.words) {
					t.Fatal(got)
				}
				if n := len(backend.Requests()); n != 1 {
					t.Fatalf("%d requests", n)
				}
			})
		}
	}
}

// A session is told once, and then goes where omni is set to go now.
func TestASessionToldItsGatewayWentCanGoOn(t *testing.T) {
	s, client, store, backend := goneDaemon(t, time.Hour, anthropicReply("hi", ""), anthropicReply("on the new one", ""))
	id := openOnGateway(t, client)
	g := s.Gateways().Gateways[0]
	if _, err := s.RemoveGateway(api.GatewayRef{Name: "acme"}); err != nil {
		t.Fatal(err)
	}
	tell(t, client, id, "first")
	waitForNotices(t, store, id, 1)
	waitForState(t, client, id, func(s api.Session) bool { return s.State == api.StateIdle })

	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "other", URL: g.URL, APIStyle: "anthropic", Credential: api.CredentialNone, Models: []string{"gw-small"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "other", Model: "gw-small"}); err != nil {
		t.Fatal(err)
	}
	tell(t, client, id, "second")
	pollUntil(nativeTimeout, 2*time.Millisecond, func() bool { return len(backend.Requests()) >= 2 })
	if n := len(backend.Requests()); n != 2 {
		t.Fatalf("%d requests", n)
	}
	if got := goneNotices(t, store, id); len(got) != 1 {
		t.Fatal(got)
	}
}

// Choosing another gateway isn't leaving this one: an open session stays until it next
// starts, which is what gateway.list says.
func TestChoosingAnotherGatewayLeavesAnOpenSessionWhereItIs(t *testing.T) {
	s, client, store, backend := goneDaemon(t, time.Hour, anthropicReply("hi", ""), anthropicReply("still here", ""))
	id := openOnGateway(t, client)
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "other", URL: "http://127.0.0.1:1", APIStyle: "anthropic", Credential: api.CredentialNone, Models: []string{"m"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "other", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	tell(t, client, id, "still there")
	pollUntil(nativeTimeout, 2*time.Millisecond, func() bool { return len(backend.Requests()) >= 2 })
	if n := len(backend.Requests()); n != 2 || len(goneNotices(t, store, id)) != 0 {
		t.Fatalf("%d requests", n)
	}
}

// Same name, another server: what a session has open was for the old one.
func TestAGatewayThatMovedStopsAnOpenSession(t *testing.T) {
	s, client, store, backend := goneDaemon(t, time.Hour, anthropicReply("hi", ""), anthropicReply("should not happen", ""))
	id := openOnGateway(t, client)
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: "http://127.0.0.1:1", APIStyle: "anthropic", Credential: api.CredentialNone, Replace: true, Models: []string{"gw-small"}}); err != nil {
		t.Fatal(err)
	}
	tell(t, client, id, "are you there")
	got := waitForNotices(t, store, id, 1)
	if n := len(backend.Requests()); n != 1 {
		t.Fatalf("%d requests", n)
	}
	if !strings.Contains(got[0], "127.0.0.1:1,") || strings.Contains(got[0], "gateway") {
		t.Fatalf("the notice says where it moved to, in plain words: %q", got[0])
	}
}

// Trying a refused turn again goes to the new address, having been told, and adds no
// second copy of the question.
func TestATurnRefusedForAMovedGatewayCanBeTriedAgain(t *testing.T) {
	s, client, store, backend := goneDaemon(t, time.Hour, anthropicReply("hi", ""))
	id := openOnGateway(t, client)
	moved := replaybackend.Script(anthropicReply("on the new address", ""))
	upstream := httptest.NewServer(moved)
	t.Cleanup(upstream.Close)
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: upstream.URL, APIStyle: "anthropic", Credential: api.CredentialNone, Replace: true, Models: []string{"gw-small"}}); err != nil {
		t.Fatal(err)
	}
	tell(t, client, id, "are you there")
	waitForNotices(t, store, id, 1)
	waitForState(t, client, id, func(s api.Session) bool { return s.State == api.StateIdle })
	if n := len(moved.Requests()); n != 0 {
		t.Fatalf("%d requests went to the new address unasked", n)
	}

	nativeCall[api.SessionResult](t, client, "session.resume", api.ResumeParams{SessionID: id, ClientMsgID: "again", Retry: true})
	if !pollUntil(nativeTimeout, 2*time.Millisecond, func() bool { return len(moved.Requests()) == 1 }) {
		t.Fatal("the turn was never tried again")
	}
	waitForState(t, client, id, func(s api.Session) bool { return s.State == api.StateIdle })
	if n := len(backend.Requests()); n != 1 {
		t.Fatalf("%d requests to the old address", n)
	}
	entries, err := store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok && m.Source != event.SourceSystem && len(m.Content) > 0 && m.Content[0].Text == "are you there" {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("the question is on the log %d times", asked)
	}
	// Once answered there is nothing to try again.
	err = client.Call(context.Background(), "session.resume", api.ResumeParams{SessionID: id, ClientMsgID: "more", Retry: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "nothing to try again") {
		t.Fatal(err)
	}
}

// A helper's key is held for minutes, and it was printed for the server it went to.
func TestAHelpersHeldKeyDoesntFollowAGateway(t *testing.T) {
	s := settingsIn(t, lifted)
	s.Readiness.Models.Helpers = keyhelper.New(keyhelper.Options{})
	dir := t.TempDir()
	program := filepath.Join(dir, "helper")
	count := filepath.Join(dir, "count")
	script := "#!/bin/sh\nn=$(/bin/cat " + count + " 2>/dev/null)\nn=$((n+1))\necho $n > " + count + "\necho helper-key-not-real-$n\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var got atomic.Value
	srv := func() *httptest.Server {
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got.Store(r.Header.Get("x-api-key"))
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(h.Close)
		return h
	}
	save := func(url string, replace bool) {
		t.Helper()
		_, err := s.SaveGateway(api.GatewaySaveParams{Name: "h", URL: url, APIStyle: "anthropic", Credential: api.CredentialHelper, Helper: []string{program}, Models: []string{"m"}, Replace: replace})
		if err != nil {
			t.Fatal(err)
		}
		s.TestGateway(context.Background(), api.GatewayTestParams{Name: "h", Model: "m"})
	}
	save(srv().URL, false)
	first := got.Load()
	save(srv().URL, true)
	if got.Load() == first {
		t.Fatalf("the second server was sent %v", first)
	}
}
