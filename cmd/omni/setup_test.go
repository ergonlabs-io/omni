//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	env := setupHome(t, "")
	stdout, stderr, err := omni(t, env, "status")
	if err != nil {
		t.Fatalf("%v %s", err, stderr)
	}
	for _, want := range []string{"not ready", "no default model", "sandbox", "recording off", "0 sessions"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("%q missing from %q", want, stdout)
		}
	}
	stdout, _, err = omni(t, env, "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Status   api.StatusResult   `json:"status"`
		Settings api.SettingsResult `json:"settings"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Ready || got.Settings.Data.Home == "" || len(got.Settings.Sandbox.Rules) == 0 {
		t.Fatalf("%+v", got)
	}
}

func TestSetupCommandsRefuseWhatTheyDontKnow(t *testing.T) {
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
	env := []string{config.HomeEnvVar + "=" + serveHome(t), "PATH=" + t.TempDir()}
	_, stderr, err := omni(t, env, "--dry-run", "claude")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "set `binary`") {
		t.Fatalf("%d %q", code, stderr)
	}
}

func TestStatusCountsSessions(t *testing.T) {
	env := setupHome(t, "")
	if _, _, err := omni(t, env, "sessions"); err != nil { // this starts the daemon
		t.Fatal(err)
	}
	createSession(t, dialDaemon(t, strings.TrimPrefix(env[0], config.HomeEnvVar+"=")), "counted")
	stdout, _, err := omni(t, env, "status")
	if err != nil || !strings.Contains(stdout, "1 sessions") {
		t.Fatalf("%v %q", err, stdout)
	}
}
