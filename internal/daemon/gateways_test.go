package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

const (
	gatewayKey = "test-gateway-key-not-real"
	lifted     = "[native]\nallow_real_credentials = true\n"
)

// mockGateway serves on loopback only. It echoes what it was sent in its errors, as
// a careless gateway might, so a test can see that none of that comes back.
func mockGateway(t *testing.T, want string) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if want != "" && r.Header.Get("x-api-key") != want {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"message":"bad key: `+r.Header.Get("x-api-key")+`"}}`)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"gw-small"},{"id":"gw-large"},{"id":"bad name!"}]}`)
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{}}}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func saveKeyed(t *testing.T, s *Settings, name, url string) api.Gateway {
	t.Helper()
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: name, URL: url, APIStyle: "anthropic", Credential: api.CredentialKey}); err != nil {
		t.Fatal(err)
	}
	g, err := s.SetGatewayKey(api.GatewayKeyParams{Name: name, Key: gatewayKey})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestAGatewayIsAddedTestedSelectedAndRemoved(t *testing.T) {
	s := settingsIn(t, lifted)
	srv, _ := mockGateway(t, gatewayKey)
	if g := saveKeyed(t, s, "acme", srv.URL); g.Credential != api.CredentialKey || !g.KeySaved || !g.Editable {
		t.Fatalf("%+v", g)
	}
	if st := s.Readiness.Status(); st.Destination != nil {
		t.Fatalf("saving selected it: %+v", st.Destination)
	}

	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme"})
	if err != nil || !got.OK || !got.Ran || got.Model != "gw-small" {
		t.Fatalf("%+v %v", got, err)
	}
	if strings.Join(got.Models, ",") != "gw-small,gw-large" {
		t.Fatalf("a bad name from the gateway came through: %v", got.Models)
	}

	var picker []string
	for _, m := range s.Models().Models {
		picker = append(picker, m.Model+"@"+m.Backend)
	}
	if strings.Join(picker, ",") != "gw-small@acme,gw-large@acme" {
		t.Fatalf("%v", picker)
	}

	st, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "gw-large"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Model.Default != "gw-large" || !st.Model.Ready {
		t.Fatalf("%+v", st.Model)
	}
	if d := st.Destination; d == nil || d.Kind != "local" || !strings.Contains(d.Text, "acme") {
		t.Fatalf("%+v", d)
	}
	if !s.Gateways().Gateways[0].Selected {
		t.Fatal("not selected")
	}

	st, err = s.RemoveGateway(api.GatewayRef{Name: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Destination != nil || st.Model.Default != "" {
		t.Fatalf("the selection outlived the gateway: %+v", st)
	}
	if len(s.Gateways().Gateways) != 0 {
		t.Fatal("still listed")
	}
	data, _ := os.ReadFile(config.CredentialsPath(s.Home))
	if strings.Contains(string(data), gatewayKey) {
		t.Fatal("the key outlived the gateway")
	}
}

func TestSelectingWithNoModelSaysWhatToDo(t *testing.T) {
	s := settingsIn(t, "")
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "l", URL: "http://127.0.0.1:1", APIStyle: "anthropic", Credential: api.CredentialNone}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "l"}); !errors.Is(err, api.ErrBadSetting) || !strings.Contains(err.Error(), "add one by hand") {
		t.Fatalf("%v", err)
	}
	if st, err := s.SelectGateway(api.GatewaySelectParams{Name: "l", Model: "typed"}); err != nil || st.Model.Default != "typed" {
		t.Fatalf("%+v %v", st, err)
	}
	if st, err := s.SelectGateway(api.GatewaySelectParams{}); err != nil || st.Model.Default != "" || st.Destination != nil {
		t.Fatalf("%+v %v", st, err)
	}
}

// A key a person saved for a gateway is used as a key they added to omni is: nothing
// in omni.conf has to say so.
func TestASavedGatewayKeyNeedsNoHoldLifted(t *testing.T) {
	s := settingsIn(t, "")
	srv, calls := mockGateway(t, "")
	saveKeyed(t, s, "acme", srv.URL)
	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme", Model: "m"})
	if err != nil || !got.OK || *calls == 0 {
		t.Fatalf("%+v %v calls=%d", got, err, *calls)
	}
	if list := s.Gateways(); list.RealCredentials || list.Hold != "" {
		t.Fatalf("%+v", list)
	}
	if st, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "m"}); err != nil || !st.Ready {
		t.Fatalf("%+v %v", st, err)
	}
	p, reach, err := s.Readiness.Models.Provider(event.SessionMeta{Model: "m"})
	if err != nil || p == nil || !reach.Hosted || reach.Overridden {
		t.Fatalf("%v %+v %v", p, reach, err)
	}
}

