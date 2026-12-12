package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// addedKey is a fake key a person "added". It's split so that a search of these
// files doesn't find it whole, and only the scans here would notice it.
const addedKey = "sk-ant-api03-" + "FAKE-added-key-7c2e91"

// envKey is a different fake key, in the daemon's environment, which a native session
// must not use when one was added.
const envKey = "sk-ant-api03-" + "FAKE-env-key-55aa10"

// withKeys gives m a store on a keychain in memory.
func withKeys(t *testing.T, m *Models) *keychaintest.Fake {
	t.Helper()
	k := keychaintest.New()
	if m.Secrets == nil {
		m.Secrets = tools.NewSecrets(nil)
	}
	secrets := m.Secrets
	m.Keys = &apikeys.Store{Home: m.Home, K: k, Seen: func(v string) { secrets.Add(v) }}
	return k
}

func TestAnAddedKeyRunsOnlyTheProjectsItCovers(t *testing.T) {
	m := modelsIn(t, "")
	withKeys(t, &m)
	t.Setenv(provider.AnthropicKeyEnv, envKey)
	t.Setenv(provider.AnthropicTokenEnv, envKey)
	if _, _, err := m.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{Projects: []event.ProjectID{"prj_on"}}); err != nil {
		t.Fatal(err)
	}
	p, reach, err := m.Provider(event.SessionMeta{Model: "claude-test", ProjectID: "prj_on"})
	if err != nil || p == nil || reach.Overridden || !reach.Hosted {
		t.Fatalf("%v %v %v", p, reach, err)
	}
	for _, other := range []event.ProjectID{"prj_off", ""} {
		_, _, err := m.Provider(event.SessionMeta{Model: "claude-test", ProjectID: other})
		if err == nil || !strings.Contains(err.Error(), "omni key enable anthropic") {
			t.Fatalf("%q: %v", other, err)
		}
		if strings.Contains(err.Error(), addedKey) || strings.Contains(err.Error(), envKey) {
			t.Fatal("a key is in the message")
		}
	}
	// A key for one provider is no use to another.
	if _, _, err := m.Provider(event.SessionMeta{Model: "gpt-test", ProjectID: "prj_on"}); err == nil || !strings.Contains(err.Error(), "omni key add openai") {
		t.Fatalf("%v", err)
	}
	// A backend that takes a key is still held: an added key is for a provider's own API.
	rewrite(t, m, backendAt("https://api.example.com", "HOLD_KEY"))
	t.Setenv("HOLD_KEY", envKey)
	if _, _, err := m.Provider(event.SessionMeta{Model: "claude-test", ProjectID: "prj_on"}); err == nil || !strings.Contains(err.Error(), holdReason) {
		t.Fatalf("%v", err)
	}
}

