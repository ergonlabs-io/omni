package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// fakeAgents puts a fake claude and codex first on PATH and nothing else, so no test
// can reach a real one. Each records its calls in calls, one line per run.
type fakeAgents struct {
	dir   string
	calls string
}

func newFakeAgents(t *testing.T) *fakeAgents {
	t.Helper()
	f := &fakeAgents{dir: t.TempDir()}
	f.calls = filepath.Join(f.dir, "calls.log")
	t.Setenv("PATH", f.dir)
	return f
}

// install writes one agent. status runs for its status command, as sh.
func (f *fakeAgents) install(t *testing.T, name, version, status string) {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
/bin/echo "%s $*" >> %q
case "$1" in
--version) /bin/echo %q ;;
*) %s ;;
esac
`, name, f.calls, version, status)
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeAgents) ran(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.calls)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

const (
	claudeIn  = `/bin/echo '{"loggedIn":true,"authMethod":"claude.ai","email":"person@example.com","orgName":"Secret Org","orgId":"org-1","subscriptionType":"max"}'`
	claudeOut = `/bin/echo '{"loggedIn":false,"authMethod":"none"}'; exit 1`
	codexIn   = `/bin/echo 'Logged in using an API key - sk-***abc' >&2`
	codexOut  = `/bin/echo 'Not logged in'; exit 1`
)

func settingsIn(t *testing.T, conf string) *Settings {
	t.Helper()
	r := readiness(t, conf)
	s := NewSettings(r.Models.Home, r)
	s.Probe.Fresh = 0
	return s
}

func agentNamed(t *testing.T, s *Settings, name string) api.AgentStatus {
	t.Helper()
	for _, a := range s.Agents().Agents {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("no agent %s", name)
	return api.AgentStatus{}
}

func TestAgentsReportForThemselves(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	f.install(t, "claude", "2.1.296 (Claude Code)", claudeIn)
	f.install(t, "codex", "codex-cli 0.163.0", codexIn)

	claude := agentNamed(t, s, "claude")
	if claude.State != api.AgentSignedIn || claude.Version != "2.1.296" || claude.Method != "claude.ai" || claude.Plan != "max" {
		t.Fatalf("%+v", claude)
	}
	if claude.Label != "Claude Code" || claude.Login != "claude auth login" || claude.Path != filepath.Join(f.dir, "claude") {
		t.Fatalf("%+v", claude)
	}
	codex := agentNamed(t, s, "codex")
	if codex.State != api.AgentSignedIn || codex.Version != "0.163.0" || codex.Method != "api_key" || codex.Login != "codex login" {
		t.Fatalf("%+v", codex)
	}
}

func TestSignedOutAndMissingAreAnswers(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	f.install(t, "claude", "1.0", claudeOut)
	got := s.Agents().Agents
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	for _, a := range got {
		if a.Login == "" {
			t.Errorf("%s has no command to show", a.Name)
		}
		if a.Method != "" || a.Plan != "" {
			t.Errorf("%s: %+v", a.Name, a)
		}
	}
	if a := agentNamed(t, s, "claude"); a.State != api.AgentSignedOut || a.Version != "1.0" {
		t.Fatalf("%+v", a)
	}
	if a := agentNamed(t, s, "codex"); a.State != api.AgentNotInstalled || a.Path != "" || a.Version != "" {
		t.Fatalf("%+v", a)
	}
	f.install(t, "codex", "1", codexOut)
	if a := agentNamed(t, s, "codex"); a.State != api.AgentSignedOut {
		t.Fatalf("%+v", a)
	}
}

// What the commands print about an account goes no further than the probe.
func TestAnAccountStaysOutOfTheResult(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	f.install(t, "claude", "1.0", claudeIn)
	f.install(t, "codex", "1.0", codexIn)
	text := fmt.Sprintf("%+v", s.Agents())
	for _, secret := range []string{"person@example.com", "Secret Org", "org-1", "sk-***"} {
		if strings.Contains(text, secret) {
			t.Fatalf("%q reached the result: %s", secret, text)
		}
	}
}

func TestOnlyFixedArgumentsRun(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	f.install(t, "claude", "1.0", claudeIn)
	f.install(t, "codex", "1.0", codexOut)
	s.Agents()
	want := map[string]bool{
		"claude --version": true, "claude auth status --json": true,
		"codex --version": true, "codex login status": true,
	}
	got := f.ran(t)
	if len(got) != len(want) {
		t.Fatalf("%q", got)
	}
	for _, line := range got {
		if !want[line] {
			t.Fatalf("ran %q", line)
		}
	}
}

func TestAnAgentThatMakesNoSenseIsUnknown(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	s.Probe.Timeout = 200 * time.Millisecond
	f.install(t, "claude", "1.0", `/bin/echo 'Traceback'; exit 3`)
	f.install(t, "codex", "1.0", `exec /bin/sleep 30`)
	start := time.Now()
	for _, name := range []string{"claude", "codex"} {
		if a := agentNamed(t, s, name); a.State != api.AgentUnknown {
			t.Fatalf("%s: %+v", name, a)
		}
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("a hung agent held the answer for %v", took)
	}
}

func TestAConfiguredBinaryIsTheOneThatRuns(t *testing.T) {
	f := newFakeAgents(t)
	other := filepath.Join(t.TempDir(), "my-claude")
	f.install(t, "my-claude", "9.9", claudeIn)
	if err := os.Rename(filepath.Join(f.dir, "my-claude"), other); err != nil {
		t.Fatal(err)
	}
	s := settingsIn(t, fmt.Sprintf("[agents.claude]\nbinary = %q\n", other))
	if a := agentNamed(t, s, "claude"); a.Path != other || a.State != api.AgentSignedIn || a.Version != "9.9" {
		t.Fatalf("%+v", a)
	}
}

func TestRepeatedAsksStartOneRun(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	s.Probe.Fresh = time.Hour
	f.install(t, "claude", "1.0", claudeIn)
	f.install(t, "codex", "1.0", codexIn)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { s.Agents() })
	}
	wg.Wait()
	s.Agents()
	if got := f.ran(t); len(got) != 4 {
		t.Fatalf("ran %d commands: %q", len(got), got)
	}
}

func TestAnAnswerGoesStale(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	s.Probe.Fresh = 50 * time.Millisecond
	f.install(t, "claude", "1.0", claudeOut)
	f.install(t, "codex", "1.0", codexOut)
	if a := agentNamed(t, s, "claude"); a.State != api.AgentSignedOut {
		t.Fatalf("%+v", a)
	}
	f.install(t, "claude", "1.0", claudeIn)
	time.Sleep(100 * time.Millisecond)
	if a := agentNamed(t, s, "claude"); a.State != api.AgentSignedIn {
		t.Fatalf("a person signed in and it didn't show: %+v", a)
	}
}

func TestLinking(t *testing.T) {
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	f.install(t, "claude", "1.0", claudeIn)
	f.install(t, "codex", "1.0", codexOut)

	got, err := s.LinkAgent(api.AgentLinkParams{Agent: "claude", Linked: true})
	if err != nil || !got.Linked {
		t.Fatalf("%+v %v", got, err)
	}
	if !agentNamed(t, s, "claude").Linked || agentNamed(t, s, "codex").Linked {
		t.Fatalf("%+v", s.Agents())
	}
	// An alias is the same agent.
	if _, err := s.LinkAgent(api.AgentLinkParams{Agent: "cc", Linked: true}); err != nil {
		t.Fatal(err)
	}
	if app, _ := config.LoadApp(s.Home); len(app.Linked) != 1 {
		t.Fatalf("%+v", app)
	}

	_, err = s.LinkAgent(api.AgentLinkParams{Agent: "codex", Linked: true})
	if !errors.Is(err, api.ErrAgentNotReady) || !strings.Contains(err.Error(), "codex login") {
		t.Fatalf("%v", err)
	}
	if agentNamed(t, s, "codex").Linked {
		t.Fatal("linked an agent that isn't signed in")
	}

	// A link outlives a sign-out, and a person can always take it away.
	f.install(t, "claude", "1.0", claudeOut)
	if a := agentNamed(t, s, "claude"); !a.Linked || a.State != api.AgentSignedOut {
		t.Fatalf("%+v", a)
	}
	got, err = s.LinkAgent(api.AgentLinkParams{Agent: "claude", Linked: false})
	if err != nil || got.Linked || agentNamed(t, s, "claude").Linked {
		t.Fatalf("%+v %v", got, err)
	}

	_, err = s.LinkAgent(api.AgentLinkParams{Agent: "nosuch", Linked: true})
	if !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("%v", err)
	}
	os.Remove(filepath.Join(f.dir, "codex"))
	_, err = s.LinkAgent(api.AgentLinkParams{Agent: "codex", Linked: true})
	if !errors.Is(err, api.ErrAgentNotReady) || !strings.Contains(err.Error(), "installed") {
		t.Fatalf("%v", err)
	}
}

const twoBackends = localBackend + `
[backends.far]
base_url = "https://api.example.com"
api_style = "openai"
model = "far-model"
`

func TestModelListSaysWhatConfigOffers(t *testing.T) {
	got := settingsIn(t, "[native]\nbackend = \"local\"\n"+twoBackends).Models()
	if got.Default != "from-backend" || got.Backend != "local" || got.Locked || got.Source != "config" {
		t.Fatalf("%+v", got)
	}
	if len(got.Models) != 2 {
		t.Fatalf("%+v", got.Models)
	}
	far, local := got.Models[0], got.Models[1]
	if far.Model != "far-model" || far.Backend != "far" || far.Default || far.State == api.ProviderReady || far.Detail == "" {
		t.Fatalf("%+v", far)
	}
	if local.Model != "from-backend" || local.Backend != "local" || !local.Default || local.State != api.ProviderReady {
		t.Fatalf("%+v", local)
	}
}

// One model on two backends is two choices, and only one of them is the default.
func TestModelListTellsBackendsApart(t *testing.T) {
	conf := "[native]\nbackend = \"one\"\n" + `
