//go:build unix

package testenv

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// fakeAgent stands in for Claude Code. It says where it is, makes one model call
// each time a file appears in its mailbox, so a test can have it call at a moment
// of its choosing, each a step on from the last as a real agent's are, and leaves
// when told to, or when its lifetime is up.
var fakeAgent = fmt.Sprintf(`#!/bin/sh
case "$1" in
--version) echo "2.1.318 (Claude Code)"; exit ;;
auth) echo '{"loggedIn":true}'; exit ;;
esac
echo $$ > "$AGENT_DIR/pid.tmp" && mv "$AGENT_DIR/pid.tmp" "$AGENT_DIR/pid"
n=0
i=0
while [ ! -e "$AGENT_DIR/stop" ] && [ $i -lt %d ]; do
	if [ -e "$AGENT_DIR/call$n" ]; then
		curl -s -o /dev/null -X POST -H 'content-type: application/json' \
			-d "{\"model\":\"fake-model\",\"messages\":[{\"role\":\"user\",\"content\":\"step $n\"}]}" "$ANTHROPIC_BASE_URL/v1/messages"
		touch "$AGENT_DIR/called$n"
		n=$((n + 1))
	fi
	sleep 0.02
	i=$((i + 1))
done
`, agentLifetime*50)

// Agent is one `omni claude`, its fake agent, and the session it writes.
type Agent struct {
	e      *Env
	dir    string // the fake agent's mailbox
	Launch *Proc  // the launch process, which is the session's writer
	ID     event.SessionID
	calls  int // how many it has been told to make
}

// Launch runs `omni --record claude` in a folder of its own and waits for its
// session to exist. The launch process starts a daemon if none is running.
func (e *Env) Launch() *Agent {
	e.t.Helper()
	e.mu.Lock()
	e.agent++
	n := e.agent
	e.mu.Unlock()
	root := filepath.Dir(e.Home)
	a := &Agent{e: e, dir: filepath.Join(root, fmt.Sprintf("agent%d", n))}
	work := filepath.Join(root, fmt.Sprintf("work%d", n))
	for _, d := range []string{a.dir, work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			e.t.Fatal(err)
		}
	}
	a.Launch = e.start(work, e.env("AGENT_DIR="+a.dir), "--record", "claude")
	e.WaitFor("the fake agent to start", func() bool { return a.PID() > 0 })
	e.track(a.PID())
	e.WaitFor("the launch process's session", func() bool {
		a.ID = e.sessionHeldBy(a.Launch.Cmd.Process.Pid)
		return a.ID != ""
	})
	return a
}

// sessionHeldBy finds the session a process holds, from what its meta says. It reads
// and takes no lock, so it can't get in the way of anything taking the lease.
func (e *Env) sessionHeldBy(pid int) event.SessionID {
	store := sessionlog.NewStore(filepath.Join(e.Home, "sessions"))
	ctx := context.Background()
	ids, err := store.IDs(ctx)
	if err != nil {
		return ""
	}
	for _, id := range ids {
		if m, err := store.Get(ctx, id); err == nil && m.Holder != nil && m.Holder.PID == pid {
			return id
		}
	}
	return ""
}

// PID is the fake agent's pid, or 0 before it has started.
func (a *Agent) PID() int {
	b, err := os.ReadFile(filepath.Join(a.dir, "pid"))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

// Running reports whether the fake agent is still going.
func (a *Agent) Running() bool { return Alive(a.PID()) }

func (a *Agent) signal(name string) {
	a.e.t.Helper()
	if err := os.WriteFile(filepath.Join(a.dir, name), nil, 0o600); err != nil {
		a.e.t.Fatal(err)
	}
}

// Call has the agent make its next model call, and waits for that to return.
func (a *Agent) Call() {
	a.e.t.Helper()
	n := a.StartCall()
	a.e.WaitFor(fmt.Sprintf("model call %d to return", n), func() bool {
		_, err := os.Stat(filepath.Join(a.dir, fmt.Sprintf("called%d", n)))
		return err == nil
	})
}

// StartCall has the agent start its next model call and returns its number, without
// waiting for it.
func (a *Agent) StartCall() int {
	a.e.t.Helper()
	n := a.calls
	a.calls++
	a.signal(fmt.Sprintf("call%d", n))
	return n
}

// Stop ends the agent, and with it the launch process, which should exit cleanly.
func (a *Agent) Stop() {
	a.e.t.Helper()
	a.signal("stop")
	if err := a.Launch.Wait(a.e.t); err != nil {
		a.e.t.Fatalf("omni claude: %v; output %q", err, a.Launch.Output())
	}
}

// KillLaunch kills the launch process with SIGKILL. With no terminal the agent is
// its child and not its terminal's, so it stays, and the env ends it later.
func (a *Agent) KillLaunch() {
	a.e.t.Helper()
	a.Launch.Kill(a.e.t)
}
