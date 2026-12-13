//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/convo"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/headless/fakeagent"
)

// callIn runs the hooks for one call from conversation conv.
func (h *claudeHooks) callIn(conv, tool, input string) fakeagent.ClaudeDecision {
	h.t.Helper()
	body := `{"session_id":"` + conv + `","hook_event_name":"PreToolUse","tool_name":"` + tool + `","tool_input":` + input + `}`
	d, err := fakeagent.ClaudePreToolUse(h.settings, []byte(body), h.proxy.URL, h.env)
	if err != nil {
		h.t.Fatal(err)
	}
	return d
}

// codexHook runs a Codex launch's hook command for one call from conversation conv,
// as Codex would, and returns what it printed: nothing for an allow.
func codexHook(t *testing.T, home string, args []string, conv, tool string) string {
	t.Helper()
	return codexSend(t, home, args, `{"session_id":"`+conv+`","hook_event_name":"PreToolUse","tool_name":"`+tool+`","tool_input":{"command":"ls"}}`)
}

// codexStart runs the hook command for a start: a SessionStart from source, or with
// source "subagent" a SubagentStart.
func codexStart(t *testing.T, home string, args []string, conv, source string) {
	t.Helper()
	body := `{"session_id":"` + conv + `","hook_event_name":"SessionStart","source":"` + source + `"}`
	if source == "subagent" {
		body = `{"session_id":"` + conv + `","hook_event_name":"SubagentStart","agent_id":"a","agent_type":"default","turn_id":"t"}`
	}
	if out := codexSend(t, home, args, body); out != "" {
		t.Fatalf("a start prints nothing: %q", out)
	}
}

func codexSend(t *testing.T, home string, args []string, body string) string {
	t.Helper()
	_, rest := codexProfile(t, args)
	var command string
	for _, a := range rest {
		if strings.HasPrefix(a, "hooks={PreToolUse=") {
			_, after, _ := strings.Cut(a, `command="`)
			command, _, _ = strings.Cut(after, `",timeout=`)
		}
	}
	if command == "" {
		t.Fatalf("no hook in %q", args)
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = append(os.Environ(), config.HomeEnvVar+"="+home, leashEnv(t))
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the hook command always exits 0: %v", err)
	}
	return string(out)
}

// launchedSession waits for the session a launch started, the one that isn't in before.
func launchedSession(t *testing.T, home string, before []string) api.Session {
	t.Helper()
	var s api.Session
	waitUntil(t, "the new session", func() bool {
		for _, got := range sessionsOn(t, home) {
			if !slices.Contains(before, string(got.ID)) {
				s = got
				return true
			}
		}
		return false
	})
	return s
}

func sessionIDs(t *testing.T, home string) []string {
	t.Helper()
	var ids []string
	for _, s := range sessionsOn(t, home) {
		ids = append(ids, string(s.ID))
	}
	return ids
}

// resumeCase is one launch that resumes a conversation, and whether its session
// starts tainted.
type resumeCase struct {
	what    string
	args    []string
	tainted bool
}

// checkResumes launches each case and looks at its session before the agent has
// made a call. A tainted one shows so on the daemon's list; a clean one lets a
// command run that a tainted one would put to a person.
func checkResumes(t *testing.T, home, cwd, userHome string, cases []resumeCase, clean func(r *fakeAgentRun) bool) {
	t.Helper()
	for _, c := range cases {
		before := sessionIDs(t, home)
		r := launchFake(t, os.Args[0], home, cwd, t.TempDir(), userHome, []string{leashEnv(t), openGateEnv + "=1"}, c.args...)
		r.args()
		s := launchedSession(t, home, before)
		if c.tainted {
			waitUntil(t, c.what+" to be tainted", func() bool { return sessionByID(t, home, s.ID).Tainted })
		} else if !answersSoon(func() bool { return clean(r) }) {
			t.Errorf("%s: a command didn't run, so the session isn't clean", c.what)
		} else if sessionByID(t, home, s.ID).Tainted {
			t.Errorf("%s: tainted", c.what)
		}
		r.stop()
	}
}

