package daemon

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/profile"
)

// HeadlessArg is the first argument of the launch process the daemon starts for a
// session a client asked for: `omni <HeadlessArg> --agent claude --session ID
// --request HASH`. Nobody types it, so it's no word a person would.
const HeadlessArg = "__omni-headless"

// HeadlessReady is the line a launch process prints when its session is there. Before
// it, what the process prints is why it didn't start; after it, it prints nothing.
const HeadlessReady = "omni-headless: ready"

// headlessWait is how long a launch process has to say its session is ready. It
// starts the agent and, for Codex, a thread on it, and nothing in that makes a model
// call or waits on a person.
const headlessWait = 30 * time.Second

// Headless starts Claude Code and Codex sessions for clients (D67). The daemon starts
// a launch process for each, the same `omni` a terminal runs, and that process is
// the session's single writer, as D30 has it: it runs the proxy, records, serves the
// writer socket, and runs the agent in its own headless mode, taking what a client
// sends from the log. The daemon only starts it and waits for it to be ready. It
// never runs a login: an agent that isn't linked and signed in isn't started, and the
// error gives the command a person runs in their own terminal.
//
// A launch process isn't the daemon's child for long: it's in a session of its own,
// so it goes on when the daemon stops or restarts, as a terminal one does. A daemon
// starting starts none, so a restart spends nothing.
type Headless struct {
	Settings *Settings
	// Self is the omni binary to run. Empty means Settings.Self.
	Self string
	// Wait is how long a start may take. Zero means headlessWait.
	Wait time.Duration
	Logf func(format string, args ...any)

	wg sync.WaitGroup
}

var _ api.Wrapped = (*Headless)(nil)

// Start starts a session and returns once it is reachable.
func (h *Headless) Start(ctx context.Context, s api.WrappedStart) error {
	agent := profile.Lookup(s.Agent)
	if agent == nil || agent.Status == nil {
		return fmt.Errorf("%w: no agent %q: it's claude or codex", api.ErrBadSetting, s.Agent)
	}
	now := h.Settings.find(agent.Name)
	if err := launchable(now); err != nil {
		return err
	}
	folder, _, err := h.Settings.agentFolder(api.AgentCommandParams{Agent: agent.Name, Path: s.Path, ProjectID: s.ProjectID})
	if err != nil {
		return err
	}
	self := h.Self
	if self == "" {
		self = h.Settings.Self
	}
	cmd := exec.Command(self, HeadlessArg, "--agent", agent.Name, "--session", string(s.Session), "--request", s.Request)
	cmd.Dir = folder
	cmd.Env = append(os.Environ(), config.HomeEnvVar+"="+h.Settings.Home)
	detach(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting %s: %w", agent.Desc, err)
	}
	said, err := h.waitReady(ctx, out)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("%s didn't start: %w", agent.Desc, err)
	}
	if said != nil {
		// It exited without saying it was ready, and what it said is why.
		werr := cmd.Wait()
		why := strings.TrimSpace(strings.Join(said, "\n"))
		if why == "" && werr != nil {
			why = werr.Error()
		}
		return fmt.Errorf("%w: %s didn't start: %s", api.ErrAgentNotReady, agent.Desc, why)
	}
	// It never writes again, and this reads to the end so it never has to wait.
	h.wg.Go(func() {
		_, _ = io.Copy(io.Discard, out)
		if err := cmd.Wait(); err != nil && h.Logf != nil {
			h.Logf("session %s: launch process: %v", s.Session, err)
		}
	})
	return nil
}

// waitReady reads the launch process's output until it says it's ready, which
// returns nil, or ends, which returns what it said.
func (h *Headless) waitReady(ctx context.Context, out io.Reader) ([]string, error) {
	wait := h.Wait
	if wait == 0 {
		wait = headlessWait
	}
	type answer struct {
		said  []string
		ready bool
	}
	got := make(chan answer, 1)
	go func() {
		var said []string
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			line := sc.Text()
			if line == HeadlessReady {
				got <- answer{ready: true}
				return
			}
			if len(said) < 20 {
				said = append(said, strings.TrimPrefix(line, "omni: "))
			}
		}
		got <- answer{said: said}
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case a := <-got:
		if a.ready {
			return nil, nil
		}
		if a.said == nil {
			a.said = []string{}
		}
		return a.said, nil
	case <-timer.C:
		return nil, fmt.Errorf("it wasn't ready within %s", wait)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close waits for what it is watching. The sessions themselves go on.
func (h *Headless) Close() { h.wg.Wait() }

// launchable says why an agent can't be started for a client, if it can't. Each
// reason says what a person does about it, in their own terminal, because omni runs
// no logins (C0-34).
func launchable(a api.AgentStatus) error {
	label := a.Label
	if label == "" {
		label = a.Name
	}
	switch {
	case a.State == api.AgentNotInstalled:
		return fmt.Errorf("%w: %s isn't installed: install it, then run %s in a terminal", api.ErrAgentNotReady, label, a.Login)
	case !a.Linked:
		return fmt.Errorf("%w: %s isn't linked to omni: link it in settings, or run omni agents link %s", api.ErrAgentNotReady, label, a.Name)
	}
	if err := signedIn(a); err != nil {
		return err
	}
	return nil
}