[backends.one]
base_url = "http://127.0.0.1:1"
api_style = "openai"
model = "same"
[backends.two]
base_url = "http://127.0.0.1:2"
api_style = "openai"
model = "same"
[backends.bare]
base_url = "http://127.0.0.1:3"
api_style = "openai"
`
	got := settingsIn(t, conf).Models()
	if len(got.Models) != 2 {
		t.Fatalf("a backend with no model should offer nothing: %+v", got.Models)
	}
	if !got.Models[0].Default || got.Models[1].Default {
		t.Fatalf("%+v", got.Models)
	}
}

func TestCappedKeepsTheStart(t *testing.T) {
	var c capped
	for range 3 {
		n, err := c.Write(make([]byte, agentOutputLimit/2+1))
		if n != agentOutputLimit/2+1 || err != nil {
			t.Fatalf("%d %v", n, err)
		}
	}
	if c.b.Len() != agentOutputLimit {
		t.Fatalf("kept %d", c.b.Len())
	}
}

func TestModelListWithNothingConfigured(t *testing.T) {
	got := settingsIn(t, "").Models()
	if got.Default != "" || got.Source != "" || got.Locked || got.Models == nil || len(got.Models) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestModelListShowsADefaultNoBackendOffers(t *testing.T) {
	got := settingsIn(t, "[native]\nmodel = \"claude-test\"\n").Models()
	if !got.Locked || got.Source != "config" || len(got.Models) != 1 {
		t.Fatalf("%+v", got)
	}
	m := got.Models[0]
	if m.Model != "claude-test" || m.Provider != "anthropic" || !m.Default || m.Backend != "" {
		t.Fatalf("%+v", m)
	}
}

func TestSetModelTakesEffectWithNothingRestarted(t *testing.T) {
	s := settingsIn(t, localBackend)
	got, err := s.SetModel(api.SetModelParams{Model: "chosen", Backend: "local"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Ready || got.Model.Default != "chosen" {
		t.Fatalf("%+v", got)
	}
	list := s.Models()
	if list.Source != "app" || list.Locked || list.Default != "chosen" || list.Backend != "local" {
		t.Fatalf("%+v", list)
	}
	if !list.Models[len(list.Models)-1].Default {
		t.Fatalf("%+v", list.Models)
	}
}

func TestSetModelSaysWhenTheChoiceCantRun(t *testing.T) {
	s := settingsIn(t, "")
	got, err := s.SetModel(api.SetModelParams{Model: "claude-test"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Ready || got.Model.ReasonCode != api.ReasonHeld || got.Model.Default != "claude-test" {
		t.Fatalf("%+v", got)
	}
}

func TestSetModelRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		conf string
		p    api.SetModelParams
		want error
	}{
		"not a name":                 {"", api.SetModelParams{Model: "a b"}, api.ErrBadSetting},
		"empty":                      {"", api.SetModelParams{}, api.ErrBadSetting},
		"a key":                      {"", api.SetModelParams{Model: "sk-ant-api03-" + strings.Repeat("x", 40)}, api.ErrBadSetting},
		"undeclared backend":         {"", api.SetModelParams{Model: "m", Backend: "nosuch"}, api.ErrBadSetting},
		"a url":                      {localBackend, api.SetModelParams{Model: "m", Backend: "http://evil.example"}, api.ErrBadSetting},
		"not a name, with a backend": {localBackend, api.SetModelParams{Model: "a b", Backend: "local"}, api.ErrBadSetting},
		"routes nowhere":             {"", api.SetModelParams{Model: "mystery"}, api.ErrBadSetting},
		"omni.conf model":            {"[native]\nmodel = \"mine\"\n", api.SetModelParams{Model: "claude-x"}, api.ErrSettingLocked},
		"omni.conf backend":          {"[native]\nbackend = \"far\"\n" + twoBackends, api.SetModelParams{Model: "m", Backend: "local"}, api.ErrSettingLocked},
	} {
		t.Run(name, func(t *testing.T) {
			s := settingsIn(t, c.conf)
			if _, err := s.SetModel(c.p); !errors.Is(err, c.want) {
				t.Fatalf("%v", err)
			}
			if _, err := os.Stat(config.AppConfigPath(s.Home)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("wrote something: %v", err)
			}
		})
	}
}

func TestSetModelUnderABackendAPersonChose(t *testing.T) {
	s := settingsIn(t, "[native]\nbackend = \"local\"\n"+localBackend)
	got, err := s.SetModel(api.SetModelParams{Model: "mystery"})
	if err != nil || got.Model.Default != "mystery" || !got.Ready {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.SetModel(api.SetModelParams{Model: "other", Backend: "local"}); err != nil {
		t.Fatal(err)
	}
}

func TestSetModelKeepsLinks(t *testing.T) {
	s := settingsIn(t, "")
	if err := config.SaveApp(s.Home, config.AppSettings{Linked: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetModel(api.SetModelParams{Model: "claude-x"}); err != nil {
		t.Fatal(err)
	}
	app, err := config.LoadApp(s.Home)
	if err != nil || len(app.Linked) != 1 || app.Model != "claude-x" {
		t.Fatalf("%+v %v", app, err)
	}
}

// Choosing a backend replaces the last choice whole.
func TestSetModelClearsAnEarlierBackend(t *testing.T) {
	s := settingsIn(t, localBackend)
	if _, err := s.SetModel(api.SetModelParams{Model: "chosen", Backend: "local"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetModel(api.SetModelParams{Model: "claude-x"}); err != nil {
		t.Fatal(err)
	}
	if app, _ := config.LoadApp(s.Home); app.Backend != "" {
		t.Fatalf("%+v", app)
	}
}

// Nothing a client can set lifts the hold on real keys.
func TestSetModelLeavesTheHoldAlone(t *testing.T) {
	s := settingsIn(t, twoBackends)
	got, err := s.SetModel(api.SetModelParams{Model: "far-model", Backend: "far"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Ready || got.Model.ReasonCode != api.ReasonHeld {
		t.Fatalf("%+v", got)
	}
	if s.Settings().Sandbox.RealCredentials {
		t.Fatal("the hold moved")
	}
}

func TestSettingsSayWhatOmniKeeps(t *testing.T) {
	s := settingsIn(t, "[defaults]\nmode = \"record\"\n[defaults.record]\nenabled = true\n")
	sessions := filepath.Join(s.Home, "sessions", "not-a-session")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessions, "f"), make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	got := s.Settings()
	if got.Data.Home != s.Home || got.Data.Bytes != 1000 || got.Data.Partial || got.Data.Sessions != 0 {
		t.Fatalf("%+v", got.Data)
	}
	if !got.Data.Recording || !got.Data.Redact {
		t.Fatalf("%+v", got.Data)
	}
	if got.Sandbox.State != api.SandboxAvailable || got.Sandbox.RealCredentials {
		t.Fatalf("%+v", got.Sandbox)
	}
	joined := strings.Join(got.Sandbox.Rules, "\n")
	if !strings.Contains(joined, "real provider keys") || !strings.Contains(joined, "own permission rules") {
		t.Fatalf("%q", joined)
	}
}

func TestSettingsWhenRecordingIsOffOrKeysAreAllowed(t *testing.T) {
	s := settingsIn(t, "[native]\nallow_real_credentials = true\n[defaults]\nmode = \"off\"\n[defaults.record]\nenabled = true\n")
	got := s.Settings()
	if got.Data.Recording {
		t.Fatal("mode off records nothing")
	}
	if !got.Sandbox.RealCredentials || strings.Contains(strings.Join(got.Sandbox.Rules, "\n"), "real provider keys") {
		t.Fatalf("%+v", got.Sandbox)
	}
}

func TestSettingsReportABrokenSandbox(t *testing.T) {
	s := settingsIn(t, "")
	s.Readiness.Sandbox = func() error { return errors.New("bwrap is missing") }
	got := s.Settings().Sandbox
	if got.State != api.SandboxUnavailable || got.Detail != "bwrap is missing" {
		t.Fatalf("%+v", got)
	}
}

func TestACountThatRunsOutSaysSo(t *testing.T) {
	s := settingsIn(t, "")
	s.budget = 0
	if err := os.MkdirAll(filepath.Join(s.Home, "sessions", "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := s.Settings().Data; !got.Partial {
		t.Fatalf("%+v", got)
	}
}

func TestOneCountStands(t *testing.T) {
	s := settingsIn(t, "")
	dir := filepath.Join(s.Home, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.Settings()
	if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, 10), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.Settings().Data.Bytes; got != 0 {
		t.Fatalf("counted again: %d", got)
	}
}

// A value the daemon was started with is as much a person's choice as omni.conf.
func TestAnOverrideLocksTheDefault(t *testing.T) {
	s := settingsIn(t, "")
	s.Readiness.Models.Overrides = map[string]string{"native.model": "from-flag"}
	if got := s.Models(); !got.Locked || got.Default != "from-flag" {
		t.Fatalf("%+v", got)
	}
	if _, err := s.SetModel(api.SetModelParams{Model: "claude-x"}); !errors.Is(err, api.ErrSettingLocked) {
		t.Fatalf("%v", err)
	}
}
