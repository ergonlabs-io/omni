//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/profile"
)

func profileNamed(t *testing.T, name string) *profile.Profile {
	t.Helper()
	p := profile.Lookup(name)
	if p == nil {
		t.Fatalf("no profile %s", name)
	}
	return p
}

// taintedAndWaiting is waitingOn for a session a person attached a file to, which
// taints it before the model hears anything.
func taintedAndWaiting(t *testing.T) (home, dir string, pending api.PendingApproval) {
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
	attached := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(attached, []byte("from somewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startOmniIn(t, dir, true, home, strings.NewReader("go\n"), "chat", "--new", "--attach", attached)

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
			t.Fatal("nothing came to be waited for")
		}
		// sleep: poll interval of a deadline-bounded poll; nothing signals a new approval
		time.Sleep(50 * time.Millisecond)
	}
}

// onTerminal runs omni on a new terminal, as a person's shell would: it's that
// terminal's session, and what the terminal is running.
func onTerminal(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(append(os.Environ(), leashEnv(t)), env...)
	ptmx, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer ptmx.Close()
	var out bytes.Buffer
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		io.Copy(&out, ptmx)
	}()
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case err = <-waited:
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("omni didn't finish on the terminal")
	}
	ptmx.Close()
	<-copied
	return out.String(), err
}

// sayYesFromATerminal answers what a home's sessions ask until it's stopped, as a
// person with a terminal open would.
func sayYesFromATerminal(t *testing.T, home string) (stop func()) {
	t.Helper()
	env := []string{config.HomeEnvVar + "=" + home}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
			stdout, _, err := omni(t, env, "approve", "--json")
			if err != nil {
				continue
			}
			for line := range strings.Lines(stdout) {
				var p api.PendingApproval
				if json.Unmarshal([]byte(line), &p) == nil && p.Request.ApprovalID != "" {
					onTerminal(t, env, "approve", string(p.Request.ApprovalID))
				}
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func TestATaintedSessionIsAnsweredFromATerminal(t *testing.T) {
	home, dir, pending := taintedAndWaiting(t)
	env := []string{config.HomeEnvVar + "=" + home}
	id := string(pending.Request.ApprovalID)

	// Everything but the terminal is right: the home, the ID, the socket.
	_, stderr, err := omni(t, env, "approve", id)
	if err == nil {
		t.Fatalf("it was answered from a pipe: %s", stderr)
	}
	for _, want := range []string{"can say yes", "no terminal"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("no %q in: %s", want, stderr)
		}
	}
	stillWaiting(t, env, pending)
	if ran(dir) {
		t.Fatal("it ran")
	}

	if out, err := onTerminal(t, env, "approve", id); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	waitToRun(t, dir)
}

// A no is the one answer a tainted session takes from anywhere.
func TestATaintedSessionTakesANoFromAPipe(t *testing.T) {
	home, dir, pending := taintedAndWaiting(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if _, stderr, err := omni(t, env, "approve", string(pending.Request.ApprovalID), "--reject"); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	turnEnded(t, home, pending)
	if ran(dir) {
		t.Fatal("it ran")
	}
}

// The reason isatty wouldn't do. A launch gives its agent a terminal, and everything
// the agent runs has it, so this is the process the token exists to stop: it has a
// terminal, in the foreground, and it found the approval by itself.
func TestAnAgentsOwnProcessCantAnswerATaintedSession(t *testing.T) {
	home, dir, pending := taintedAndWaiting(t)
	id := string(pending.Request.ApprovalID)
	mail := t.TempDir()
	agent := filepath.Join(mail, "agent.sh")
	script := fmt.Sprintf(`#!/bin/sh
%[4]s
[ -t 0 ] && touch %[1]q/had-a-terminal
%[2]q approve %[3]s >%[1]q/out 2>&1
echo $? >%[1]q/code.tmp
mv %[1]q/code.tmp %[1]q/code
`, mail, os.Args[0], id, fakeClaudeVersion)
	if err := os.WriteFile(agent, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(home, "omni.conf"))
	if err != nil {
		t.Fatal(err)
	}
	conf = fmt.Appendf(conf, "\n[agents.claude]\nbinary = %q\nupstream = \"http://127.0.0.1:9\"\n", agent)
	if err := os.WriteFile(filepath.Join(home, "omni.conf"), conf, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "claude")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), leashEnv(t), config.HomeEnvVar+"="+home)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	waitUntil(t, "the agent's try", func() bool {
		_, err := os.Stat(filepath.Join(mail, "code"))
		return err == nil
	})
	said, _ := os.ReadFile(filepath.Join(mail, "out"))
	code, _ := os.ReadFile(filepath.Join(mail, "code"))
	if strings.TrimSpace(string(code)) == "0" {
		t.Fatalf("an agent's process answered: %s", said)
	}
	if !strings.Contains(string(said), "started by a session") {
		t.Errorf("refused for another reason: %s", said)
	}
	if _, err := os.Stat(filepath.Join(mail, "had-a-terminal")); err != nil {
		t.Error("the agent had no terminal, so this proved less than it says")
	}
	stillWaiting(t, []string{config.HomeEnvVar + "=" + home}, pending)
	if ran(dir) {
		t.Fatal("it ran")
	}
}

