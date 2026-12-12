//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/testenv"
)

func relayCLI(t *testing.T, env []string, args ...string) string {
	t.Helper()
	out, stderr, err := omni(t, env, args...)
	if err != nil {
		t.Fatalf("omni %v: %v\nstdout: %s\nstderr: %s", args, err, out, stderr)
	}
	return out
}

func relayStatus(t *testing.T, env []string) []api.RelayStatus {
	t.Helper()
	var doc struct{ Status api.StatusResult }
	out := relayCLI(t, env, "status", "--json")
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("status: %v: %s", err, out)
	}
	return doc.Status.Relays
}

func relaySessions(t *testing.T, env []string, args ...string) []api.Session {
	t.Helper()
	var doc struct{ Sessions []api.Session }
	out := relayCLI(t, env, append([]string{"sessions", "--json"}, args...)...)
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("sessions: %v: %s", err, out)
	}
	return doc.Sessions
}

// pairRelayCLI uses the code printed by one CLI process in the other process.
func pairRelayCLI(t *testing.T, hostEnv, controllerEnv []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "peers", "pair", "--name", "sam-phone")
	cmd.Env = append(append(os.Environ(), leashEnv(t)), hostEnv...)
	cmd.WaitDelay = 2 * time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		cmd.Process.Kill()
		cmd.Wait()
	}()
	r := bufio.NewReader(pipe)
	line, err := r.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "Pairing code: ") {
		cancel()
		cmd.Wait()
		t.Fatalf("pairing code: %q: %v; %s", line, err, &stderr)
	}
	code := strings.TrimSpace(strings.TrimPrefix(line, "Pairing code: "))
	var rest bytes.Buffer
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		rest.ReadFrom(r)
	}()
	out := relayCLI(t, controllerEnv, "peers", "pair", code, "--name", "sam-desk")
	<-copied
	if err := cmd.Wait(); err != nil {
		t.Fatalf("pair host: %v: %s", err, &stderr)
	}
	a, b := safetyLine.FindStringSubmatch(rest.String()), safetyLine.FindStringSubmatch(out)
	if a == nil || b == nil || a[1] != b[1] {
		t.Fatalf("safety numbers differ:\nhost: %s\ncontroller: %s", &rest, out)
	}
}