// The listing names the model the gateway in use runs, so its card can't show another
// than new sessions get.
func TestTheGatewayInUseListsTheChosenModel(t *testing.T) {
	s := settingsIn(t, "")
	srv, _ := mockGateway(t, "")
	saveKeyed(t, s, "acme", srv.URL)
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "picked"}); err != nil {
		t.Fatal(err)
	}
	list := s.Gateways()
	if len(list.Gateways) != 1 || list.Gateways[0].Model != "picked" {
		t.Fatalf("%+v", list.Gateways)
	}
}

// The organization's no to real credentials holds a saved gateway key too: nothing is
// sent by a test or a listing, and no session runs on it.
func TestTheOrganizationHoldsASavedGatewayKey(t *testing.T) {
	s := settingsIn(t, "")
	srv, calls := mockGateway(t, "")
	saveKeyed(t, s, "acme", srv.URL)
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	s.Readiness.Models.org = orgFiles(t, "org = \"acme\"\nversion = 1\n[set]\n\"native.real_credentials\" = false\n")
	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme", Model: "m"})
	if err != nil || got.Ran || got.ReasonCode != api.GatewayHeld {
		t.Fatalf("%+v %v", got, err)
	}
	refresh(t, s, "acme", true)
	p, _, err := s.Readiness.Models.Provider(event.SessionMeta{Model: "m"})
	if err == nil || p != nil || !strings.Contains(err.Error(), "organization") {
		t.Fatalf("%v %v", p, err)
	}
	if *calls != 0 {
		t.Fatalf("calls=%d", *calls)
	}
}

func TestAHelperIsHeldLikeAKey(t *testing.T) {
	s := settingsIn(t, "")
	program := filepath.Join(t.TempDir(), "key")
	ran := program + ".ran"
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch "+ran+"\necho k\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "h", URL: "http://127.0.0.1:1", APIStyle: "anthropic", Credential: api.CredentialHelper, Helper: []string{program}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "h", Model: "m"})
	if err != nil || got.Ran || got.ReasonCode != api.GatewayHeld {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the helper ran under the hold")
	}
}

func TestAKeylessServerOnThisMachineNeedsNoHoldLifted(t *testing.T) {
	s := settingsIn(t, "")
	srv, calls := mockGateway(t, "")
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "l", URL: srv.URL, APIStyle: "anthropic", Credential: api.CredentialNone}); err != nil {
		t.Fatal(err)
	}
	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "l"})
	if err != nil || !got.OK || *calls != 2 {
		t.Fatalf("%+v %v %d", got, err, *calls)
	}
}

func TestAFailedTestSaysWhyInPlainWords(t *testing.T) {
	s := settingsIn(t, lifted)
	srv, _ := mockGateway(t, "another-key")
	saveKeyed(t, s, "acme", srv.URL)
	got, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme"})
	if err != nil || got.OK || !got.Ran || got.ReasonCode != "bad_key" || got.Status != http.StatusUnauthorized {
		t.Fatalf("%+v %v", got, err)
	}
	if !strings.Contains(got.Problem, "refused the key") || strings.Contains(got.Problem, gatewayKey) {
		t.Fatalf("%q", got.Problem)
	}
	srv.Close()
	got, err = s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme", Model: "m"})
	if err != nil || got.OK || !strings.Contains(got.Problem, "couldn't reach") {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestAKeyDoesntFollowAGatewayToAnotherServer(t *testing.T) {
	s := settingsIn(t, lifted)
	saveKeyed(t, s, "acme", "https://gw.example.com")
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: "https://gw.example.com/path", APIStyle: "anthropic", Replace: true}); err != nil {
		t.Fatalf("the same server should keep it: %v", err)
	}
	if g := s.Gateways().Gateways[0]; !g.KeySaved || g.URL != "https://gw.example.com/path" {
		t.Fatalf("%+v", g)
	}
	g, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: "https://evil.example.com", APIStyle: "anthropic", Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if g.KeySaved || g.Credential != api.CredentialKey {
		t.Fatalf("the key went with it: %+v", g)
	}
	if data, _ := os.ReadFile(config.CredentialsPath(s.Home)); strings.Contains(string(data), gatewayKey) {
		t.Fatal("the key is still kept")
	}
}

