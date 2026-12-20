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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/provider"
)

const (
	anthropicTestKey = "sk-ant-not-real-0123456789abcdef"
	openaiTestKey    = "sk-openai-not-real-fedcba9876543210"
)

// lister is a provider's API on loopback. It counts every request, and fails any that
// isn't for its list of models: nothing here may make a model call.
type lister struct {
	*httptest.Server
	hits  atomic.Int64
	calls atomic.Int64 // anything but GET /v1/models
	// answer is what /v1/models gets, as a status and a body.
	answer atomic.Pointer[[2]string]
}

func newLister(t *testing.T, ids ...string) *lister {
	t.Helper()
	l := &lister{}
	l.list(ids...)
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.hits.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			l.calls.Add(1)
			http.Error(w, "no", http.StatusTeapot)
			return
		}
		a := *l.answer.Load()
		switch a[0] {
		case "hang":
			<-r.Context().Done()
			return
		case "200":
		default:
			var code int
			fmt.Sscan(a[0], &code)
			w.WriteHeader(code)
		}
		io.WriteString(w, a[1])
	}))
	t.Cleanup(l.Close)
	return l
}

func (l *lister) list(ids ...string) {
	data := []map[string]string{}
	for _, id := range ids {
		data = append(data, map[string]string{"id": id})
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	l.answer.Store(&[2]string{"200", string(body)})
}

func (l *lister) fail(status, body string) { l.answer.Store(&[2]string{status, body}) }

func (l *lister) sent() int64 { return l.hits.Load() }

// keyless is a backend on loopback with no key, which the hold allows.
func keyless(name, url, model string) string {
	return fmt.Sprintf("\n[backends.%s]\nbase_url = %q\napi_style = \"openai\"\nmodel = %q\n", name, url, model)
}

func refresh(t *testing.T, s *Settings, only string, gateways bool) api.ModelListResult {
	t.Helper()
	got, err := s.RefreshModels(context.Background(), api.ModelRefreshParams{Provider: only}, gateways)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func group(t *testing.T, got api.ModelListResult, name string) api.ModelProvider {
	t.Helper()
	for _, p := range got.Providers {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("no provider %s in %+v", name, got.Providers)
	return api.ModelProvider{}
}

func offered(got api.ModelListResult, name string) []string {
	var list []string
	for _, m := range got.Models {
		if m.Provider == name {
			tag := m.Model
			if m.Listed {
				tag += "+"
			}
			list = append(list, tag)
		}
	}
	return list
}

// Every kind of provider lists the same way, and what reaches a client is names and
// state: no key, and no URL.
func TestARefreshListsEveryProvider(t *testing.T) {
	ant := newLister(t, "claude-b", "claude-a", "bad name!", "claude-0123456789ab", "claude-a")
	oai := newLister(t, "gpt-x", "text-embedding-3", "o3-mini", "dall-e-3")
	local := newLister(t, "m1", "m2")
	gw := newLister(t, "gw-1", "gw-2")
	s := settingsIn(t, lifted+keyless("local", local.URL, "typed"))
	t.Setenv(provider.AnthropicKeyEnv, anthropicTestKey)
	t.Setenv(provider.OpenAIKeyEnv, openaiTestKey)
	s.catalog.base = map[string]string{provider.FamilyAnthropic: ant.URL, provider.FamilyOpenAI: oai.URL}
	saveKeyed(t, s, "acme", gw.URL)

	got := refresh(t, s, "", true)
	for name, want := range map[string]string{
		provider.FamilyAnthropic: "claude-b+,claude-a+",
		provider.FamilyOpenAI:    "gpt-x+,o3-mini+",
		"local":                  "typed,m1+,m2+",
		"acme":                   "gw-1+,gw-2+",
	} {
		if list := strings.Join(offered(got, name), ","); list != want {
			t.Errorf("%s offers %s, want %s", name, list, want)
		}
		if p := group(t, got, name); p.List != api.ModelsListed || p.ListedAt == "" || p.Problem != "" {
			t.Errorf("%+v", p)
		}
	}
	kinds := []string{}
	for _, p := range got.Providers {
		kinds = append(kinds, p.Name+":"+p.Kind)
	}
	if strings.Join(kinds, ",") != "anthropic:family,openai:family,acme:gateway,local:backend" {
		t.Fatalf("%v", kinds)
	}
	for _, m := range got.Models {
		if m.Provider == provider.FamilyAnthropic && (m.Backend != "" || m.State != api.ProviderReady) {
			t.Fatalf("%+v", m)
		}
	}
	data, _ := json.Marshal(got)
	for _, secret := range []string{anthropicTestKey, openaiTestKey, gatewayKey, "http://", "0123456789ab"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("model.list holds %q: %s", secret, data)
		}
	}
	for _, l := range []*lister{ant, oai, local, gw} {
		if l.calls.Load() != 0 || l.sent() != 1 {
			t.Fatalf("%s: %d requests, %d not a list", l.URL, l.sent(), l.calls.Load())
		}
	}
}

// Opening a picker reaches no provider, however often, and however stale its lists.
func TestModelListMakesNoNetworkCall(t *testing.T) {
	ant := newLister(t, "claude-a")
	local := newLister(t, "m1")
	gw := newLister(t, "gw-1")
	s := settingsIn(t, lifted+keyless("local", local.URL, "typed"))
	t.Setenv(provider.AnthropicKeyEnv, anthropicTestKey)
	s.catalog.base = map[string]string{provider.FamilyAnthropic: ant.URL}
	saveKeyed(t, s, "acme", gw.URL)
	for range 3 {
		got := s.Models()
		if p := group(t, got, "local"); p.List != api.ModelsConfig || p.ReasonCode != api.ListNotRefreshed {
			t.Fatalf("%+v", p)
		}
	}
	refresh(t, s, "", true)
	before := ant.sent() + local.sent() + gw.sent()
	for range 3 {
		s.Models()
		s.Gateways()
		s.Readiness.Status()
	}
	if after := ant.sent() + local.sent() + gw.sent(); after != before {
		t.Fatalf("reading the lists made %d requests", after-before)
	}
}

// While real credentials are held, nothing that takes one is asked, and no key is read
// or helper run. A keyless server on this machine still lists.
func TestTheHoldStopsARefresh(t *testing.T) {
	ant := newLister(t, "claude-a")
	gw := newLister(t, "gw-1")
	local := newLister(t, "m1")
	s := settingsIn(t, keyless("local", local.URL, "typed"))
	t.Setenv(provider.AnthropicKeyEnv, anthropicTestKey)
	s.catalog.base = map[string]string{provider.FamilyAnthropic: ant.URL}
	saveKeyed(t, s, "acme", gw.URL)

	program := filepath.Join(t.TempDir(), "key")
	ran := program + ".ran"
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch "+ran+"\necho k\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "h", URL: gw.URL, APIStyle: "anthropic", Credential: api.CredentialHelper, Helper: []string{program}}); err != nil {
		t.Fatal(err)
	}

	got := refresh(t, s, "", true)
	// acme is on a key a person saved for it, so it alone is asked.
	if ant.sent() != 0 || gw.sent() != 1 {
		t.Fatalf("held providers were asked: %d %d", ant.sent(), gw.sent())
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the helper ran under the hold")
	}
	for _, name := range []string{provider.FamilyAnthropic, "h"} {
		p := group(t, got, name)
		// A provider's own API waits for a key added to omni, not for the override.
		code, words := api.ListHeld, "independent safety review"
		if name == provider.FamilyAnthropic {
			code, words = api.ListNoCredential, "omni key add"
		}
		if p.List != api.ModelsConfig || p.ReasonCode != code || (name != "h" && p.State != api.ProviderHeld) || !strings.Contains(p.Problem, words) {
			t.Fatalf("%+v", p)
		}
	}
	if strings.Join(offered(got, "local"), ",") != "typed,m1+" {
		t.Fatalf("%v", offered(got, "local"))
	}
	res, err := s.RefreshGateway(context.Background(), api.GatewayRef{Name: "h"})
	if err != nil || res.Ran || res.Listed || res.ReasonCode != api.ListHeld {
		t.Fatalf("%+v %v", res, err)
	}
}

