package daemon

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/profile"
)

const (
	// agentProbeTimeout bounds one agent's commands. A connection answers one request
	// at a time, so an agent that hangs mustn't hold a client's up for long.
	agentProbeTimeout = 4 * time.Second
	// agentFreshFor is how long one answer stands. A client asks on every window
	// focus, and each ask starts two programs per agent.
	agentFreshFor = 2 * time.Second
	// agentOutputLimit is more than a status command prints.
	agentOutputLimit = 64 << 10
)

var versionRe = regexp.MustCompile(`\d+\.\d+[0-9A-Za-z.+-]*`)

// AgentProbe asks the coding agents on this machine what they know about themselves.
// It runs their own status commands, with fixed arguments, and those read a login
// without changing it or calling a model. omni never sees a credential: it's the
// agent that looks.
type AgentProbe struct {
	Home    string
	Timeout time.Duration
	Fresh   time.Duration

	mu    sync.Mutex
	asked time.Time
	last  []api.AgentStatus
}

// Read answers from the last run if that's fresh. Callers that overlap wait for one
// run rather than start their own.
func (a *AgentProbe) Read() []api.AgentStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.asked.IsZero() && time.Since(a.asked) < a.Fresh {
		return a.last
	}
	agents := profile.All()
	got := []api.AgentStatus{}
	found := make([]api.AgentStatus, len(agents))
	var wg sync.WaitGroup
	for i, p := range agents {
		if p.Status != nil {
			wg.Go(func() { found[i] = a.one(p) })
		}
	}
	wg.Wait()
	for _, s := range found {
		if s.Name != "" {
			got = append(got, s)
		}
	}
	a.last, a.asked = got, time.Now()
	return got
}

func (a *AgentProbe) one(p *profile.Profile) api.AgentStatus {
	status := api.AgentStatus{Name: p.Name, Label: p.Desc, Login: p.Login, State: api.AgentNotInstalled}
	configured := ""
	if eff, err := config.LoadFrom(a.Home, p.Name); err == nil {
		configured = eff.Binary.V
	}
	path, err := p.Locate(configured)
	if err != nil {
		return status
	}
	status.Path = path
	ctx, cancel := context.WithTimeout(context.Background(), a.Timeout)
	defer cancel()

	var wg sync.WaitGroup
	wg.Go(func() {
		out, _ := a.run(ctx, path, "--version")
		status.Version = versionRe.FindString(out)
	})
	out, errOut := a.run(ctx, path, p.StatusArgs...)
	wg.Wait()

	// A vendor is free to print this on either stream, and to warn on the other.
	signIn := p.Status(out)
	if !signIn.Known {
		signIn = p.Status(errOut)
	}
	switch {
	case !signIn.Known:
		status.State = api.AgentUnknown
	case signIn.SignedIn:
		status.State, status.Method, status.Plan = api.AgentSignedIn, signIn.Method, signIn.Plan
	default:
		status.State = api.AgentSignedOut
	}
	return status
}

// run returns what a command printed. Its exit code says nothing here: signed out is
// a failure to these commands, and an answer to omni.
func (a *AgentProbe) run(ctx context.Context, path string, args ...string) (string, string) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = a.Home
	cmd.WaitDelay = time.Second // for something it left holding the pipes
	var out, errOut capped
	cmd.Stdout, cmd.Stderr = &out, &errOut
	_ = cmd.Run()
	return out.b.String(), errOut.b.String()
}

// capped keeps the start of what's written, and takes the rest without complaint.
type capped struct {
	b bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	if room := agentOutputLimit - c.b.Len(); room > 0 {
		c.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
