//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// fakeAgentDir holds a fake claude and codex, signed in and signed out, for the
// daemon a test starts. No test gets near a real login.
func fakeAgentDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, status string) {
		body := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in --version) /bin/echo 1.2.3 ;; *) %s ;; esac\n", status)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("claude", `/bin/echo '{"loggedIn":true,"authMethod":"claude.ai"}'`)
	write("codex", `/bin/echo 'Not logged in'; exit 1`)
	return dir
}

func setupHome(t *testing.T, conf string) []string {
	t.Helper()
	home := serveHome(t)
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{config.HomeEnvVar + "=" + home, "PATH=" + fakeAgentDir(t) + ":/usr/bin:/bin"}
}

const setupBackend = `
[backends.local]
base_url = "http://127.0.0.1:1"
api_style = "openai"
model = "local-model"
`

func TestAgentsCommand(t *testing.T) {
	t.Parallel()
	env := setupHome(t, "")
	stdout, stderr, err := omni(t, env, "agents")
	if err != nil {
		t.Fatalf("%v %s", err, stderr)
	}
	for _, want := range []string{"signed_in", "signed_out", "1.2.3", "codex login"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("%q missing from %q", want, stdout)
		}
	}
	if strings.Contains(stdout, "claude auth login") {
		t.Fatalf("offered a sign-in to an agent that has one: %q", stdout)
	}

	stdout, _, err = omni(t, env, "agents", "link", "claude")
	if err != nil || !strings.Contains(stdout, "its own permission rules") {
		t.Fatalf("%v %q", err, stdout)
	}
	_, stderr, err = omni(t, env, "agents", "link", "codex")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "codex login") {
		t.Fatalf("%d %q", code, stderr)
	}

	stdout, _, err = omni(t, env, "agents", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got api.AgentStatusResult
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("%q: %v", stdout, err)
	}
	if len(got.Agents) != 2 || !got.Agents[0].Linked || got.Agents[1].Linked {
		t.Fatalf("%+v", got)
	}

	if _, _, err = omni(t, env, "agents", "unlink", "claude"); err != nil {
		t.Fatal(err)
	}
	stdout, _, _ = omni(t, env, "agents", "--json")
	if strings.Contains(stdout, `"linked":true`) {
		t.Fatalf("%q", stdout)
	}
}

func TestModelsCommand(t *testing.T) {
	t.Parallel()
	env := setupHome(t, setupBackend)
	stdout, _, err := omni(t, env, "models")
	if err != nil || !strings.Contains(stdout, "local-model") {
		t.Fatalf("%v %q", err, stdout)
	}
	stdout, stderr, err := omni(t, env, "models", "set", "local-model", "--backend", "local")
	if err != nil || !strings.Contains(stdout, "new sessions use local-model") || strings.Contains(stderr, "can't run") {
		t.Fatalf("%v %q %q", err, stdout, stderr)
	}
	stdout, _, err = omni(t, env, "models", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got api.ModelListResult
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Default != "local-model" || got.Source != "app" || !got.Models[0].Default {
		t.Fatalf("%+v", got)
	}

	_, stderr, err = omni(t, env, "models", "set", "m", "--backend=nosuch")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "declares no backend") {
		t.Fatalf("%d %q", code, stderr)
	}
	_, stderr, err = omni(t, env, "models", "set", "claude-x")
	if err != nil || !strings.Contains(stderr, "can't run yet") {
		t.Fatalf("%v %q", err, stderr)
	}
}