func TestAHelperHasToBeGivenAgainToMove(t *testing.T) {
	s := settingsIn(t, "")
	program := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho k\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := api.GatewaySaveParams{Name: "h", URL: "https://a.example.com", APIStyle: "anthropic", Credential: api.CredentialHelper, Helper: []string{program, "--work"}}
	if _, err := s.SaveGateway(p); err != nil {
		t.Fatal(err)
	}
	p.Helper, p.Credential, p.Replace = nil, "", true
	if g, err := s.SaveGateway(p); err != nil || g.Helper != program {
		t.Fatalf("%+v %v", g, err)
	}
	p.URL = "https://b.example.com"
	if _, err := s.SaveGateway(p); !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("%v", err)
	}
}

func TestAKeyIsRefusedWithWords(t *testing.T) {
	s := settingsIn(t, "")
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "l", URL: "http://127.0.0.1:1", APIStyle: "anthropic", Credential: api.CredentialNone}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetGatewayKey(api.GatewayKeyParams{Name: "l", Key: gatewayKey}); !errors.Is(err, api.ErrBadSetting) || !strings.Contains(err.Error(), "doesn't take") {
		t.Fatalf("%v", err)
	}
	if _, err := s.SetGatewayKey(api.GatewayKeyParams{Name: "nope", Key: gatewayKey}); !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("%v", err)
	}
	saveKeyed(t, s, "acme", "https://gw.example.com")
	_, err := s.SetGatewayKey(api.GatewayKeyParams{Name: "acme", Key: "two words"})
	if !errors.Is(err, api.ErrBadSetting) || strings.Contains(err.Error(), "two words") {
		t.Fatalf("%v", err)
	}
}

// What a page showing agent text can send never holds a key: it's in another call.
func TestSavingAGatewayHasNoFieldForAKey(t *testing.T) {
	data, _ := json.Marshal(api.GatewaySaveParams{Name: "n", URL: "u", APIStyle: "s", AuthScheme: "a", Credential: "c", Helper: []string{"h"}, Model: "m", Models: []string{"x"}, Headers: []string{"h: v"}, Replace: true})
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for field := range fields {
		if strings.Contains(strings.ToLower(field), "key") || strings.Contains(strings.ToLower(field), "secret") {
			t.Fatalf("gateway.save has %s", field)
		}
	}
}

// A client never picks the variable. If it could, a gateway could be sent a key that
// belongs to something else.
func TestAClientCantPointAGatewayAtAnotherKey(t *testing.T) {
	s := settingsIn(t, lifted)
	if err := config.SetCredential(s.Home, "ANTHROPIC_API_KEY", gatewayKey); err != nil {
		t.Fatal(err)
	}
	saveKeyed(t, s, "acme", "https://gw.example.com")
	stored, _ := config.LoadGateways(s.Home)
	if got := stored["acme"].APIKeyEnv; got != "OMNI_GATEWAY_ACME_KEY" {
		t.Fatal(got)
	}
}