// answersSoon says f returned true within a few seconds. A command in a tainted
// session waits for a person, which no test gives: stopping the launch ends the wait.
func answersSoon(f func() bool) bool {
	got := make(chan bool, 1)
	go func() { got <- f() }()
	select {
	case ok := <-got:
		return ok
	case <-time.After(5 * time.Second):
		return false
	}
}

func sessionByID(t *testing.T, home string, id event.SessionID) api.Session {
	t.Helper()
	for _, s := range sessionsOn(t, home) {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no session %s", id)
	return api.Session{}
}

// Claude Code from end to end: a run that takes untrusted content into a
// conversation, and one that doesn't, then resumes of each and of one omni can't tell.
func TestAClaudeResumeKeepsTheConversationsTaint(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	hookEnv := append(os.Environ(), config.HomeEnvVar+"="+home, leashEnv(t))

	first := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude")
	hooks := newClaudeHooks(t, gateSettings(t, first.args()), hookEnv)
	waitUntil(t, "the daemon", func() bool { return daemon.Ready(home) })
	s := onlySession(t, home)
	hooks.start("startup", "clean-conv")
	if d := hooks.callIn("clean-conv", "Bash", `{"command":"ls"}`); d.Deny {
		t.Fatal(d.Reason)
	}
	first.stop()

	before := sessionIDs(t, home)
	second := launchFake(t, os.Args[0], home, cwd, t.TempDir(), userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude")
	hooks = newClaudeHooks(t, gateSettings(t, second.args()), hookEnv)
	s = launchedSession(t, home, before)
	hooks.start("startup", "dirty-conv")
	if d := hooks.callIn("dirty-conv", "WebFetch", `{"url":"https://example.com"}`); d.Deny {
		t.Fatal(d.Reason)
	}
	waitUntil(t, "a fetch to taint the session", func() bool { return sessionByID(t, home, s.ID).Tainted })
	second.stop()

	checkResumes(t, home, cwd, userHome, []resumeCase{
		{"a tainted conversation", []string{"claude", "--resume", "dirty-conv"}, true},
		{"a clean conversation", []string{"claude", "--resume", "clean-conv"}, false},
		{"the last conversation", []string{"claude", "--continue"}, true},
		{"a conversation omni hasn't seen", []string{"claude", "--resume", "never-seen"}, true},
	}, func(r *fakeAgentRun) bool {
		h := newClaudeHooks(t, gateSettings(t, r.args()), hookEnv)
		return !h.callIn("clean-conv", "Bash", `{"command":"ls"}`).Deny
	})

	// In a plain launch, /clear starts a new conversation and asks nothing, and
	// /resume of a tainted one taints the session.
	before = sessionIDs(t, home)
	plain := launchFake(t, os.Args[0], home, cwd, t.TempDir(), userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude")
	hooks = newClaudeHooks(t, gateSettings(t, plain.args()), hookEnv)
	s = launchedSession(t, home, before)
	for _, st := range [][2]string{{"startup", "plain-1"}, {"clear", "plain-2"}, {"compact", "plain-2"}} {
		hooks.start(st[0], st[1])
		if !answersSoon(func() bool { return !hooks.callIn(st[1], "Bash", `{"command":"ls"}`).Deny }) {
			t.Fatalf("%s of %s: a command didn't run", st[0], st[1])
		}
	}
	hooks.start("resume", "dirty-conv")
	waitUntil(t, "/resume of a tainted conversation to taint the session", func() bool { return sessionByID(t, home, s.ID).Tainted })
	plain.stop()
}

// Codex from end to end, as for Claude Code: `codex resume` with an ID or --last.
func TestACodexResumeKeepsTheConversationsTaint(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)

	first := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "codex")
	args := first.args()
	waitUntil(t, "the daemon", func() bool { return daemon.Ready(home) })
	onlySession(t, home)
	codexStart(t, home, args, "clean-thread", "startup")
	if got := codexHook(t, home, args, "clean-thread", "Bash"); got != "" {
		t.Fatal(got)
	}
	first.stop()

	before := sessionIDs(t, home)
	second := launchFake(t, os.Args[0], home, cwd, t.TempDir(), userHome, []string{leashEnv(t), openGateEnv + "=1"}, "codex")
	args = second.args()
	s := launchedSession(t, home, before)
	codexStart(t, home, args, "dirty-thread", "startup")
	if got := codexHook(t, home, args, "dirty-thread", "mcp__demo__echo"); got != "" {
		t.Fatal(got)
	}
	waitUntil(t, "an MCP answer to taint the session", func() bool { return sessionByID(t, home, s.ID).Tainted })
	second.stop()

	checkResumes(t, home, cwd, userHome, []resumeCase{
		{"a tainted conversation", []string{"codex", "resume", "dirty-thread"}, true},
		{"a clean conversation", []string{"codex", "resume", "clean-thread"}, false},
		{"the last conversation", []string{"codex", "resume", "--last"}, true},
		{"a conversation omni hasn't seen", []string{"codex", "exec", "resume", "never-seen", "go on"}, true},
	}, func(r *fakeAgentRun) bool {
		return codexHook(t, home, r.args(), "clean-thread", "Bash") == ""
	})

	// In a plain launch, a child's own thread asks nothing, and a resume of a tainted
	// thread, as app-server's thread/resume reports it too, taints the session.
	before = sessionIDs(t, home)
	plain := launchFake(t, os.Args[0], home, cwd, t.TempDir(), userHome, []string{leashEnv(t), openGateEnv + "=1"}, "codex")
	args = plain.args()
	s = launchedSession(t, home, before)
	for _, st := range [][2]string{{"startup", "plain-1"}, {"subagent", "child-1"}, {"clear", "plain-2"}} {
		codexStart(t, home, args, st[1], st[0])
		if !answersSoon(func() bool { return codexHook(t, home, args, st[1], "Bash") == "" }) {
			t.Fatalf("%s of %s: a command didn't run", st[0], st[1])
		}
	}
	codexStart(t, home, args, "dirty-thread", "resume")
	waitUntil(t, "a resume of a tainted thread to taint the session", func() bool { return sessionByID(t, home, s.ID).Tainted })
	plain.stop()
}

// A call that would taint the session is refused while omni can't note the taint
// against the conversation, and the launch notes it as it ends once it can.
func TestATaintTheStoreCantTakeIsRefusedThenNotedAtExit(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	cwd := t.TempDir()
	turnOnForProject(t, home, cwd)
	hookEnv := append(os.Environ(), config.HomeEnvVar+"="+home, leashEnv(t))

	run := launchFake(t, os.Args[0], home, cwd, dir, userHome, []string{leashEnv(t), openGateEnv + "=1"}, "claude")
	hooks := newClaudeHooks(t, gateSettings(t, run.args()), hookEnv)
	waitUntil(t, "the daemon", func() bool { return daemon.Ready(home) })
	hooks.start("startup", "held-conv")
	if d := hooks.callIn("held-conv", "Bash", `{"command":"ls"}`); d.Deny {
		t.Fatal(d.Reason)
	}

	store := filepath.Join(daemon.PathsFor(home).Dir, "conversations", "claude")
	entries, err := os.ReadDir(store)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the conversation wasn't tied: %v %v", entries, err)
	}
	shut := func(dirMode, fileMode os.FileMode) {
		os.Chmod(store, dirMode)
		for _, e := range entries {
			os.Chmod(filepath.Join(store, e.Name()), fileMode)
		}
	}
	shut(0o500, 0o400)
	t.Cleanup(func() { shut(0o700, 0o600) })
	if d := hooks.callIn("held-conv", "WebFetch", `{"url":"https://example.com"}`); !d.Deny {
		t.Fatal("a fetch went on with its taint not noted against the conversation")
	}

	shut(0o700, 0o600)
	run.stop()
	past, err := convo.Open(filepath.Join(daemon.PathsFor(home).Dir, "conversations")).Look("claude", "held-conv", "someone else")
	if err != nil || !past.Tainted {
		t.Fatalf("the taint wasn't noted as the launch ended: %+v %v", past, err)
	}
}