// A refresh that fails keeps the list, and says why and how old it is. One with no
// list keeps what config names, and isn't a failure.
func TestAFailedRefreshKeepsTheList(t *testing.T) {
	local := newLister(t, "m1", "m2")
	s := settingsIn(t, keyless("local", local.URL, "typed"))
	refresh(t, s, "local", false)

	local.fail("500", `{"error":{"message":"echo of something secret"}}`)
	got := refresh(t, s, "local", false)
	p := group(t, got, "local")
	if p.List != api.ModelsStale || p.ReasonCode != string(provider.ProbeServerError) || p.ListedAt == "" || p.Problem == "" {
		t.Fatalf("%+v", p)
	}
	if strings.Contains(p.Problem, "secret") {
		t.Fatalf("a server's words came through: %q", p.Problem)
	}
	if strings.Join(offered(got, "local"), ",") != "typed,m1+,m2+" {
		t.Fatalf("%v", offered(got, "local"))
	}

	local.list("m3")
	if got := refresh(t, s, "local", false); strings.Join(offered(got, "local"), ",") != "typed,m3+" || group(t, got, "local").List != api.ModelsListed {
		t.Fatalf("a model that went is still offered: %v", offered(got, "local"))
	}

	local.fail("404", "")
	got = refresh(t, s, "local", false)
	p = group(t, got, "local")
	if p.List != api.ModelsConfig || p.ReasonCode != api.ListNoList || !strings.Contains(p.Problem, "doesn't share a list") {
		t.Fatalf("%+v", p)
	}
	if strings.Join(offered(got, "local"), ",") != "typed" {
		t.Fatalf("%v", offered(got, "local"))
	}
}