func TestLimitRunKeepsTheRunDirectory(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	var plan daemon.WrappedPlan
	got := limitRun(profileNamed(t, "claude"), home, &plan, nil, []string{"--model", "x"})
	if len(got) != 1 || !strings.HasPrefix(got[0], "--settings=") || !strings.Contains(got[0], filepath.Join(home, "run")) {
		t.Fatalf("%q", got)
	}
	if profile, rest := codexProfile(t, limitRun(profileNamed(t, "codex"), home, &plan, map[string]string{"CODEX_HOME": t.TempDir()}, nil)); len(rest) != 0 || !strings.Contains(profile, filepath.Join(home, "run")) {
		t.Fatalf("codex got %q, then %q", profile, rest)
	}
	// omni turned Claude's sandbox on, and the session's log says what switching it
	// off in the session would cost, and what it can't keep (a skill deeper in the
	// folders). Codex's config said no mode, so omni chose one, and the log says that
	// too.
	if len(plan.Notices) != 3 {
		t.Fatalf("notices %+v", plan.Notices)
	}
	if !strings.Contains(got[0], `"enabled":true`) || !strings.Contains(got[0], filepath.Join(home, "identity")) {
		t.Errorf("claude's settings %q", got[0])
	}
	claude := fmt.Sprint(plan.Notices[0].Body)
	for _, want := range []string{"Claude Code's sandbox", "/sandbox", "only a person"} {
		if !strings.Contains(claude, want) {
			t.Errorf("no %q in %s", want, claude)
		}
	}
	if !strings.Contains(fmt.Sprint(plan.Notices[1].Body), "disableAllHooks") {
		t.Errorf("notices %+v", plan.Notices)
	}
	if !strings.Contains(fmt.Sprint(plan.Notices[2].Body), "workspace-write") {
		t.Fatalf("notices %+v", plan.Notices)
	}
	if got := limitRun(profileNamed(t, "claude"), "", &plan, nil, nil); len(got) != 0 {
		t.Fatalf("with no home: %q", got)
	}
}

// The plan holds a folder too broad to write to read, and the launch does again,
// just before the agent is given it: here the home changed between the two.
func TestLimitRunHoldsTheSettingsToRead(t *testing.T) {
	user, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(user, ".config")
	if err := os.Mkdir(config, 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if _, err := daemon.NewProjects(home, nil).CreateProject("c/1", "settings", []event.Folder{{Path: config, Access: event.AccessRW}}); err != nil {
		t.Fatal(err)
	}
	plan := daemon.PlanWrapped(home, config)
	if f := plan.Folders(); len(f) != 1 || f[0].Access != event.AccessRW {
		t.Fatalf("planned %+v", f)
	}
	t.Setenv("HOME", user)
	got := limitRun(profileNamed(t, "claude"), home, &plan, nil, nil)
	// A read-only folder is one Claude Code's file tools may not edit.
	if len(got) == 0 || !strings.Contains(got[0], "Edit(/"+config+"/**)") || strings.Contains(got[0], "allowWrite") {
		t.Errorf("claude's settings %q", got)
	}
	if !slices.ContainsFunc(plan.Notices, func(i event.Item) bool { return strings.Contains(fmt.Sprint(i.Body), "can only be read") }) {
		t.Errorf("notices %+v", plan.Notices)
	}
}

// A link in the home's path: the agent resolves what it opens, and a rule on the
// spelling alone wouldn't match.
func TestLimitRunNamesBothSpellings(t *testing.T) {
	t.Parallel()
	real := t.TempDir()
	if err := os.Mkdir(filepath.Join(real, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	got := limitRun(profileNamed(t, "claude"), link, &daemon.WrappedPlan{}, nil, nil)
	if len(got) != 1 || !strings.Contains(got[0], filepath.Join(link, "run")) || !strings.Contains(got[0], filepath.Join(resolved, "run")) {
		t.Fatalf("%q", got)
	}
}
