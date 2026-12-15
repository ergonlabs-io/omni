package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	"github.com/ergonlabs-io/omni/internal/tools"
)

// helperKey is what every fake helper prints. It's split so that a search of these
// files doesn't find it, and it matches no credential pattern, so only the scans here
// would notice it.
const helperKey = "omni-fake" + "-helper-output-4f1d9c"

// fakeHelper writes a helper that leaves a mark each time it runs.
func fakeHelper(t *testing.T, body string) (path, mark string) {
	t.Helper()
	dir := t.TempDir()
	path, mark = filepath.Join(dir, "get-key"), filepath.Join(dir, "ran")
	text := "#!/bin/sh\necho ran >> " + mark + "\n" + body + "\n"
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, mark
}

func helperConf(url, helper, native string) string {
	return "[native]\nbackend = \"b\"\n" + native + "\n[backends.b]\napi_style = \"anthropic\"\nbase_url = \"" + url + "\"\n" +
		"api_key_helper = [\"" + helper + "\"]\n"
}

// notRan checks that no helper was run. A helper runs only when a request needs its key,
// and starts as that call is made, so the set having begun none says it, whoever started
// it and whoever stopped waiting for it; the mark is what one that began would have left.
func notRan(t *testing.T, set *keyhelper.Set, mark string) {
	t.Helper()
	// A helper started from a goroutine after this call would begin within the window.
	time.Sleep(200 * time.Millisecond) // sleep: bounded quiet window for a start that isn't synchronous with the request
	if n := set.Begun(); n != 0 {
		t.Fatalf("%d helper runs began", n)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("the helper ran")
	}
}

func helpers(t *testing.T, m *Models, o keyhelper.Options) {
	t.Helper()
	m.Helpers = keyhelper.New(o)
	t.Cleanup(m.Helpers.Close)
}

// The hold covers a helper before it can run: on a loopback backend, which is
// otherwise allowed, as much as on a remote one.
func TestTheHoldRefusesAHelper(t *testing.T) {
	path, mark := fakeHelper(t, "echo "+helperKey)
	for name, url := range map[string]string{
		"loopback": "http://127.0.0.1:1",
		"ipv6":     "http://[::1]:1",
		"remote":   "https://gateway.example.com",
	} {
		t.Run(name, func(t *testing.T) {
			m := modelsIn(t, helperConf(url, path, ""))
			helpers(t, &m, keyhelper.Options{})
			refused(t, m, "m")
			notRan(t, m.Helpers, mark)
			eff, err := config.LoadFrom(m.Home, NativeAgent, config.AgentDefaults{})
			if err != nil {
				t.Fatal(err)
			}
			if err := credentialHold(eff, "m"); err == nil {
				t.Fatal("credentialHold let it past")
			}
		})
	}
}

func TestAHeldHelperSaysSo(t *testing.T) {
	path, _ := fakeHelper(t, "echo "+helperKey)
	m := modelsIn(t, helperConf("http://127.0.0.1:1", path, ""))
	_, _, err := m.Provider(event.SessionMeta{Model: "m"})
	if err == nil || !strings.Contains(err.Error(), "api_key_helper") {
		t.Fatalf("%v", err)
	}
}

// Nothing a client or a repo can say gets a helper past it.
func TestNoRequestLiftsTheHoldOffAHelper(t *testing.T) {
	path, mark := fakeHelper(t, "echo "+helperKey)
	m := modelsIn(t, helperConf("http://127.0.0.1:1", path, ""))
	helpers(t, &m, keyhelper.Options{})
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, ".omni.conf"), []byte("[native]\n"+allowReal), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OMNI_NATIVE_ALLOW_REAL_CREDENTIALS", "true")
	for _, model := range []string{"m", "claude-test", "http://127.0.0.1:1"} {
		refused(t, m, model)
	}
	m.Overrides = map[string]string{"native.allow_real_credentials": "true"}
	if _, _, err := m.Provider(event.SessionMeta{Model: "m"}); err == nil {
		t.Fatal("-c lifted the hold")
	}
	notRan(t, m.Helpers, mark)
}

