package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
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
	var now atomic.Pointer[time.Time]
	start := time.Now()
	now.Store(&start)
	s.Probe.now = func() time.Time { return *now.Load() }
	f.install(t, "claude", "1.0", claudeOut)
	f.install(t, "codex", "1.0", codexOut)
	if a := agentNamed(t, s, "claude"); a.State != api.AgentSignedOut {
		t.Fatalf("%+v", a)
	}
	f.install(t, "claude", "1.0", claudeIn)
	later := start.Add(s.Probe.Fresh + time.Millisecond)
	now.Store(&later)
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

func linkedClaude(t *testing.T) (*fakeAgents, *Settings) {
	t.Helper()
	f := newFakeAgents(t)
	s := settingsIn(t, "")
	f.install(t, "claude", "1.0", claudeIn)
	f.install(t, "codex", "1.0", codexIn)
	if _, err := s.LinkAgent(api.AgentLinkParams{Agent: "claude", Linked: true}); err != nil {
		t.Fatal(err)
	}
	return f, s
}

// folderIn makes a folder and returns it as the daemon spells it.
func folderIn(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(append([]string{t.TempDir()}, parts...)...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := project.Canonical(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAgentCommandSaysHowToReachThisDaemon(t *testing.T) {
	f, s := linkedClaude(t)
	s.Self = filepath.Join(f.dir, "bundled", "omni")
	folder := folderIn(t, "shop")

	before := time.Now().UnixMilli()
	got, err := s.AgentCommand(api.AgentCommandParams{Agent: "cc", Path: folder})
	if err != nil {
		t.Fatal(err)
	}
	want := "cd " + folder + " && OMNI_HOME=" + s.Home + " " + s.Self + " claude"
	if got.Command != want {
		t.Fatalf("got  %s\nwant %s", got.Command, want)
	}
	if got.Path != folder || got.Kind != "wrapped:claude" || got.ProjectID != "" || got.AtMs < before {
		t.Fatalf("%+v", got)
	}

	// The omni a terminal finds is this one, in the home it finds by itself.
	self := filepath.Join(f.dir, "omni")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.Self = self
	t.Setenv("HOME", filepath.Dir(s.Home))
	s.Home = filepath.Join(filepath.Dir(s.Home), ".omni")
	if _, err = s.LinkAgent(api.AgentLinkParams{Agent: "claude", Linked: true}); err != nil {
		t.Fatal(err)
	}
	got, err = s.AgentCommand(api.AgentCommandParams{Agent: "claude", Path: folder})
	if err != nil {
		t.Fatal(err)
	}
	if got.Command != "cd "+folder+" && omni claude" {
		t.Fatal(got.Command)
	}

	// Another omni on PATH would put the session somewhere this daemon isn't.
	s.Self = filepath.Join(f.dir, "bundled", "omni")
	if got, _ = s.AgentCommand(api.AgentCommandParams{Agent: "claude", Path: folder}); got.Command != "cd "+folder+" && "+s.Self+" claude" {
		t.Fatal(got.Command)
	}
}

// The line is pasted into a shell, and a folder's name is anyone's to choose.
func TestAgentCommandSurvivesTheShell(t *testing.T) {
	f, s := linkedClaude(t)
	dir := folderIn(t, "it's $(touch pwned); `touch pwned`\nnext & \"line\"")
	s.Self = filepath.Join(f.dir, "a fake's omni")
	seen := filepath.Join(f.dir, "seen")
	script := fmt.Sprintf("#!/bin/sh\n/bin/pwd -P > %q\n/bin/echo \"$OMNI_HOME\" >> %q\n/bin/echo \"$@\" >> %q\n", seen, seen, seen)
	if err := os.WriteFile(s.Self, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s.Home = filepath.Join(folderIn(t, "a home's"), "omni")
	if _, err := s.LinkAgent(api.AgentLinkParams{Agent: "claude", Linked: true}); err != nil {
		t.Fatal(err)
	}

	got, err := s.AgentCommand(api.AgentCommandParams{Agent: "claude", Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	sh := exec.Command("/bin/sh", "-c", got.Command)
	sh.Dir = f.dir
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", got.Command, err, out)
	}
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if want := dir + "\n" + s.Home + "\nclaude\n"; string(data) != want {
		t.Fatalf("got  %q\nwant %q", data, want)
	}
	for _, where := range []string{f.dir, dir} {
		if _, err := os.Stat(filepath.Join(where, "pwned")); err == nil {
			t.Fatal("a folder's name ran as a command")
		}
	}
}

func TestAgentCommandUsesTheProjectsFolder(t *testing.T) {
	_, s := linkedClaude(t)
	store := project.NewStore(s.Home)
	docs, code := folderIn(t, "docs"), folderIn(t, "code")
	p, err := store.Create("", "shop", []event.Folder{{Path: docs, Access: event.AccessRO}, {Path: code, Access: event.AccessRW}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.AgentCommand(api.AgentCommandParams{Agent: "claude", ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != code || got.ProjectID != p.ID || !strings.Contains(got.Command, "cd "+code+" ") {
		t.Fatalf("%+v", got)
	}
	// A folder inside it lands in it, and the result says so.
	inner := filepath.Join(code, "api")
	if err := os.Mkdir(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err = s.AgentCommand(api.AgentCommandParams{Agent: "claude", Path: inner}); err != nil || got.ProjectID != p.ID || got.Path != inner {
		t.Fatalf("%+v %v", got, err)
	}

	if _, err = s.AgentCommand(api.AgentCommandParams{Agent: "claude", ProjectID: "nosuch"}); !errors.Is(err, project.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestAgentCommandRefuses(t *testing.T) {
	f, s := linkedClaude(t)
	folder := folderIn(t, "shop")
	ask := func(agent, path string) error {
		_, err := s.AgentCommand(api.AgentCommandParams{Agent: agent, Path: path})
		return err
	}

	if err := ask("nosuch", folder); !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("%v", err)
	}
	// Installed and signed in, and nobody chose to use it here.
	if err := ask("codex", folder); !errors.Is(err, api.ErrAgentNotReady) || !strings.Contains(err.Error(), "linked") {
		t.Fatalf("%v", err)
	}
	if err := ask("claude", filepath.Join(folder, "gone")); !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("%v", err)
	}
	file := filepath.Join(folder, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ask("claude", file); !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("%v", err)
	}
	// A session here would have no project and no folders, so nothing could find it.
	home := folderIn(t, "person")
	t.Setenv("HOME", home)
	if err := ask("claude", home); !errors.Is(err, project.ErrTooBroad) {
		t.Fatalf("%v", err)
	}

	f.install(t, "claude", "1.0", claudeOut)
	if err := ask("claude", folder); !errors.Is(err, api.ErrAgentNotReady) || !strings.Contains(err.Error(), "claude auth login") {
		t.Fatalf("%v", err)
	}
	os.Remove(filepath.Join(f.dir, "claude"))
	if err := ask("claude", folder); !errors.Is(err, api.ErrAgentNotReady) || !strings.Contains(err.Error(), "installed") {
		t.Fatalf("%v", err)
	}
}

// Asking starts nothing and makes nothing: the only thing an agent ever ran for is
// the two read-only status commands.
func TestAgentCommandStartsNothing(t *testing.T) {
	f, s := linkedClaude(t)
	if _, err := s.AgentCommand(api.AgentCommandParams{Agent: "claude", Path: folderIn(t, "shop")}); err != nil {
		t.Fatal(err)
	}
	for _, line := range f.ran(t) {
		switch line {
		case "claude --version", "claude auth status --json", "codex --version", "codex login status":
		default:
			t.Fatalf("ran %q", line)
		}
	}
	if projects, err := project.NewStore(s.Home).List(); err != nil || len(projects) != 0 {
		t.Fatalf("%+v %v", projects, err)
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
	if got.Ready || got.Model.ReasonCode != api.ReasonNoCredential || got.Model.Default != "claude-test" {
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