// keySettings is a Settings with keys, projects and a log to look through.
func keySettings(t *testing.T, conf string) (*Settings, *keychaintest.Fake, *syncBuffer) {
	t.Helper()
	s := settingsIn(t, conf)
	k := withKeys(t, &s.Readiness.Models)
	s.Projects = project.NewStore(s.Home)
	logs := &syncBuffer{}
	s.Logf = log.New(logs, "", 0).Printf
	return s, k, logs
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestKeysAreAddedScopedAndRemovedThroughSettings(t *testing.T) {
	s, k, logs := keySettings(t, "")
	here := folder(t)
	added, err := s.AddKey(api.KeyAddParams{Provider: apikeys.Anthropic, Key: addedKey, Here: here})
	if err != nil {
		t.Fatal(err)
	}
	if !added.First || len(added.Budget.Lines) == 0 || added.Key.AllProjects || len(added.Key.Projects) != 1 || added.Key.Projects[0].Name == "" {
		t.Fatalf("%+v", added)
	}
	if k.Items()[apikeys.Anthropic] != addedKey {
		t.Fatal("the key isn't in the keychain")
	}
	p, found, err := s.Projects.Resolve(here)
	if err != nil || !found || p.ID != added.Key.Projects[0].ID {
		t.Fatalf("the project of the folder: %+v %v %v", p, found, err)
	}
	list := s.ListKeys()
	if len(list.Keys) != 2 || !list.Keys[0].Added || list.Keys[1].Added || list.Kept == "" {
		t.Fatalf("%+v", list)
	}
	scoped, err := s.ScopeKey(api.KeyScopeParams{Provider: apikeys.Anthropic, AllProjects: true})
	if err != nil || !scoped.AllProjects {
		t.Fatalf("%+v %v", scoped, err)
	}
	if _, err := s.ScopeKey(api.KeyScopeParams{Provider: apikeys.Anthropic, Projects: []event.ProjectID{"prj_nothere"}}); !errors.Is(err, api.ErrBadSetting) {
		t.Fatalf("a project omni doesn't know: %v", err)
	}
	second, err := s.AddKey(api.KeyAddParams{Provider: apikeys.OpenAI, Key: "sk-proj-FAKE-openai-key-0001"})
	if err != nil || second.First || second.Key.AllProjects || len(second.Key.Projects) != 0 {
		t.Fatalf("%+v %v", second, err)
	}
	gone, err := s.RemoveKey(api.KeyRef{Provider: apikeys.Anthropic})
	if err != nil || gone.Keys[0].Added {
		t.Fatalf("%+v %v", gone, err)
	}
	if _, ok := k.Items()[apikeys.Anthropic]; ok {
		t.Fatal("still in the keychain")
	}
	for where, text := range map[string]string{
		"the add's answer": jsonText(t, added), "the list": jsonText(t, list), "the daemon's log": logs.String(),
		"the omni home": sessionText(t, s.Home),
	} {
		if strings.Contains(text, addedKey) {
			t.Errorf("the key is in %s", where)
		}
	}
}

// A refusal never says what it was given: a subscription token, a key where a
// provider goes, or a provider that isn't one.
func TestRefusingAKeyNeverQuotesIt(t *testing.T) {
	s, k, logs := keySettings(t, "")
	for name, p := range map[string]api.KeyAddParams{
		"subscription":    {Provider: apikeys.Anthropic, Key: "sk-ant-oat01-" + "FAKE-subscription-123"},
		"key as provider": {Provider: addedKey, Key: addedKey},
		"not a project":   {Provider: apikeys.Anthropic, Key: addedKey, Projects: []event.ProjectID{"prj_missing"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.AddKey(p)
			if !errors.Is(err, api.ErrBadSetting) {
				t.Fatalf("%v", err)
			}
			if strings.Contains(err.Error(), "FAKE") {
				t.Fatalf("the key is in the error: %v", err)
			}
		})
	}
	if _, err := s.RemoveKey(api.KeyRef{Provider: addedKey}); err == nil || strings.Contains(err.Error(), "FAKE") {
		t.Fatalf("%v", err)
	}
	if len(k.Items()) != 0 || strings.Contains(logs.String(), "FAKE") {
		t.Fatal("something was kept or logged")
	}
}

func TestTheFirstKeyOffersADayCapAndOmniConfWins(t *testing.T) {
	s, _, _ := keySettings(t, "")
	added, err := s.AddKey(api.KeyAddParams{Provider: apikeys.Anthropic, Key: addedKey, AllProjects: true})
	if err != nil {
		t.Fatal(err)
	}
	if !added.First || added.Budget.Locked != "" || added.Budget.Limits.DayDollars != 0 || !strings.Contains(strings.Join(added.Budget.Lines, " "), "No spend cap") {
		t.Fatalf("%+v", added.Budget)
	}
	caps, err := s.SetDayCap(api.BudgetDayCapParams{DayMaxDollars: 5})
	if err != nil || caps.Limits.DayDollars != 5 {
		t.Fatalf("%+v %v", caps, err)
	}
	// The cap is [budget], which the breakers read.
	if b, err := s.Readiness.Models.Budget(); err != nil || b.DayDollars != 5 {
		t.Fatalf("the budget is %+v, %v", b, err)
	}
	for _, bad := range []float64{-1} {
		if _, err := s.SetDayCap(api.BudgetDayCapParams{DayMaxDollars: bad}); !errors.Is(err, api.ErrBadSetting) {
			t.Fatalf("%v: %v", bad, err)
		}
	}
	if caps, err := s.SetDayCap(api.BudgetDayCapParams{}); err != nil || caps.Limits.DayDollars != 0 {
		t.Fatalf("taking it away: %+v %v", caps, err)
	}

	rewrite(t, s.Readiness.Models, "[budget]\nday_max_dollars = 2.5\n")
	s.SetDayCap(api.BudgetDayCapParams{DayMaxDollars: 1}) // refused below, and must not write
	caps = s.budgetCaps()
	if caps.Locked == "" || caps.Limits.DayDollars != 2.5 {
		t.Fatalf("%+v", caps)
	}
	if _, err := s.SetDayCap(api.BudgetDayCapParams{DayMaxDollars: 100}); !errors.Is(err, api.ErrSettingLocked) {
		t.Fatalf("%v", err)
	}
	if app, _ := config.LoadApp(s.Home); app.DayMaxDollars != 0 {
		t.Fatalf("written under omni.conf's cap: %v", app.DayMaxDollars)
	}
}

// The whole path, with an added key: it reaches the server, and not the key in the
// environment. A command the session runs finds it in its environment nowhere, its
// output has it taken out, and it's in no file under the daemon's home, nor its log,
// nor config show.
func TestAnAddedKeyGoesToTheServerAndNowhereElse(t *testing.T) {
	var seen sync.Map
	workspace := folder(t)
	upstream := requireKey(addedKey, &seen,
		anthropicReply("", "env > env.txt"), anthropicReply(finished, ""))
	t.Cleanup(upstream.Close)

	m := modelsIn(t, "")
	t.Setenv(provider.AnthropicKeyEnv, envKey)
	withKeys(t, &m)
	m.bases = map[string]string{provider.FamilyAnthropic: upstream.URL}
	if _, _, err := m.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{All: true}); err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	run := runWithHelper(t, m, workspace, finished, logs)

	if _, ok := seen.Load(addedKey); !ok {
		t.Fatal("the server never saw the key")
	}
	if _, ok := seen.Load(envKey); ok {
		t.Fatal("the environment's key was sent")
	}
	env, err := os.ReadFile(filepath.Join(workspace, "env.txt"))
	if err != nil || len(env) == 0 {
		t.Fatalf("the command saw no environment, so this proves nothing: %v", err)
	}
	eff, err := config.LoadFrom(m.Home, NativeAgent, config.AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{
		"a command's environment": string(env),
		"the session's files":     run.logText,
		"the daemon's log":        logs.String(),
		"config show":             eff.Show(),
		"config check":            issuesText(eff),
		"the omni home":           sessionText(t, m.Home),
	} {
		if i := strings.Index(text, addedKey); i >= 0 {
			t.Errorf("the key is in %s: %q", where, text[max(0, i-300):min(len(text), i+100)])
		}
	}
}

// A key that turns up in a command's output anyway, as from a file a person left it
// in, is taken out of what the session keeps.
func TestAnAddedKeyIsTakenOutOfWhatASessionReads(t *testing.T) {
	var seen sync.Map
	workspace := folder(t)
	if err := os.WriteFile(filepath.Join(workspace, "cached"), []byte("cached "+addedKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := requireKey(addedKey, &seen, anthropicReply("", "cat cached"), anthropicReply(finished, ""))
	t.Cleanup(upstream.Close)
	m := modelsIn(t, "")
	withKeys(t, &m)
	m.bases = map[string]string{provider.FamilyAnthropic: upstream.URL}
	if _, _, err := m.Keys.Add(apikeys.Anthropic, addedKey, apikeys.Scope{All: true}); err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	run := runWithHelper(t, m, workspace, finished, logs)
	if !strings.Contains(run.logText, "cached "+tools.RedactedText) {
		t.Fatalf("the command's output isn't there, redacted: %s", run.logText)
	}
	if strings.Contains(logs.String(), addedKey) {
		t.Error("the key is in the daemon's log")
	}
}

// In a real daemon and the real sandbox: a key added through the API runs a session in
// the project it covers, and the session's command can't find it in its environment or
// in omni's home.
func TestASandboxedCommandCantReadAnAddedKey(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	for _, name := range []string{provider.AnthropicKeyEnv, provider.AnthropicTokenEnv, provider.OpenAIKeyEnv} {
		t.Setenv(name, "")
	}
	home := testHome(t)
	t.Setenv(config.HomeEnvVar, home)
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte("[native]\nmodel = \"claude-test\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(home, apikeys.FileName)
	var seen sync.Map
	upstream := requireKey(addedKey, &seen,
		anthropicReply("", "env > env.txt; cat "+record+" > record.txt 2>&1; cat "+record),
		anthropicReply("done", ""))
	t.Cleanup(upstream.Close)

	keys := keychaintest.New()
	newKeys = func(home string, seen func(string)) *apikeys.Store {
		return &apikeys.Store{Home: home, K: keys, Seen: seen}
	}
	familyBases = map[string]string{provider.FamilyAnthropic: upstream.URL}
	t.Cleanup(func() { newKeys, familyBases = apikeys.New, nil })

	var daemonLog bytes.Buffer
	var logMu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, home, log.New(writerFunc(func(p []byte) (int, error) {
			logMu.Lock()
			defer logMu.Unlock()
			return daemonLog.Write(p)
		}), "", 0), 5*time.Millisecond, Options{})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	waitFor(t, func() bool { return Ready(home) })
	c, _, err := api.Dial(context.Background(), PathsFor(home).Socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })

	workspace := folder(t)
	added := nativeCall[api.KeyAddResult](t, c, "key.add", api.KeyAddParams{Provider: apikeys.Anthropic, Key: addedKey, Here: workspace})
	if !added.First || len(added.Key.Projects) != 1 {
		t.Fatalf("%+v", added)
	}
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	if created.ProjectID != added.Key.Projects[0].ID {
		t.Fatalf("the session is in %s, the key covers %s", created.ProjectID, added.Key.Projects[0].ID)
	}
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > 5 })

	if _, ok := seen.Load(addedKey); !ok {
		t.Fatal("the server never saw the key")
	}
	env, err := os.ReadFile(filepath.Join(workspace, "env.txt"))
	if err != nil || len(env) == 0 {
		t.Fatalf("the command saw no environment, so this proves nothing: %v", err)
	}
	rec, _ := os.ReadFile(filepath.Join(workspace, "record.txt"))
	if strings.Contains(string(rec), apikeys.Anthropic) {
		t.Errorf("the command read omni's record of keys: %s", rec)
	}
	logMu.Lock()
	logged := daemonLog.String()
	logMu.Unlock()
	for where, text := range map[string]string{
		"a command's environment": string(env),
		"what a command read":     string(rec),
		"the daemon's log":        logged,
		"the omni home":           sessionText(t, home),
		"the workspace":           sessionText(t, workspace),
	} {
		if strings.Contains(text, addedKey) {
			t.Errorf("the key is in %s", where)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// With no keyring a key goes in a file, and the list says so in words a person can
// act on: where the file is, that it isn't encrypted, and who else can read it.
func TestAKeyKeptInAFileIsListedWithAWarning(t *testing.T) {
	s, _, _ := keySettings(t, "")
	if list := s.ListKeys(); list.Problem != "" {
		t.Fatalf("no key yet, and the list warns: %q", list.Problem)
	}
	store := s.Readiness.Models.Keys
	store.K = keychain.None()
	secrets := filepath.Join(store.Home, apikeys.SecretsFileName)
	store.Fallback = keychain.File(secrets)
	if _, err := s.AddKey(api.KeyAddParams{Provider: apikeys.Anthropic, Key: addedKey, AllProjects: true}); err != nil {
		t.Fatal(err)
	}
	problem := s.ListKeys().Problem
	for _, want := range []string{"warning: ", "no keyring", secrets, "unencrypted", "0600", "outside a session's sandbox"} {
		if !strings.Contains(problem, want) {
			t.Errorf("the list's warning %q doesn't say %q", problem, want)
		}
	}
	if strings.Contains(problem, addedKey) {
		t.Error("the warning quotes the key")
	}
}