// Clients poll status, so it must not run anything, whatever the hold says.
func TestStatusDoesntRunAHelper(t *testing.T) {
	path, mark := fakeHelper(t, "echo "+helperKey)
	for name, native := range map[string]string{"held": "model = \"m\"\n", "overridden": "model = \"m\"\n" + allowReal} {
		t.Run(name, func(t *testing.T) {
			m := modelsIn(t, helperConf("http://127.0.0.1:1", path, native))
			helpers(t, &m, keyhelper.Options{})
			r := &Readiness{Models: m, Sandbox: func() error { return nil }}
			eff, err := config.LoadFrom(m.Home, NativeAgent, config.AgentDefaults{})
			if err != nil {
				t.Fatal(err)
			}
			status := r.model(eff)
			if name == "held" && status.ReasonCode != api.ReasonHeld {
				t.Fatalf("%+v", status)
			}
			if name == "overridden" && !status.Ready {
				t.Fatalf("%+v", status)
			}
			for _, p := range providers(eff, "m", m) {
				if p.Name == "b" && name == "held" && p.State != api.ProviderHeld {
					t.Fatalf("%+v", p)
				}
			}
			notRan(t, m.Helpers, mark)
		})
	}
}

// With the hold lifted a provider is still built with no key, so a hung helper can't
// be in the way of anything that only needs one built.
func TestBuildingAProviderDoesntRunAHelper(t *testing.T) {
	path, mark := fakeHelper(t, "sleep 300")
	m := modelsIn(t, helperConf("http://127.0.0.1:1", path, allowReal))
	helpers(t, &m, keyhelper.Options{})
	p, reach, err := m.Provider(event.SessionMeta{Model: "m"})
	if err != nil || p == nil || !reach.Overridden || !reach.Hosted {
		t.Fatalf("%v %v %v", p, reach, err)
	}
	notRan(t, m.Helpers, mark)
}

func TestSettingsTakeABackendsRetryKeys(t *testing.T) {
	m := modelsWith(t, `
[native]
backend = "b"

[backends.b]
base_url = "http://127.0.0.1:1"
max_attempts = 2
retry_budget = "90s"
`)
	l := m.Settings("any").Limits
	if l.MaxAttempts != 2 || l.RetryBudget != 90*time.Second {
		t.Fatalf("%+v", l)
	}
	m.Overrides = map[string]string{"backends.b.max_attempts": "7"}
	if l := m.Settings("any").Limits; l.MaxAttempts != 7 || l.RetryBudget != 90*time.Second {
		t.Fatalf("%+v", l)
	}
}

func TestABackendWithNoRetryKeysKeepsTheDefaults(t *testing.T) {
	m := modelsWith(t, "[native]\nbackend = \"b\"\n[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n")
	if l := m.Settings("any").Limits; l.MaxAttempts != 0 || l.RetryBudget != 0 {
		t.Fatalf("%+v", l)
	}
	if l := modelsWith(t, "").Settings("any").Limits; l.MaxAttempts != 0 || l.RetryBudget != 0 {
		t.Fatalf("%+v", l)
	}
}

// A retry key has to reach the loop: one attempt means the first 500 ends the turn.
func TestMaxAttemptsStopsARealRun(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	m := modelsIn(t, "[native]\nbackend = \"b\"\n[backends.b]\napi_style = \"anthropic\"\nbase_url = \""+upstream.URL+"\"\nmax_attempts = 2\n")
	runWithHelper(t, m, "", "had a problem on its side")
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("%d calls", calls)
	}
}

// helperRun is what's left of a session: its log, and every file under its home.
type helperRun struct {
	home, logText string
}

// finished is what a scripted model says last. The prompt says "done" by itself.
const finished = "all-finished-now"

// runWithHelper runs a session of m's config through the real provider path, in a
// daemon whose log goes to logs, until its files say until and it has gone idle.
func runWithHelper(t *testing.T, m Models, workspace, until string, logs ...*syncBuffer) helperRun {
	t.Helper()
	home, err := os.MkdirTemp("", "omni-helper")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	sink := &syncBuffer{}
	if len(logs) > 0 {
		sink = logs[0]
	}
	limits := func(model string) SessionSettings {
		s := m.Settings(model)
		s.Limits.Backoff = time.Millisecond
		s.Limits.IdleTimeout = time.Hour
		return s
	}
	c, _ := serveNative(t, home, sink, &Native{
		Provider: m.Provider,
		Capacity: capacity.New(capacity.Options{}),
		Confine:  func(api.NativeSession) (Confinement, error) { return unconfined{scratch: t.TempDir()}, nil },
		Settings: func(_ event.ProjectID, model string) SessionSettings { return limits(model) },
		Secrets:  known(m),
	})
	if workspace == "" {
		workspace = folder(t)
	}
	created := nativeCall[api.SessionResult](t, c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool { return strings.Contains(sessionText(t, home), until) }) {
		t.Fatalf("the session never said %q: %s", until, sessionText(t, home))
	}
	waitForState(t, c, created.ID, func(s api.Session) bool { return s.State == api.StateIdle })
	return helperRun{home: home, logText: sessionText(t, home)}
}

