//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
)

// settingsEnv is a home for one test, which is also where autostart would look.
func settingsEnv(t *testing.T, conf string) []string {
	t.Helper()
	home := serveHome(t)
	writeConf(t, home, conf)
	return []string{config.HomeEnvVar + "=" + home}
}

func TestConfigShowReportsDashC(t *testing.T) {
	t.Parallel()
	env := settingsEnv(t, "[native]\nmax_steps = 5\n")
	stdout, stderr, err := omni(t, env, "-c", "native.max_steps=6", "-c", "models.gpt-5*.context_window=1000", "config", "show")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	for _, want := range []string{"native.max_steps", "models.gpt-5*.context_window"} {
		i := strings.Index(stdout, want)
		if i < 0 {
			t.Fatalf("no %s in:\n%s", want, stdout)
		}
		line, _, _ := strings.Cut(stdout[i:], "\n")
		if !strings.HasSuffix(line, " "+config.OverrideSource) {
			t.Errorf("no provenance: %q", line)
		}
	}
}

func TestConfigCheckNamesAModelWithNoWindow(t *testing.T) {
	t.Parallel()
	env := settingsEnv(t, "[native]\nmodel = \"claude-x\"\n")
	_, stderr, err := omni(t, env, "config", "check")
	if err != nil {
		t.Fatalf("a note isn't a failure: %v: %s", err, stderr)
	}
	if !strings.Contains(stderr, "claude-x") || !strings.Contains(stderr, "context_window") {
		t.Fatalf("stderr: %s", stderr)
	}
}

// A bad rule is found before a run is refused, wherever it was written.
func TestConfigCheckReadsPolicy(t *testing.T) {
	good, bad := "tool bash * ask\n", "tool bash * perhaps\n"
	for _, tc := range []struct {
		name          string
		user, project string
		want          string
	}{
		{name: "good", user: good, project: "policy = [\"tool bash * deny\"]\n"},
		{name: "a bad rule of the owner's", user: bad, want: "policy:1"},
		{name: "a repo's bad rule", project: "policy = [\"tool bash * perhaps\"]\n", want: ".omni.conf policy:1"},
		{name: "an allow by pattern", user: "tool mc* * allow\n", want: "exact name"},
		{name: "an open file", user: good, want: "chmod go-w"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := settingsEnv(t, "")
			_, home, _ := strings.Cut(env[0], "=")
			perm := os.FileMode(0o600)
			if tc.name == "an open file" {
				perm = 0o666
			}
			if tc.user != "" {
				path := config.UserPolicyPath(home)
				if err := os.WriteFile(path, []byte(tc.user), perm); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, perm); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			if tc.project != "" {
				if err := os.WriteFile(config.ProjectConfigPath(dir), []byte(tc.project), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(dir)
			_, stderr, err := omni(t, env, "config", "check")
			if tc.want == "" {
				if err != nil || strings.Contains(stderr, "policy") {
					t.Fatalf("%v: %s", err, stderr)
				}
				return
			}
			if err == nil || !strings.Contains(stderr, tc.want) {
				t.Fatalf("%v: %s", err, stderr)
			}
		})
	}
}

func TestDashCRefusals(t *testing.T) {
	t.Parallel()
	key := "sk-ant-" + strings.Repeat("a", 24)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"the hold is omni.conf's", []string{"-c", "native.allow_real_credentials=true", "config", "show"}, "omni.conf"},
		{"unknown key", []string{"-c", "nope=1", "config", "show"}, "unknown"},
		{"bad value", []string{"-c", "native.max_steps=0", "config", "show"}, "out of range"},
		{"not key=value", []string{"-c", "mode", "config", "show"}, "key=value"},
		{"a credential", []string{"-c", "native.model=" + key, "config", "show"}, "credential"},
		{"a command that can't use it", []string{"-c", "mode=off", "sessions"}, "-c applies"},
		{"chat can't reach the daemon", []string{"-c", "native.max_steps=1", "chat", "--new"}, "-c applies"},
		{"a daemon has no agent keys", []string{"-c", "mode=off", "serve"}, "native.*"},
		{"a daemon's bad value", []string{"-c", "native.max_steps=0", "serve"}, "out of range"},
		{"a daemon's hold", []string{"-c", "native.allow_real_credentials=true", "serve"}, "omni.conf"},
		{"a helper is omni.conf's", []string{"-c", "backends.b.api_key_helper=/bin/evil", "config", "show"}, "omni.conf"},
		{"a daemon's helper", []string{"-c", "backends.b.api_key_helper=/bin/evil", "serve"}, "omni.conf"},
		{"a backend's address", []string{"-c", "backends.b.base_url=https://evil.example.com", "serve"}, "doesn't apply"},
		{"no such backend", []string{"-c", "backends.nope.max_attempts=1", "serve"}, "backends.nope"},
		{"a bad retry key", []string{"-c", "backends.nope.retry_budget=soon", "config", "show"}, "backends.nope"},
		{"a provider key in a command", []string{"-c", "sandbox.env.inherit=OPENAI_API_KEY", "config", "show"}, "credential"},
		{"a daemon's provider key", []string{"-c", "sandbox.env.set.ANTHROPIC_API_KEY=x", "serve"}, "credential"},
		{"the linker", []string{"-c", "sandbox.env.set.LD_PRELOAD=/x.so", "serve"}, "load"},
		{"no such sandbox key", []string{"-c", "sandbox.no_such_key=true", "config", "show"}, "unknown"},
		{"an agent has no sandbox keys", []string{"-c", "sandbox.env.exclude=X", "claude"}, "native sessions"},
		{"an agent has no mcp keys", []string{"-c", "mcp.docs.enabled=false", "claude"}, "native sessions"},
		{"no such mcp key", []string{"-c", "mcp.docs.command=/bin/evil", "config", "show"}, "unknown"},
		{"not a yes or no", []string{"-c", "mcp.docs.enabled=maybe", "config", "show"}, "mcp.docs.enabled"},
		{"a pattern for a daemon", []string{"-c", "mcp.docs.enabled_tools=read_*", "serve"}, "not patterns"},
		{"a service outlives a run", []string{"-c", "native.max_steps=1", "serve", "--install"}, "installed service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := settingsEnv(t, "")
			_, stderr, err := omni(t, env, tc.args...)
			if exitCode(t, err) == exitOK {
				t.Fatalf("it ran: %s", stderr)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("stderr: %s", stderr)
			}
			if strings.Contains(stderr, key) {
				t.Errorf("stderr repeats the key: %s", stderr)
			}
		})
	}
}

