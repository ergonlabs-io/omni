//go:build unix

package main

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// A model starts a command in the background. omni tasks lists it, and omni attach
// shows its output and gives it a line, which the command reads.
func TestTasksListsABackgroundCommandAndAttachTalksToIt(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	input := `{"command":"echo hello-bg; read line; echo got:$line; sleep 60","background":true}`
	_, conf := fakeModel(t, modelCalls("bash", "call_bg1", input), modelSays("started"))
	writeConf(t, home, conf)
	startServe(t, home)

	rows, stderr, code := chatThrough(t, workDir(t), home, "go\n", "--new")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if !strings.Contains(rows, "call_bg1") {
		t.Skipf("the command didn't start here, probably no sandbox:\n%s", rows)
	}

	// chat showed the task starting, among everything else it printed.
	if !strings.Contains(rows, "task bash-call_bg1 (bash): running") {
		t.Errorf("chat didn't show the task:\n%s", rows)
	}

	out, stderr, err := omni(t, env, "tasks", "--json")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	var line struct {
		event.Task
		Calls int `json:"calls"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &line); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	if line.TaskID != "bash-call_bg1" || line.TaskKind != "bash" || line.State != event.TaskRunning || line.SessionID == "" {
		t.Fatalf("%+v", line)
	}
	table, _, err := omni(t, env, "tasks", "--session", string(line.SessionID))
	if err != nil || !strings.HasPrefix(table, "TASK") || !strings.Contains(table, "bash-call_bg1") {
		t.Fatalf("%v: %q", err, table)
	}
	if out, stderr, err := omni(t, env, "tasks", "--state", "completed"); err != nil || out != "" || !strings.Contains(stderr, "no tasks") {
		t.Fatalf("%v: %q %q", err, out, stderr)
	}

	r := startOmniIn(t, "", true, home, strings.NewReader("typed\n"), "attach", "bash-call_bg1")
	for _, want := range []string{"hello-bg", "got:typed"} {
		if got := r.line(); got != want {
			t.Fatalf("wanted %q, got %q", want, got)
		}
	}
	r.cmd.Process.Kill()
	r.wait()

	// Read-only sends nothing, so the command is still waiting for its line.
	ro := startOmniIn(t, "", true, home, strings.NewReader("ignored\n"), "attach", "bash-call_bg1", "--read-only", "--json")
	var first struct {
		Offset int64  `json:"offset"`
		Data   string `json:"data"`
	}
	if err := json.Unmarshal([]byte(ro.line()), &first); err != nil || !strings.HasPrefix(first.Data, "hello-bg") {
		t.Fatalf("%v: %+v", err, first)
	}
	ro.cmd.Process.Kill()
	ro.wait()

	_, stderr, err = omni(t, env, "attach", "no_such_thing")
	if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, "no session") || !strings.Contains(stderr, "omni tasks") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestTasksUsage(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	for args, want := range map[string]string{
		"tasks --bogus":   "unknown tasks argument",
		"tasks --state":   "--state needs a value",
		"tasks --session": "--session needs a value",
	} {
		_, stderr, err := omni(t, env, strings.Fields(args)...)
		if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, want) {
			t.Errorf("%s: exit %d, stderr %q", args, code, stderr)
		}
	}
	out, _, err := omni(t, env, "tasks", "--help")
	if err != nil || !strings.Contains(out, "omni tasks") {
		t.Fatalf("%v: %q", err, out)
	}
}

// A background child is a task too, though no item on its parent's log says so. It
// is listed with what it has cost, and attach joins its conversation.
func TestTasksListsABackgroundChild(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	// Parent and child draw on the same script, so whichever asks first gets each.
	_, conf := fakeModel(t, modelCalls("spawn", "call_kid", `{"task":"say hi","background":true,"wake":"on_event"}`),
		modelSays("one"), modelSays("two"), modelSays("three"), modelSays("four"))
	writeConf(t, home, conf)
	startServe(t, home)

	rows, stderr, code := chatThrough(t, workDir(t), home, "go\n", "--new")
	if code != exitOK {
		t.Fatalf("exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	var child taskLine
	waitUntil(t, "the child to be listed", func() bool {
		out, _, err := omni(t, env, "tasks", "--json")
		if err != nil || out == "" {
			return false
		}
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			var got taskLine
			if json.Unmarshal([]byte(l), &got) == nil && got.TaskKind == "session" && got.Calls > 0 {
				child = got
				return true
			}
		}
		return false
	})
	if child.Wake != event.WakeOnEvent || child.SessionID == "" || child.Calls == 0 {
		t.Fatalf("%+v", child)
	}
	table, _, err := omni(t, env, "tasks")
	if err != nil || !strings.Contains(table, string(child.TaskID)) || !strings.Contains(table, "wakes its parent on on_event") {
		t.Fatalf("%v: %q", err, table)
	}
	// It is idle, not over: a person can talk to it, and attach is where they do.
	r := startOmniIn(t, "", true, home, strings.NewReader("and you?\n"), "attach", string(child.TaskID))
	var rowsOut []string
	for line := range r.lines {
		rowsOut = append(rowsOut, line)
	}
	if code := r.wait(); code != exitOK || !strings.Contains(strings.Join(rowsOut, "\n"), "you: and you?") {
		t.Fatalf("exit %d: %q, %s", code, rowsOut, r.errb)
	}
}

// A background child waits on a rule's question while its parent's chat is open.
// The chat says so, by the child's task, and omni approve is the way to answer.
func TestChatShowsATaskApprovalWhileOpen(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	// Parent and child draw on one script, so each may be held up by the rule on its
	// own command: the one that matters is the child's, which names its task.
	_, conf := fakeModel(t, modelCalls("spawn", "call_kid", `{"task":"touch a file","background":true,"wake":"silent"}`),
		modelRuns("touch ran"), modelRuns("touch ran"), modelSays("done"), modelSays("done"))
	writeConf(t, home, conf)
	if err := os.WriteFile(config.UserPolicyPath(home), []byte("tool bash * ask\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	startServe(t, home)

	in, out := io.Pipe()
	defer out.Close()
	r := startOmniIn(t, workDir(t), true, home, in, "chat", "--new")
	go io.WriteString(out, "go\n")
	var told string
	for told == "" {
		line := r.line()
		if strings.HasPrefix(line, "task ses_") && strings.Contains(line, "approval needed") {
			told = line
		}
	}
	if next := r.line(); !strings.HasPrefix(next, "to answer: omni approve apr-") {
		t.Fatalf("%q after %q", next, told)
	}
}