func TestRelayTLSRemoteCLI(t *testing.T) {
	noKeys(t)
	relayServer := testenv.RelayTLS(t)
	origin := relayServer.Origin
	name, value, _ := strings.Cut(relayServer.Env(), "=")
	t.Setenv(name, value)
	host, controller := serveHome(t), serveHome(t)
	userA, userB := t.TempDir(), t.TempDir()
	machineEnv := func(home, user string) []string {
		return []string{config.HomeEnvVar + "=" + home, "HOME=" + user,
			"CODEX_HOME=" + filepath.Join(user, ".codex"), "CLAUDE_CONFIG_DIR=" + filepath.Join(user, ".claude")}
	}
	envA, envB := machineEnv(host, userA), machineEnv(controller, userB)
	// startServe and startOmniIn inherit these too; no child sees the real HOME.
	useHome := func(user string) {
		t.Setenv("HOME", user)
		t.Setenv("CODEX_HOME", filepath.Join(user, ".codex"))
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(user, ".claude"))
	}
	useHome(userA)
	hostModel, conf := fakeModel(t, modelSays("host ready"), modelRuns("printf relay-approved > ran"), modelSays("host command completed"))
	controllerModel, controllerConf := fakeModel(t)
	relays := fmt.Sprintf("\n[relay]\nurls = [%q]\n", origin)
	writeConf(t, host, conf+relays)
	writeConf(t, controller, controllerConf+relays)
	if err := os.WriteFile(config.UserPolicyPath(host), []byte("tool bash * ask\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	relayCLI(t, envA, "device", "sam-desk")
	relayCLI(t, envB, "device", "sam-phone")
	pairRelayCLI(t, envA, envB)
	relayCLI(t, envA, "peers", "mine", "sam-phone")
	relayCLI(t, envB, "peers", "mine", "sam-desk")
	relayCLI(t, envA, "peers", "allow", "sam-phone", "attach", "chat", "approve")
	startServe(t, host)

	// Create the host's project and session through chat, then share the project.
	dir := workDir(t)
	bootstrap := startOmniIn(t, dir, true, host, strings.NewReader("hello host\n"), "chat", "--new")
	var rows strings.Builder
	for line := range bootstrap.lines {
		rows.WriteString(line + "\n")
	}
	if code := bootstrap.wait(); code != exitOK || !strings.Contains(rows.String(), "host ready") {
		t.Fatalf("host chat: exit %d: %s\n%s", code, bootstrap.errb, &rows)
	}
	local := relaySessions(t, envA)
	if len(local) != 1 || local[0].ProjectID == "" {
		t.Fatalf("host sessions: %+v", local)
	}
	session := local[0]
	relayCLI(t, envA, "session", "rename", string(session.ID), "relay-work")
	relayCLI(t, envA, "project", "config", "set", "sharing", `[{audience = "my-devices", level = "control"}]`, "--project", string(session.ProjectID), "--yes")
	session = relaySessions(t, envA)[0]
	if parts := strings.Split(session.Address, "/"); len(parts) != 3 || parts[0] != "sam-desk" || parts[2] != "relay-work" {
		t.Fatalf("want DEVICE/PROJECT/SESSION: %+v", session)
	}

	useHome(userB)
	startServe(t, controller)
	for _, env := range [][]string{envA, envB} {
		waitUntil(t, "TLS relay connection", func() bool {
			r := relayStatus(t, env)
			return len(r) == 1 && r[0].URL == origin && r[0].State == api.RelayConnected
		})
	}
	remote := relaySessions(t, envB, "--device", "sam-desk")
	if len(remote) != 1 || remote[0].ID != session.ID || remote[0].Address != session.Address {
		t.Fatalf("remote list: %+v; want %+v", remote, session)
	}
	if local := relaySessions(t, envB); len(local) != 0 {
		t.Fatalf("controller has local sessions: %+v", local)
	}

	// Looking the address up further doesn't turn a refusal into something else.
	missing := session.Address + "-missing"
	if out, stderr, err := omni(t, envB, "attach", missing); err == nil || !strings.Contains(stderr, "not permitted") {
		t.Fatalf("attach %s: %v: %s%s", missing, err, out, stderr)
	}

	attached := startOmniIn(t, "", true, controller, nil, "attach", session.Address, "--json")
	// Read the initial history before submitting the remote turn.
	var entries []event.Entry
	for {
		line := attached.line()
		var e event.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("attach entry: %v: %s", err, line)
		}
		entries = append(entries, e)
		if strings.Contains(line, "host ready") {
			break
		}
	}
	chat := startOmniIn(t, workDir(t), true, controller, strings.NewReader("please make the relay approval file\n"), "chat", session.Address)
	var pending api.PendingApproval
	waitUntil(t, "remote approval", func() bool {
		out := relayCLI(t, envB, "approve", "--session", session.Address, "--json")
		if strings.TrimSpace(out) == "" {
			return false
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &pending); err != nil {
			t.Fatalf("approval: %v: %s", err, out)
		}
		return true
	})
	if pending.SessionID != session.ID || !strings.Contains(pending.Request.Subject.Command, "printf relay-approved") || pending.Request.ReasonCode != event.ReasonPolicy {
		t.Fatalf("remote approval: %+v", pending)
	}
	if ran(dir) {
		t.Fatal("host command ran before approval")
	}
	relayCLI(t, envB, "approve", string(pending.Request.ApprovalID), "--session", session.Address)
	rows.Reset()
	for line := range chat.lines {
		rows.WriteString(line + "\n")
	}
	if code := chat.wait(); code != exitOK || !strings.Contains(rows.String(), "host command completed") {
		t.Fatalf("remote chat: exit %d: %s\n%s", code, chat.errb, &rows)
	}
	data, err := os.ReadFile(filepath.Join(dir, "ran"))
	if err != nil || string(data) != "relay-approved" {
		t.Fatalf("host command's file: %q: %v", data, err)
	}
	for {
		line := attached.line()
		var e event.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("attach entry: %v: %s", err, line)
		}
		entries = append(entries, e)
		if strings.Contains(line, "host command completed") {
			break
		}
	}
	var sawPrompt, sawDecision, sawResult bool
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			for _, part := range b.Content {
				sawPrompt = sawPrompt || strings.Contains(part.Text, "please make the relay approval file")
			}
		case event.ApprovalDecision:
			sawDecision = b.Decision == event.AllowOnce && strings.Contains(b.By, "peer:sam-phone/omni-cli")
		case event.ToolCall:
			sawResult = sawResult || b.Tool == "bash" && b.Status == event.ToolCompleted
		}
	}
	if !sawPrompt || !sawDecision || !sawResult {
		t.Fatalf("remote entries: prompt=%v decision=%v result=%v", sawPrompt, sawDecision, sawResult)
	}
	if err := attached.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if code := attached.wait(); code != exitOK {
		t.Fatalf("attach exit %d: %s", code, attached.errb)
	}
	requests := hostModel.Requests()
	if len(requests) != 3 || !strings.Contains(string(requests[1]), "please make the relay approval file") || !strings.Contains(string(requests[2]), "tool_result") {
		t.Fatalf("host model requests: %s", requests)
	}
	if requests := controllerModel.Requests(); len(requests) != 0 {
		t.Fatalf("controller called a model: %s", requests)
	}
}