func TestStatusCommand(t *testing.T) {
	t.Parallel()
	env := setupHome(t, "")
	stdout, stderr, err := omni(t, env, "status")
	if err != nil {
		t.Fatalf("%v %s", err, stderr)
	}
	for _, want := range []string{"not ready", "no default model", "sandbox", "recording off", "0 sessions",
		"browser   on", "levels    the browser on practice sites on this computer: allowed", "the browser on real websites: allowed", "the browser on websites you're signed in to: not yet", "No setting turns them on"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("%q missing from %q", want, stdout)
		}
	}
	// On a Mac this home has no Chrome for Testing, and status says so without a
	// command for an agent to run, then how a person at a terminal installs it.
	if runtime.GOOS == "darwin" && (!strings.Contains(stdout, "browser   on, not ready") || !strings.Contains(stdout, "The omni app can download it")) {
		t.Fatalf("no Chrome for Testing isn't said: %q", stdout)
	}

	// A browser omni.conf turns off is allowed nothing, so no level is listed.
	off := setupHome(t, "[native]\nfirst_party_servers = []\n")
	stdout, stderr, err = omni(t, off, "status")
	if err != nil {
		t.Fatalf("%v %s", err, stderr)
	}
	if !strings.Contains(stdout, "browser   off") || !strings.Contains(stdout, "Take that line out") || strings.Contains(stdout, "allowed") {
		t.Fatalf("a browser that's off: %q", stdout)
	}
	stdout, _, err = omni(t, env, "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		SchemaVersion int                `json:"schema_version"`
		Status        api.StatusResult   `json:"status"`
		Settings      api.SettingsResult `json:"settings"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.SchemaVersion != 1 || got.Status.Ready || got.Settings.Data.Home == "" || len(got.Settings.Sandbox.Rules) == 0 {
		t.Fatalf("%+v", got)
	}
}

func TestSetupCommandsRefuseWhatTheyDontKnow(t *testing.T) {
	t.Parallel()
	env := setupHome(t, "")
	for _, args := range [][]string{
		{"status", "extra"}, {"status", "--nope"},
		{"agents", "nope"}, {"agents", "link"}, {"agents", "link", "a", "b"},
		{"models", "nope"}, {"models", "set"}, {"models", "set", "a", "b"},
		{"models", "--backend"}, {"models", "--backend", "x"},
	} {
		if _, _, err := omni(t, env, args...); exitCode(t, err) != exitUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, verb := range []string{"status", "agents", "models"} {
		stdout, _, err := omni(t, env, verb, "--help")
		if err != nil || !strings.Contains(stdout, "USAGE") {
			t.Errorf("%s: %v %q", verb, err, stdout)
		}
	}
}

// A launch and agent.status have to agree on which program an agent is.
func TestALaunchUsesTheConfiguredBinary(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	bin := filepath.Join(fakeAgentDir(t), "claude")
	conf := fmt.Sprintf("[agents.claude]\nbinary = %q\n", bin)
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{config.HomeEnvVar + "=" + home, "PATH=" + t.TempDir()}
	stdout, stderr, err := omni(t, env, "--dry-run", "claude")
	if err != nil || !strings.Contains(stdout, bin) {
		t.Fatalf("%v\n%s\n%s", err, stdout, stderr)
	}
}

func TestALaunchWithNoBinarySaysSo(t *testing.T) {
	t.Parallel()
	env := []string{config.HomeEnvVar + "=" + serveHome(t), "PATH=" + t.TempDir()}
	_, stderr, err := omni(t, env, "--dry-run", "claude")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "set `binary`") {
		t.Fatalf("%d %q", code, stderr)
	}
}

func TestStatusCountsSessions(t *testing.T) {
	t.Parallel()
	env := setupHome(t, "")
	if _, _, err := omni(t, env, "session"); err != nil { // this starts the daemon
		t.Fatal(err)
	}
	createSession(t, dialDaemon(t, strings.TrimPrefix(env[0], config.HomeEnvVar+"=")), "counted")
	stdout, _, err := omni(t, env, "status")
	if err != nil || !strings.Contains(stdout, "1 sessions") {
		t.Fatalf("%v %q", err, stdout)
	}
}

const gatewayTestKey = "test-gateway-key-not-real"

// runWithInput is omni with something on stdin.
func runWithInput(t *testing.T, env []string, input string, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(append(os.Environ(), leashEnv(t)), env...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(input)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	return out.String(), errb.String(), err
}

func TestGatewayCommand(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+gatewayTestKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"gw-model"}]}`)
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{}}}\n\n")
		}
	}))
	defer srv.Close()
	env := setupHome(t, "[native]\nallow_real_credentials = true\n")
	home := strings.TrimPrefix(env[0], config.HomeEnvVar+"=")

	stdout, stderr, err := runWithInput(t, env, gatewayTestKey+"\n", "gateway", "add", "acme", "--url", srv.URL, "--auth", "bearer")
	if err != nil || !strings.Contains(stdout, "saved acme") {
		t.Fatalf("%v %q %q", err, stdout, stderr)
	}
	stdout, stderr, err = omni(t, env, "gateway", "test", "acme")
	if err != nil || !strings.Contains(stdout, "acme works") {
		t.Fatalf("%v %q %q", err, stdout, stderr)
	}
	stdout, stderr, err = omni(t, env, "models")
	if err != nil || !strings.Contains(stdout, "gw-model") {
		t.Fatalf("%v %q %q", err, stdout, stderr)
	}
	stdout, stderr, err = omni(t, env, "gateway", "use", "acme")
	if err != nil || !strings.Contains(stdout, "on this machine") {
		t.Fatalf("%v %q %q", err, stdout, stderr)
	}
	stdout, stderr, err = omni(t, env, "gateway", "--json")
	if err != nil {
		t.Fatalf("%v %q", err, stderr)
	}
	var list api.GatewayListResult
	if err := json.Unmarshal([]byte(stdout), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Gateways) != 1 || !list.Gateways[0].Selected || !list.Gateways[0].KeySaved {
		t.Fatalf("%+v", list)
	}
	if strings.Contains(stdout, gatewayTestKey) {
		t.Fatal("a listing holds the key")
	}
	// Every file but the credentials file, the daemon's log among them.
	filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || path == config.CredentialsPath(home) {
			return nil
		}
		if data, _ := os.ReadFile(path); bytes.Contains(data, []byte(gatewayTestKey)) {
			t.Errorf("%s holds the key", path)
		}
		return nil
	})
	if stdout, stderr, err = omni(t, env, "gateway", "remove", "acme"); err != nil {
		t.Fatalf("%v %q %q", err, stdout, stderr)
	}
	if data, _ := os.ReadFile(config.CredentialsPath(home)); bytes.Contains(data, []byte(gatewayTestKey)) {
		t.Fatal("the key outlived the gateway")
	}
}