// A list goes stale with age, and says when it's from.
func TestAnOldListIsStale(t *testing.T) {
	local := newLister(t, "m1")
	s := settingsIn(t, keyless("local", local.URL, "typed"))
	refresh(t, s, "local", false)
	s.catalog.mu.Lock()
	l := s.catalog.seen["local"]
	l.at = time.Now().Add(-2 * modelsStaleAfter)
	s.catalog.seen["local"] = l
	s.catalog.mu.Unlock()
	p := group(t, s.Models(), "local")
	if p.List != api.ModelsStale || !strings.Contains(p.Problem, "Refresh") {
		t.Fatalf("%+v", p)
	}
}

// Each provider has a time of its own, and is asked alongside the rest, and only so
// many of its models are kept.
func TestListingIsBounded(t *testing.T) {
	slow := newLister(t)
	slow.fail("hang", "")
	many := make([]string, maxListedModels+100)
	for i := range many {
		many[i] = fmt.Sprintf("m%04d", i)
	}
	big := newLister(t, many...)
	s := settingsIn(t, keyless("slow", slow.URL, "s")+keyless("big", big.URL, "b"))
	s.catalog.wait = 200 * time.Millisecond

	start := time.Now()
	got := refresh(t, s, "", false)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %v", took)
	}
	if p := group(t, got, "slow"); p.ReasonCode != string(provider.ProbeTimeout) || p.List != api.ModelsConfig {
		t.Fatalf("%+v", p)
	}
	if n := len(offered(got, "big")); n != maxListedModels+1 { // and the one config names
		t.Fatalf("kept %d", n)
	}
}

func TestRefreshingWhatIsntThereIsRefused(t *testing.T) {
	s := settingsIn(t, "")
	if _, err := s.RefreshModels(context.Background(), api.ModelRefreshParams{Provider: "nope"}, true); !errors.Is(err, api.ErrBadSetting) {
		t.Fatal(err)
	}
	if _, err := s.RefreshGateway(context.Background(), api.GatewayRef{Name: "nope"}); !errors.Is(err, api.ErrBadSetting) {
		t.Fatal(err)
	}
}

// A gateway's models are listed on their own, saved in its file, and dropped
// when it moves.
func TestAGatewayRefreshesWithNoTestCall(t *testing.T) {
	gw := newLister(t, "gw-1", "gw-2", "bad name!")
	s := settingsIn(t, lifted)
	saveKeyed(t, s, "acme", gw.URL)

	got, err := s.RefreshGateway(context.Background(), api.GatewayRef{Name: "acme"})
	if err != nil || !got.Ran || !got.Listed || strings.Join(got.Models, ",") != "gw-1,gw-2" || got.ListedAt == "" {
		t.Fatalf("%+v %v", got, err)
	}
	if gw.calls.Load() != 0 || gw.sent() != 1 {
		t.Fatalf("%d requests, %d not a list", gw.sent(), gw.calls.Load())
	}
	stored, err := config.LoadGateways(s.Home)
	if err != nil || strings.Join(stored["acme"].Listed, ",") != "gw-1,gw-2" || stored["acme"].ListedAt.IsZero() {
		t.Fatalf("%+v %v", stored["acme"], err)
	}
	if g := s.listed("acme"); g.ListedAt == "" || len(g.Listed) != 2 {
		t.Fatalf("%+v", g)
	}

	// A new daemon reads the saved list.
	fresh := NewSettings(s.Home, s.Readiness)
	if list := offered(fresh.Models(), "acme"); strings.Join(list, ",") != "gw-1+,gw-2+" {
		t.Fatalf("%v", list)
	}

	gw.fail("401", "")
	got, err = s.RefreshGateway(context.Background(), api.GatewayRef{Name: "acme"})
	if err != nil || got.Listed || got.ReasonCode != string(provider.ProbeBadKey) || !strings.Contains(got.Problem, "refused the key") {
		t.Fatalf("%+v %v", got, err)
	}
	if strings.Join(got.Models, ",") != "gw-1,gw-2" {
		t.Fatalf("a failure dropped the saved list: %v", got.Models)
	}
	if p := group(t, s.Models(), "acme"); p.List != api.ModelsStale || p.ReasonCode != string(provider.ProbeBadKey) {
		t.Fatalf("%+v", p)
	}

	gw.fail("404", "")
	got, _ = s.RefreshGateway(context.Background(), api.GatewayRef{Name: "acme"})
	if got.Listed || got.ReasonCode != api.ListNoList || !strings.Contains(got.Problem, "doesn't share a list") {
		t.Fatalf("%+v", got)
	}

	other := newLister(t, "elsewhere")
	if _, err := s.SaveGateway(api.GatewaySaveParams{Name: "acme", URL: other.URL, APIStyle: "anthropic", Credential: api.CredentialNone, Replace: true}); err != nil {
		t.Fatal(err)
	}
	got2 := s.Models()
	if list := offered(got2, "acme"); len(list) != 0 {
		t.Fatalf("a list from the old address is still offered: %v", list)
	}
	if p := group(t, got2, "acme"); p.List != api.ModelsConfig || p.ListedAt != "" {
		t.Fatalf("%+v", p)
	}
}