// known is a Native's Secrets for these models, if they have any.
func known(m Models) func() *tools.Secrets {
	if m.Secrets == nil {
		return nil
	}
	return m.Known
}

// providerRequest is the least a provider will send.
func providerRequest() provider.Request {
	return provider.Request{Body: []byte(`{"model":"m","stream":true,"messages":[]}`)}
}

// sessionText is every file under a daemon's home, as one string.
func sessionText(t *testing.T, home string) string {
	t.Helper()
	var all bytes.Buffer
	err := filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
		// A running session renames temporary files into place.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		all.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// requireKey fronts a script with a server that only takes key.
func requireKey(key string, seen *sync.Map, script ...replaybackend.Exchange) *httptest.Server {
	backend := replaybackend.Script(script...)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("x-api-key")
		seen.Store(got, true)
		if got != key {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"type":"authentication_error","message":"bad key ` + got + `"}}`))
			return
		}
		backend.ServeHTTP(w, r)
	}))
}

// The whole path, with a key that works: the key reaches the server, and a command the
// session runs looks for it in its environment and finds nothing. The key is then in no
// file under the daemon's home, nor in its log, nor in config show.
func TestAHelpersKeyGoesToTheServerAndNowhereElse(t *testing.T) {
	var seen sync.Map
	workspace := folder(t)
	upstream := requireKey(helperKey, &seen,
		anthropicReply("", "env > env.txt"), anthropicReply(finished, ""))
	t.Cleanup(upstream.Close)
	path, _ := fakeHelper(t, "echo "+helperKey)

	m := modelsIn(t, helperConf(upstream.URL, path, allowReal))
	logs := &syncBuffer{}
	var helperLog syncBuffer
	helpers(t, &m, keyhelper.Options{Logf: func(f string, a ...any) { fmt.Fprintf(&helperLog, f, a...) }})
	run := runWithHelper(t, m, workspace, finished, logs)

	if _, ok := seen.Load(helperKey); !ok {
		t.Fatal("the server never saw the key")
	}
	env, err := os.ReadFile(filepath.Join(workspace, "env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(env) == 0 {
		t.Fatal("the command saw no environment, so this proves nothing")
	}
	eff, err := config.LoadFrom(m.Home, NativeAgent, config.AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{
		"a command's environment": string(env),
		"the session's files":     run.logText,
		"the daemon's log":        logs.String(),
		"the helper's log":        helperLog.String(),
		"config show":             eff.Show(),
		"config check":            issuesText(eff),
		"the omni home":           sessionText(t, m.Home),
	} {
		if strings.Contains(text, helperKey) {
			t.Errorf("the key is in %s", where)
		}
	}
	if !strings.Contains(run.logText, loop.NoticeRealCredentials) {
		t.Error("a run on the override didn't say so")
	}
}

func TestAHelpersKeyIsTakenOutOfWhatASessionReads(t *testing.T) {
	var seen sync.Map
	workspace := folder(t)
	if err := os.WriteFile(filepath.Join(workspace, "cached"), []byte("cached "+helperKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := requireKey(helperKey, &seen, anthropicReply("", "cat cached"), anthropicReply(finished, ""))
	t.Cleanup(upstream.Close)
	path, _ := fakeHelper(t, "echo "+helperKey)

	m := modelsIn(t, helperConf(upstream.URL, path, allowReal))
	m.Secrets = tools.NewSecrets(nil)
	logs := &syncBuffer{}
	helpers(t, &m, keyhelper.Options{Seen: func(key string) { m.Secrets.Add(key) }})
	run := runWithHelper(t, m, workspace, finished, logs)

	if _, ok := seen.Load(helperKey); !ok {
		t.Fatal("the server never saw the key")
	}
	if !strings.Contains(run.logText, "cached "+tools.RedactedText) {
		t.Fatalf("the command's output isn't there, redacted: %s", run.logText)
	}
	for where, text := range map[string]string{"the session's files": run.logText, "the daemon's log": logs.String()} {
		if strings.Contains(text, helperKey) {
			t.Errorf("the key is in %s", where)
		}
	}
}

func issuesText(eff *config.Effective) string {
	var b strings.Builder
	for _, is := range eff.Check() {
		b.WriteString(is.String())
	}
	return b.String()
}

// A helper that fails, however it fails, stops the turn with a reason, sends nothing
// to the server, and leaves nothing of what it printed anywhere.
func TestAFailingHelperLeavesNoTraceOfItsOutput(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"non-zero":    {"echo " + helperKey + "\nexit 3", "exit status 3"},
		"on stderr":   {"echo " + helperKey + " >&2\nexit 1", "exit status 1"},
		"too much":    {"while :; do echo " + helperKey + "; done", "more than"},
		"hangs":       {"echo " + helperKey + "\nsleep 300", "gave no key"},
		"two lines":   {"echo note\necho " + helperKey, "other than one key"},
		"nothing":     {":", "printed nothing"},
		"with a word": {"echo key=" + helperKey + " extra", "other than one key"},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Error("a request went out")
			}))
			t.Cleanup(upstream.Close)
			path, _ := fakeHelper(t, c.body)
			m := modelsIn(t, helperConf(upstream.URL, path, allowReal))
			helpers(t, &m, keyhelper.Options{Timeout: time.Second})
			logs := &syncBuffer{}
			run := runWithHelper(t, m, "", c.want, logs)

			for where, text := range map[string]string{"session": run.logText, "log": logs.String()} {
				if strings.Contains(text, helperKey) {
					t.Errorf("the output is in the %s", where)
				}
			}
		})
	}
}

// A server that refuses a key gets a new one, which the same turn goes on with. The
// server quotes what it refused, and that is redacted from what the session logs.
func TestARefusedKeyIsReplacedInTheSameTurn(t *testing.T) {
	var seen sync.Map
	counter := filepath.Join(t.TempDir(), "n")
	path, _ := fakeHelper(t, `n=$(cat `+counter+` 2>/dev/null || echo 0); echo $((n+1)) > `+counter+`
if [ "$n" = 0 ]; then echo `+helperKey+`-old; else echo `+helperKey+`; fi`)
	upstream := requireKey(helperKey, &seen, anthropicReply(finished, ""))
	t.Cleanup(upstream.Close)

	m := modelsIn(t, helperConf(upstream.URL, path, allowReal))
	helpers(t, &m, keyhelper.Options{})
	run := runWithHelper(t, m, "", finished)
	if _, ok := seen.Load(helperKey + "-old"); !ok {
		t.Fatal("the first key never went out")
	}
	if strings.Contains(run.logText, helperKey) {
		t.Fatal("a key is in the session's log")
	}
}

// Sessions on other backends, and a daemon's own business, go on while one hangs.
func TestAHungHelperIsNoOnesProblemButItsBackends(t *testing.T) {
	path, mark := fakeHelper(t, "sleep 300")
	m := modelsIn(t, helperConf("http://127.0.0.1:1", path, "model = \"m\"\n"+allowReal))
	helpers(t, &m, keyhelper.Options{Timeout: time.Minute})
	p, _, err := m.Provider(event.SessionMeta{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := p.Stream(ctx, providerRequest())
		returned <- err
	}()
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		b, err := os.ReadFile(mark)
		return err == nil && len(b) > 0
	}) {
		t.Fatal("it never ran")
	}

	began := time.Now()
	r := &Readiness{Models: m, Sandbox: func() error { return nil }}
	eff, err := config.LoadFrom(m.Home, NativeAgent, config.AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.model(eff).Ready {
		t.Fatal("status changed")
	}
	if _, _, err := m.Provider(event.SessionMeta{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	m.Settings("m")
	m.Default()
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("took %s", took)
	}

	cancel()
	select {
	case err := <-returned:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(nativeTimeout):
		t.Fatal("an interrupted session is still waiting")
	}
	if b, err := os.ReadFile(mark); err != nil || strings.Count(string(b), "\n") != 1 {
		t.Fatalf("%q %v", b, err)
	}
}

func TestADaemonStopsAHelperWhenItStops(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	path, _ := fakeHelper(t, "echo $$ > "+pidFile+"\nexec sleep 300")
	m := modelsIn(t, helperConf("http://127.0.0.1:1", path, allowReal))
	m.Helpers = keyhelper.New(keyhelper.Options{Timeout: time.Minute})
	p, _, err := m.Provider(event.SessionMeta{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	returned := make(chan error, 1)
	go func() {
		_, err := p.Stream(context.Background(), providerRequest())
		returned <- err
	}()
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		b, err := os.ReadFile(pidFile)
		return err == nil && len(b) > 1
	}) {
		t.Fatal("it never ran")
	}
	m.Helpers.Close()
	select {
	case err := <-returned:
		if err == nil || !strings.Contains(err.Error(), "stopped with the daemon") {
			t.Fatalf("%v", err)
		}
	case <-time.After(nativeTimeout):
		t.Fatal("still waiting")
	}
	b, _ := os.ReadFile(pidFile)
	if _, err := strconv.Atoi(strings.TrimSpace(string(b))); err != nil {
		t.Fatal(err)
	}
}