func TestGatewayTestUnderTheHoldSaysSoAndFails(t *testing.T) {
	t.Parallel()
	env := setupHome(t, "")
	// A key helper is still held: nothing in omni.conf lifted it, and it never runs.
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := omni(t, env, "gateway", "add", "acme", "--url", "https://gw.example.com", "--key-helper", helper); err != nil {
		t.Fatalf("%v %q", err, stderr)
	}
	_, stderr, err := omni(t, env, "gateway", "test", "acme", "--model", "m")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "didn't call acme") {
		t.Fatalf("%d %q", code, stderr)
	}
}

func TestGatewayKeyIsNeverAnArgument(t *testing.T) {
	t.Parallel()
	env := setupHome(t, "")
	for _, arg := range []string{"--key=" + gatewayTestKey, "--key"} {
		_, stderr, err := omni(t, env, "gateway", "add", "acme", "--url", "https://gw.example.com", arg)
		if code := exitCode(t, err); code != exitUsage || strings.Contains(stderr, gatewayTestKey) || !strings.Contains(stderr, "never an argument") {
			t.Fatalf("%d %q", code, stderr)
		}
	}
}

// A gateway's words stop at the daemon, so what it lists can't reach the terminal.
func TestAGatewaysWordsDontReachTheTerminal(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"\u001b]0;pwned\u0007 any words"}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	env := setupHome(t, "[native]\nallow_real_credentials = true\n")
	if _, stderr, err := runWithInput(t, env, gatewayTestKey+"\n", "gateway", "add", "acme", "--url", srv.URL); err != nil {
		t.Fatalf("%v %q", err, stderr)
	}
	stdout, stderr, err := omni(t, env, "gateway", "test", "acme")
	if err == nil || strings.Contains(stdout+stderr, "\x1b") || strings.Contains(stdout+stderr, "pwned") {
		t.Fatalf("%v %q %q", err, stdout, stderr)
	}
}

func TestGatewayChangeNeedsAGateway(t *testing.T) {
	t.Parallel()
	env := setupHome(t, "")
	_, stderr, err := omni(t, env, "gateway", "change", "nobody", "--url", "http://127.0.0.1:1", "--no-key")
	if err == nil || !strings.Contains(stderr, "no gateway called nobody") {
		t.Fatalf("%v %q", err, stderr)
	}
}
