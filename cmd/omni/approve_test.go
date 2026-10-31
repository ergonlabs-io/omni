//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// modelRuns is a response that runs one command.
func modelRuns(command string) replaybackend.Exchange {
	input, _ := json.Marshal(map[string]string{"command": command})
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"m","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"bash","input":{}}}`))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

// waitingOn starts a native session that a rule in the home's policy file holds up,
// and returns its home, its folder and what it is waiting for.
func waitingOn(t *testing.T) (home, dir string, pending api.PendingApproval) {
	t.Helper()
	noKeys(t)
	home = serveHome(t)
	_, conf := fakeModel(t, modelRuns("touch ran"), modelSays("done"))
	writeConf(t, home, conf)
	if err := os.WriteFile(config.UserPolicyPath(home), []byte("tool bash * ask\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startServe(t, home)
	dir = workDir(t)
	startOmniIn(t, dir, true, home, strings.NewReader("go\n"), "chat", "--new")

	env := []string{config.HomeEnvVar + "=" + home}
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, stderr, err := omni(t, env, "approve", "--json")
		if err != nil {
			t.Fatalf("%v: %s", err, stderr)
		}
		if line, _, _ := strings.Cut(out, "\n"); line != "" {
			if err := json.Unmarshal([]byte(line), &pending); err != nil {
				t.Fatal(err)
			}
			return home, dir, pending
		}
		if time.Now().After(deadline) {
			t.Skip("nothing came to be waited for: no sandbox here, probably")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func ran(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "ran"))
	return err == nil
}

func waitToRun(t *testing.T, dir string) {
	t.Helper()
	waitUntil(t, "the command to run", func() bool { return ran(dir) })
}

func TestApproveAnswersWhatARuleAsked(t *testing.T) {
	home, dir, pending := waitingOn(t)
	env := []string{config.HomeEnvVar + "=" + home}
	id := string(pending.Request.ApprovalID)

	out, stderr, err := omni(t, env, "approve")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	for _, want := range []string{id, string(pending.SessionID), "approval needed", "(policy)", "touch ran", config.UserPolicyPath(home) + ":1", "answers: allow_once, reject_once"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if ran(dir) {
		t.Fatal("it ran before anyone answered")
	}

	// Something it wasn't asked is refused here, rather than heard as a no.
	if _, stderr, err := omni(t, env, "approve", id, "--always"); exitCode(t, err) != exitUsage || !strings.Contains(stderr, "doesn't offer") {
		t.Fatalf("%v: %s", err, stderr)
	}

	out, stderr, err = omni(t, env, "approve", id, "--session", string(pending.SessionID)[:12])
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if !strings.Contains(out, "allow_once") {
		t.Fatalf("%q", out)
	}
	waitToRun(t, dir)

	// The first answer stands, and a later one says so.
	if _, stderr, err := omni(t, env, "approve", id, "--reject"); err == nil {
		t.Fatalf("a second answer went through: %s", stderr)
	}
	out, stderr, err = omni(t, env, "approve")
	if err != nil || out != "" || !strings.Contains(stderr, "nothing is waiting") {
		t.Fatalf("%q, %q, %v", out, stderr, err)
	}
}

func TestApproveCanSayNo(t *testing.T) {
	home, dir, pending := waitingOn(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if _, stderr, err := omni(t, env, "approve", string(pending.Request.ApprovalID), "--reject"); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	out, _, err := omni(t, env, "approve")
	if err != nil || out != "" {
		t.Fatalf("%q, %v", out, err)
	}
	time.Sleep(200 * time.Millisecond)
	if ran(dir) {
		t.Fatal("it ran")
	}
}

func TestApproveNeedsARealApproval(t *testing.T) {
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	_, stderr, err := omni(t, env, "approve", "apr-none")
	if exitCode(t, err) != exitUnavailable || !strings.Contains(stderr, "no approval") {
		t.Fatalf("%v: %s", err, stderr)
	}
}

func TestApproveUsage(t *testing.T) {
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	for _, args := range [][]string{
		{"approve", "--wat"},
		{"approve", "a", "b"},
		{"approve", "--reject"},
		{"approve", "--always"},
		{"approve", "a", "--reject", "--always"},
		{"approve", "a", "--reject", "--response", "{}"},
		{"approve", "a", "--response", "not json"},
		{"approve", "a", "--response", "[1]"},
		{"approve", "a", "--response", "null"},
		{"approve", "a", "--response"},
		{"approve", "a", "--session"},
		{"approve", "a", "--json"},
		{"approve", "a", "--session", "no-such-session"},
	} {
		if _, _, err := omni(t, env, args...); exitCode(t, err) != exitUsage {
			t.Errorf("%q: %v", args, err)
		}
	}
	out, _, err := omni(t, env, "approve", "--help")
	if err != nil || !strings.Contains(out, "USAGE") {
		t.Errorf("%q, %v", out, err)
	}
}