// Claude Code and Codex are offered once linked, with agent.status's state. They start
// sessions of their own: daemon.setModel won't take one.
func TestAgentsAreOfferedOnceLinked(t *testing.T) {
	f, s := linkedClaude(t)
	got := s.Models()
	if len(got.Agents) != 1 {
		t.Fatalf("%+v", got.Agents)
	}
	a := got.Agents[0]
	if a.Agent != "claude" || a.State != api.AgentSignedIn || !a.Ready || a.Label == "" || a.Login == "" {
		t.Fatalf("%+v", a)
	}
	f.install(t, "claude", "1.0", claudeOut)
	if a := s.Models().Agents[0]; a.Ready || a.State != api.AgentSignedOut {
		t.Fatalf("%+v", a)
	}
	for _, name := range []string{"claude", "codex"} {
		_, err := s.SetModel(api.SetModelParams{Model: name})
		if !errors.Is(err, api.ErrBadSetting) || !strings.Contains(err.Error(), "session.create") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if slices.ContainsFunc(f.ran(t), func(line string) bool { return line == "claude auth login" || line == "codex login" }) {
		t.Fatal("a login ran")
	}
}

func TestNoAgentRunsWithNoneLinked(t *testing.T) {
	f := newFakeAgents(t)
	f.install(t, "claude", "1.0", claudeIn)
	s := settingsIn(t, "")
	if got := s.Models(); got.Agents == nil || len(got.Agents) != 0 {
		t.Fatalf("%+v", got.Agents)
	}
	if ran := f.ran(t); len(ran) != 0 {
		t.Fatalf("%v", ran)
	}
}

// A model a refresh found can be chosen, and the choice runs on its provider.
func TestAListedModelCanBeChosen(t *testing.T) {
	local := newLister(t, "m1", "m2")
	s := settingsIn(t, keyless("local", local.URL, "typed"))
	refresh(t, s, "local", false)
	st, err := s.SetModel(api.SetModelParams{Model: "m2", Backend: "local"})
	if err != nil || st.Model.Default != "m2" {
		t.Fatalf("%+v %v", st, err)
	}
	for _, m := range s.Models().Models {
		if m.Default != (m.Model == "m2") {
			t.Fatalf("%+v", m)
		}
	}
}

// What a list says its models cost is kept with the gateway, prices calls at once,
// and is read back by a later daemon.
func TestAListsPricesAreKeptAndUsed(t *testing.T) {
	s := settingsIn(t, lifted)
	const url, model = "http://127.0.0.1:1", "kept-prices/model"
	saveKeyed(t, s, "acme", url)
	t.Cleanup(func() { ledger.UseListedPrices(nil) })

	s.noteListed("acme", url, []string{model}, map[string]provider.ModelPrice{model: {Input: 1, Output: 2}}, nil)
	if !ledger.DefaultPrices().Priced(model, time.Now()) {
		t.Fatal("the new list's price isn't in use")
	}
	ledger.UseListedPrices(nil)
	if _, err := s.Readiness.Models.load(); err != nil {
		t.Fatal(err)
	}
	if !ledger.DefaultPrices().Priced(model, time.Now()) {
		t.Fatal("reading config didn't bring back the saved price")
	}
	// Saving the same gateway again keeps what its list said.
	saveAgain := api.GatewaySaveParams{Name: "acme", URL: url, APIStyle: "anthropic", Credential: api.CredentialKey, Replace: true}
	if _, err := s.SaveGateway(saveAgain); err != nil {
		t.Fatal(err)
	}
	stored, err := config.LoadGateways(s.Home)
	if err != nil || stored["acme"].Prices[model].Output != 2 {
		t.Fatalf("%+v %v", stored["acme"], err)
	}
}
