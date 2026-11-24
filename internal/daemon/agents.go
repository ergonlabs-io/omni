package daemon

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/profile"
	"github.com/ergonlabs-io/omni/internal/project"
)

const (
	// agentProbeTimeout bounds one agent's commands. A connection answers one request
	// at a time, so an agent that hangs mustn't hold a client's up for long.
	agentProbeTimeout = 4 * time.Second
	// agentFreshFor is how long one answer stands. A client asks on every window
	// focus, and each ask starts two programs per agent.
	agentFreshFor = 2 * time.Second
	// agentFreshEnv names the test hook that overrides agentFreshFor in a serve child.
	agentFreshEnv = "OMNI_TEST_AGENT_FRESH_FOR"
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

	now func() time.Time // the clock; tests move it instead of waiting out Fresh

	mu    sync.Mutex
	asked time.Time
	last  []api.AgentStatus
}

func (a *AgentProbe) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// Read answers from the last run if that's fresh. Callers that overlap wait for one
// run rather than start their own.
func (a *AgentProbe) Read() []api.AgentStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.asked.IsZero() && a.clock().Sub(a.asked) < a.Fresh {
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
	a.last, a.asked = got, a.clock()
	return got
}

func (a *AgentProbe) one(p *profile.Profile) api.AgentStatus {
	status := api.AgentStatus{Name: p.Name, Label: p.Desc, Login: p.Login, State: api.AgentNotInstalled}
	configured := ""
	if eff, err := config.LoadFrom(a.Home, p.Name, config.AgentDefaults{APIStyle: string(p.APIStyle), Upstream: p.Upstream}); err == nil {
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

// AgentCommand says what a person runs in their own terminal to use a linked agent
// in a folder. It only writes the line: nothing here starts an agent, and it makes no
// project, because the session does that when it starts.
func (s *Settings) AgentCommand(p api.AgentCommandParams) (api.AgentCommandResult, error) {
	agent := profile.Lookup(p.Agent)
	if agent == nil || agent.Status == nil {
		return api.AgentCommandResult{}, fmt.Errorf("%w: no agent %q", api.ErrBadSetting, p.Agent)
	}
	now := s.find(agent.Name)
	if !now.Linked {
		return api.AgentCommandResult{}, fmt.Errorf("%w: %s isn't linked to omni", api.ErrAgentNotReady, now.Label)
	}
	if err := signedIn(now); err != nil {
		return api.AgentCommandResult{}, err
	}
	folder, projectID, err := s.agentFolder(p)
	if err != nil {
		return api.AgentCommandResult{}, err
	}
	return api.AgentCommandResult{
		Command:   "cd " + shellWord(folder) + " && " + s.omniWords() + " " + agent.Name,
		Path:      folder,
		Kind:      event.SessionKind("wrapped:" + agent.Name),
		ProjectID: projectID,
		AtMs:      time.Now().UnixMilli(),
	}, nil
}

// agentFolder returns where the command runs and the project a session there lands
// in. A session in a folder too broad to be a project has no project and no folders,
// so nothing could ever find it, and that's refused here as it is for a native one.
func (s *Settings) agentFolder(p api.AgentCommandParams) (string, event.ProjectID, error) {
	store := project.NewStore(s.Home)
	path := p.Path
	if p.ProjectID != "" {
		found, err := store.Get(p.ProjectID)
		if err != nil {
			return "", "", err
		}
		if path = writableFolder(found); path == "" {
			return "", "", fmt.Errorf("%w: project %s has no folders", api.ErrBadSetting, found.Name)
		}
	}
	path, err := project.Canonical(path)
	if err != nil {
		return "", "", err
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("%w: %s isn't a folder on this machine", api.ErrBadSetting, path)
	}
	found, ok, err := store.Resolve(path)
	if err != nil {
		return "", "", err
	}
	if ok {
		return path, found.ID, nil
	}
	return path, "", store.CheckNew(path)
}

// writableFolder returns the folder of a project to work in: the first that can be
// written, or else the first.
func writableFolder(p project.Project) string {
	for _, f := range p.Folders {
		if f.Access == event.AccessRW {
			return f.Path
		}
	}
	if len(p.Folders) > 0 {
		return p.Folders[0].Path
	}
	return ""
}

// omniWords is how a terminal reaches this daemon: by this binary, and with this
// daemon's home if that isn't the one a terminal finds by itself. A client can bundle
// a daemon that isn't on anyone's PATH, or that an older omni on it would miss.
func (s *Settings) omniWords() string {
	omni := "omni"
	if found, err := exec.LookPath(omni); err != nil || !sameFile(found, s.Self) {
		omni = shellWord(s.Self)
	}
	if home, err := config.DefaultHome(); err != nil || home != s.Home {
		return config.HomeEnvVar + "=" + shellWord(s.Home) + " " + omni
	}
	return omni
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// shellWord writes s as one word for a POSIX shell. A folder's name is anyone's to
// choose, and the line it goes in is one a person pastes and runs.
func shellWord(s string) string {
	plain := s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+,:@%", r))
	}) < 0
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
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