func TestSaveRefusesWithWords(t *testing.T) {
	s := settingsIn(t, "[backends.mine]\nbase_url = \"http://127.0.0.1:1\"\n")
	saveKeyed(t, s, "acme", "https://gw.example.com")
	program := filepath.Join(t.TempDir(), "open")
	os.WriteFile(program, []byte("#!/bin/sh\n"), 0o777)
	os.Chmod(program, 0o777)
	base := api.GatewaySaveParams{Name: "new", URL: "https://gw2.example.com", APIStyle: "anthropic", Credential: api.CredentialKey}
	for name, c := range map[string]struct {
		change func(*api.GatewaySaveParams)
		err    error
		words  string
	}{
		"a bad name":     {func(p *api.GatewaySaveParams) { p.Name = "Not OK" }, api.ErrBadSetting, "lowercase"},
		"omni.conf's":    {func(p *api.GatewaySaveParams) { p.Name = "mine" }, api.ErrSettingLocked, "omni.conf declares"},
		"taken":          {func(p *api.GatewaySaveParams) { p.Name = "acme" }, api.ErrGatewayTaken, "already"},
		"plain http":     {func(p *api.GatewaySaveParams) { p.URL = "http://gw.example.com" }, api.ErrBadSetting, "plain http"},
		"a bad style":    {func(p *api.GatewaySaveParams) { p.APIStyle = "bedrock" }, api.ErrBadSetting, "API style"},
		"no key, remote": {func(p *api.GatewaySaveParams) { p.Credential = api.CredentialNone }, api.ErrBadSetting, "needs a key"},
		"a relative helper": {func(p *api.GatewaySaveParams) {
			p.Credential, p.Helper = api.CredentialHelper, []string{"key"}
		}, api.ErrBadSetting, "absolute"},
		"an open helper": {func(p *api.GatewaySaveParams) {
			p.Credential, p.Helper = api.CredentialHelper, []string{program}
		}, api.ErrBadSetting, "changed by others"},
		"a credential in a header": {func(p *api.GatewaySaveParams) { p.Headers = []string{"Authorization: x"} }, api.ErrBadSetting, "own field"},
	} {
		t.Run(name, func(t *testing.T) {
			p := base
			c.change(&p)
			_, err := s.SaveGateway(p)
			if !errors.Is(err, c.err) || !strings.Contains(err.Error(), c.words) {
				t.Fatalf("%v", err)
			}
		})
	}
	if len(s.Gateways().Gateways) != 2 {
		t.Fatal("a refusal saved something")
	}
}

func TestHeadersAreReadByTheDaemon(t *testing.T) {
	s := settingsIn(t, "")
	p := api.GatewaySaveParams{Name: "l", URL: "http://127.0.0.1:1", APIStyle: "anthropic", Credential: api.CredentialNone, Headers: []string{"X-Tenant: acme", "", "X-Project-Id:p1"}}
	g, err := s.SaveGateway(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.Headers, ",") != "X-Project-Id: p1,X-Tenant: acme" {
		t.Fatalf("%v", g.Headers)
	}
	p.Replace, p.Headers = true, []string{"no colon here"}
	if _, err := s.SaveGateway(p); !errors.Is(err, api.ErrBadSetting) || !strings.Contains(err.Error(), "Name: value") || strings.Contains(err.Error(), "no colon") {
		t.Fatalf("%v", err)
	}
}

func TestOmniConfWins(t *testing.T) {
	s := settingsIn(t, "[native]\nbackend = \"mine\"\nmodel = \"m\"\n[backends.mine]\nbase_url = \"http://127.0.0.1:1\"\n")
	saveKeyed(t, s, "acme", "https://gw.example.com")
	list := s.Gateways()
	if !strings.Contains(list.Locked, "native.backend") {
		t.Fatalf("%q", list.Locked)
	}
	for _, g := range list.Gateways {
		if g.Name == "mine" && (g.Editable || !g.Selected) {
			t.Fatalf("%+v", g)
		}
	}
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "m"}); !errors.Is(err, api.ErrSettingLocked) {
		t.Fatalf("%v", err)
	}
	if _, err := s.SelectGateway(api.GatewaySelectParams{}); !errors.Is(err, api.ErrSettingLocked) {
		t.Fatalf("%v", err)
	}
	if _, err := s.RemoveGateway(api.GatewayRef{Name: "mine"}); !errors.Is(err, api.ErrSettingLocked) {
		t.Fatalf("%v", err)
	}
}

func TestDestinationSaysWhoCanReadPrompts(t *testing.T) {
	s := settingsIn(t, "")
	saveKeyed(t, s, "acme", "https://gw.example.com/some/path")
	st, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	d := st.Destination
	if d == nil || d.Kind != "gateway" || d.Host != "gw.example.com" || !strings.Contains(d.Text, "Whoever runs that service can see them") {
		t.Fatalf("%+v", d)
	}
	if strings.Contains(d.Text, "/some/path") {
		t.Fatalf("more of the URL than the host: %q", d.Text)
	}
	if s.Models().Destination == nil {
		t.Fatal("the picker can't say where prompts go")
	}
}