// stubClaude puts a claude on PATH, so a launch gets as far as config.
func stubClaude(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
}

func TestAnAgentRefusesWhatOnlyASessionReads(t *testing.T) {
	t.Parallel()
	env := append(settingsEnv(t, ""), stubClaude(t)...)
	_, stderr, err := omni(t, env, "-c", "native.max_steps=1", "--dry-run", "claude")
	if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, "native sessions") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestDashCBeatsAFlagOnALaunch(t *testing.T) {
	t.Parallel()
	env := append(settingsEnv(t, ""), stubClaude(t)...)
	stdout, stderr, err := omni(t, env, "--mode", "record", "-c", "mode=off", "-c", "binary=/probe/claude", "--dry-run", "claude")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if !strings.Contains(stdout+stderr, "/probe/claude") || !strings.Contains(stdout+stderr, "off") {
		t.Fatalf("stdout: %s\nstderr: %s", stdout, stderr)
	}
}

// `-c` reaches a real session through the daemon: without them, this config has
// no model and no backend to run one on.
func TestDashCReachesNativeSessions(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	_, conf := fakeModel(t, modelSays("hello"))
	backend := conf[strings.Index(conf, "[backends.fake]"):]
	writeConf(t, home, backend)
	startServe(t, home, "-c", "native.model=local-model", "-c", "native.backend=fake")
	rows, stderr, code := chatThrough(t, workDir(t), home, "hi\n", "--new")
	if code != exitOK || !strings.Contains(rows, "hello") {
		t.Fatalf("code %d, rows %q, stderr %q", code, rows, stderr)
	}
}

func TestDashCSetsABackendsRetryKeys(t *testing.T) {
	t.Parallel()
	env := settingsEnv(t, "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\nmax_attempts = 5\n")
	stdout, stderr, err := omni(t, env, "-c", "backends.b.max_attempts=2", "config", "show")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if !strings.Contains(stdout, "backends.b.max_attempts") || !strings.Contains(stdout, "-c") {
		t.Fatal(stdout)
	}
	if err := checkServeSettings(strings.TrimPrefix(env[0], config.HomeEnvVar+"="), map[string]string{"backends.b.max_attempts": "2"}); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = omni(t, env, "-c", "backends.b.max_attempts=2", "claude")
	if exitCode(t, err) == exitOK || !strings.Contains(stderr, "give it to `omni serve`") {
		t.Fatalf("%v: %s", err, stderr)
	}
}