// Saving and testing, the key shows up in ~/.omni/credentials and nowhere else: no
// other file under the home, no answer, and no log line.
func TestAKeyStaysInTheCredentialsFile(t *testing.T) {
	s := settingsIn(t, lifted)
	var log strings.Builder
	s.Logf = func(format string, args ...any) { log.WriteString(format) }
	srv, _ := mockGateway(t, "another-key")
	var answers []any
	answers = append(answers, saveKeyed(t, s, "acme", srv.URL))
	got, _ := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "acme"})
	answers = append(answers, got, s.Gateways(), s.Models(), s.Settings(), s.Readiness.Status())
	st, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	answers = append(answers, st)
	for _, a := range answers {
		data, _ := json.Marshal(a)
		if strings.Contains(string(data), gatewayKey) {
			t.Fatalf("an answer holds the key: %s", data)
		}
	}
	if strings.Contains(log.String(), gatewayKey) {
		t.Fatal("the log holds the key")
	}
	eff, err := s.Readiness.Models.load()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(eff.Show(), gatewayKey) {
		t.Fatal("config show holds the key")
	}
	found := 0
	filepath.WalkDir(s.Home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), gatewayKey) {
			if path != config.CredentialsPath(s.Home) {
				t.Errorf("%s holds the key", path)
			}
			found++
		}
		return nil
	})
	if found != 1 {
		t.Fatalf("the key is in %d files", found)
	}
	if fi, _ := os.Stat(config.CredentialsPath(s.Home)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

// One loopback gateway serves a Claude model and a GPT model. Each model's session and
// each model's test call speak that model's own API style, and the hold reads the backend
// as it did.
func TestOneBackendServesTwoAPIStyles(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"claude-x"},{"id":"gpt-5"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
	}))
	t.Cleanup(srv.Close)
	conf := "[native]\nbackend = \"work\"\n[backends.work]\nbase_url = \"" + srv.URL + "\"\napi_style = \"anthropic\"\n" +
		"[backends.work.models.\"gpt-*\"]\napi_style = \"openai\"\n"
	s := settingsIn(t, conf)

	for model, want := range map[string]string{"claude-x": "anthropic", "gpt-5": "openai"} {
		p, _, err := s.Readiness.Models.Provider(event.SessionMeta{Model: model})
		if err != nil || p.Family() != want {
			t.Errorf("%s: %v %v", model, p, err)
		}
	}

	for model, want := range map[string]string{"claude-x": "/v1/messages", "gpt-5": "/v1/responses"} {
		paths = nil
		if _, err := s.TestGateway(context.Background(), api.GatewayTestParams{Name: "work", Model: model}); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(paths, want) {
			t.Errorf("%s: the test call went to %v, not %s", model, paths, want)
		}
	}
}

// What a gateway's list said about pictures is kept with its models: a session on one
// goes by it, a daemon started again still knows, and omni.conf has the last word.
func TestAGatewaysListDecidesWhoIsShownPictures(t *testing.T) {
	s := settingsIn(t, "\n[models.\"v/overridden\"]\nimages = false\n")
	srv, _ := mockGateway(t, "")
	saveKeyed(t, s, "acme", srv.URL)
	listed := []string{"v/sees", "v/reads", "v/overridden", "claude-unsaid", "claude-reads"}
	s.noteListed("acme", srv.URL, listed, nil, map[string]bool{"v/sees": true, "v/reads": false, "v/overridden": true, "claude-reads": false})
	if _, err := s.SelectGateway(api.GatewaySelectParams{Name: "acme", Model: "v/sees"}); err != nil {
		t.Fatal(err)
	}

	restarted := NewSettings(s.Home, s.Readiness)
	for model, want := range map[string]bool{
		"v/sees": true, "v/reads": false, "v/overridden": false,
		"claude-unsaid": true, "claude-reads": false, "v/unlisted": false,
	} {
		if got := restarted.Readiness.Models.TakesImages("", model); got != want {
			t.Errorf("%s: takes images = %v", model, got)
		}
		// What a session on it is built with is the same answer.
		set := restarted.Readiness.Models.Settings(model).Images
		if got := set != nil && *set || set == nil && provider.TakesImages(model); got != want {
			t.Errorf("%s: a session's settings say %v", model, got)
		}
	}
	if got := restarted.Gateways().Gateways[0].ImageModels; !slices.Equal(got, []string{"v/sees", "claude-unsaid"}) {
		t.Errorf("the gateway's card: %q", got)
	}
	var menu []string
	for _, m := range restarted.Models().Models {
		if m.Images {
			menu = append(menu, m.Model)
		}
	}
	if !slices.Equal(menu, []string{"v/sees", "claude-unsaid"}) {
		t.Errorf("the model menu: %q", menu)
	}
}
