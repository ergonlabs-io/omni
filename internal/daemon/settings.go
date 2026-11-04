package daemon

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/profile"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// dataFreshFor is how long one count of what's on disk stands.
	dataFreshFor = time.Minute
	// dataCountBudget bounds a count, which holds up the connection asking. A home
	// too big to walk in this long reads as at least what was counted.
	dataCountBudget = time.Second
)

// sandboxRules are what a person can rely on. Each is enforced in
// internal/tools/sandbox, and its package comment has the limits.
var sandboxRules = []string{
	"Commands can read the session's folders and the system, and write only the folders it was given.",
	"Commands have no network unless you grant it.",
	"Keys, SSH and cloud credentials, and omni's own files stay hidden, whatever a session is granted.",
	"Claude Code and Codex run under their own permission rules, not this sandbox.",
}

// externalRules are sandboxRules under sandbox.external, which leaves out what only
// the sandbox does.
var externalRules = []string{
	"omni doesn't sandbox new native sessions' commands: sandbox.external in omni.conf says this machine is already isolated, and only that holds them.",
	"Reading and editing files through omni keep to the session's folders, and keys, SSH and cloud credentials, and omni's own files stay out of their reach.",
	"Commands get a short list of environment variables, so keys in omni's own environment don't reach them.",
	"Claude Code and Codex run under their own permission rules.",
}

// Settings is what a client can see and change about this machine's setup. Choices
// go in config's app layer, under omni.conf, so a person's own file always wins.
type Settings struct {
	Home      string
	Readiness *Readiness
	Probe     *AgentProbe
	// Self is this binary, which is what a person's terminal has to run for a session
	// to land on this daemon.
	Self string
	// Logf, if set, is the daemon's log. No key reaches it.
	Logf func(format string, args ...any)

	// mu makes reading the app layer, changing it and writing it back one step.
	mu sync.Mutex

	dataMu    sync.Mutex
	dataAsked time.Time
	data      api.DataSettings
	budget    time.Duration
}

var _ api.Settings = (*Settings)(nil)

// NewSettings returns the settings of an omni home.
func NewSettings(home string, r *Readiness) *Settings {
	self, _ := os.Executable()
	return &Settings{
		Home: home, Readiness: r, budget: dataCountBudget, Self: self,
		Probe: &AgentProbe{Home: home, Timeout: agentProbeTimeout, Fresh: agentFreshFor},
	}
}

// Agents reports each agent. Links are read every time, so a link shows at once.
func (s *Settings) Agents() api.AgentStatusResult {
	agents := slices.Clone(s.Probe.Read())
	app, _ := config.LoadApp(s.Home)
	for i := range agents {
		agents[i].Linked = slices.Contains(app.Linked, agents[i].Name)
	}
	return api.AgentStatusResult{Agents: agents}
}

// LinkAgent records that a person wants an agent used in omni, or no longer does.
// It starts nothing. Linking takes an agent that's signed in, because the person is
// agreeing to use that account. Taking a link away always works.
func (s *Settings) LinkAgent(p api.AgentLinkParams) (api.AgentStatus, error) {
	agent := profile.Lookup(p.Agent)
	if agent == nil || agent.Status == nil {
		return api.AgentStatus{}, fmt.Errorf("%w: no agent %q", api.ErrBadSetting, p.Agent)
	}
	now := s.find(agent.Name)
	if p.Linked {
		if err := signedIn(now); err != nil {
			return now, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	app, _ := config.LoadApp(s.Home)
	app.Linked = slices.DeleteFunc(app.Linked, func(name string) bool { return name == agent.Name })
	if p.Linked {
		app.Linked = append(app.Linked, agent.Name)
		slices.Sort(app.Linked)
	}
	if err := config.SaveApp(s.Home, app); err != nil {
		return now, err
	}
	now.Linked = p.Linked
	return now, nil
}

// signedIn says why an agent can't be used on a person's account yet, if it can't.
func signedIn(a api.AgentStatus) error {
	switch a.State {
	case api.AgentSignedIn:
		return nil
	case api.AgentNotInstalled:
		return fmt.Errorf("%w: %s isn't installed", api.ErrAgentNotReady, a.Label)
	}
	return fmt.Errorf("%w: %s isn't signed in: run %s in a terminal", api.ErrAgentNotReady, a.Label, a.Login)
}

func (s *Settings) find(name string) api.AgentStatus {
	for _, a := range s.Agents().Agents {
		if a.Name == name {
			return a
		}
	}
	return api.AgentStatus{Name: name}
}

// Models lists what config offers: each backend's model, and the default if that's
// something else. A provider's own API has no list of models in config, and with
// real credentials held it has nothing to offer anyway.
func (s *Settings) Models() api.ModelListResult {
	got := api.ModelListResult{Models: []api.ModelInfo{}}
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return got
	}
	got.Default = s.Readiness.Models.Default()
	got.Backend = eff.NativeBackend.V
	got.Destination = destination(eff, got.Default)
	set := eff.NativeModel
	if set.V == "" {
		set = eff.NativeBackend
	}
	if set.V != "" {
		got.Source = "app"
		if config.SetByPerson(s.Home, set) {
			got.Source = "config"
		}
	}
	got.Locked = eff.NativeModel.V != "" && config.SetByPerson(s.Home, eff.NativeModel)

	states := map[string]api.ProviderStatus{}
	for _, p := range providers(eff, got.Default, s.Readiness.Models.Helpers) {
		states[p.Name] = p
	}
	add := func(model, backend, name string) {
		state := states[name]
		if state.State == "" {
			state = api.ProviderStatus{State: api.ProviderUnusable}
		}
		got.Models = append(got.Models, api.ModelInfo{
			Model: model, Backend: backend, Provider: name,
			Default: model == got.Default && backend == got.Backend,
			State:   state.State, Detail: state.Detail,
		})
		if b, ok := eff.Backends.V[backend]; ok {
			got.Models[len(got.Models)-1].Destination = backendDestination(b)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(eff.Backends.V)) {
		b := eff.Backends.V[name]
		for _, model := range slices.Compact(append([]string{b.Model}, b.Offered...)) {
			if model != "" && !slices.ContainsFunc(got.Models, func(m api.ModelInfo) bool {
				return m.Model == model && m.Backend == name
			}) {
				add(model, name, name)
			}
		}
	}
	if got.Default != "" && !slices.ContainsFunc(got.Models, func(m api.ModelInfo) bool { return m.Default }) {
		add(got.Default, got.Backend, activeProvider(eff, got.Default))
	}
	return got
}

// SetModel sets the model of sessions that name none, and what they run on. A running
// session keeps its model. Only a backend omni.conf declares or a saved gateway can be
// named, and neither can be made by this call. The result is the new daemon.status,
// so a client sees straight away if the choice can run.
func (s *Settings) SetModel(p api.SetModelParams) (api.StatusResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return api.StatusResult{}, err
	}
	if !config.ValidModelName(p.Model) {
		return api.StatusResult{}, fmt.Errorf("%w: %q can't be a model's name", api.ErrBadSetting, p.Model)
	}
	if config.SetByPerson(s.Home, eff.NativeModel) {
		return api.StatusResult{}, fmt.Errorf("%w: native.model is set at %s, which wins: change it there",
			api.ErrSettingLocked, eff.NativeModel.Source)
	}
	backendSet := config.SetByPerson(s.Home, eff.NativeBackend)
	switch {
	case p.Backend != "":
		if _, ok := eff.Backends.V[p.Backend]; !ok {
			return api.StatusResult{}, fmt.Errorf("%w: omni.conf declares no backend %q, and no gateway has that name", api.ErrBadSetting, p.Backend)
		}
		if backendSet && p.Backend != eff.NativeBackend.V {
			return api.StatusResult{}, fmt.Errorf("%w: native.backend is set at %s, which wins: change it there",
				api.ErrSettingLocked, eff.NativeBackend.Source)
		}
	case !backendSet:
		if _, ok := provider.FamilyOf(p.Model); !ok {
			return api.StatusResult{}, fmt.Errorf("%w: nothing can run %q without a backend", api.ErrBadSetting, p.Model)
		}
	}
	app, _ := config.LoadApp(s.Home)
	app.Model, app.Backend = p.Model, p.Backend
	if err := config.SaveApp(s.Home, app); err != nil {
		return api.StatusResult{}, err
	}
	return s.Readiness.Status(), nil
}

// Settings reports what the daemon does with a session's work. Nothing here can be
// changed by a client.
func (s *Settings) Settings() api.SettingsResult {
	sandbox := s.Readiness.sandbox()
	rules := sandboxRules
	if sandbox.State == api.SandboxExternal {
		rules = externalRules
	}
	got := api.SettingsResult{
		Sandbox: api.SandboxSettings{
			State: sandbox.State, Detail: sandbox.Detail, Kind: sandboxKind(sandbox.State), Rules: slices.Clone(rules),
		},
		Data: s.dataUse(),
	}
	eff, err := s.Readiness.Models.load()
	if err != nil {
		return got
	}
	got.Sandbox.RealCredentials = eff.NativeRealCredentials.V
	if !eff.NativeRealCredentials.V {
		got.Sandbox.Rules = append(got.Sandbox.Rules, "Native sessions can't use real provider keys until their sandbox has had an independent review.")
	}
	got.Data.Recording = eff.RecordEnabled.V && eff.Mode.V != config.ModeOff
	got.Data.Redact = eff.Redact.V
	return got
}

func sandboxKind(state string) string {
	if state == api.SandboxExternal {
		return ""
	}
	switch runtime.GOOS {
	case "darwin":
		return "seatbelt"
	case "linux":
		return "bubblewrap"
	}
	return ""
}

// dataUse says what's under the omni home, from the last count if that's recent.
func (s *Settings) dataUse() api.DataSettings {
	s.dataMu.Lock()
	defer s.dataMu.Unlock()
	if !s.dataAsked.IsZero() && time.Since(s.dataAsked) < dataFreshFor {
		return s.data
	}
	got := api.DataSettings{Home: s.Home}
	root := filepath.Join(s.Home, "sessions")
	ctx, cancel := context.WithTimeout(context.Background(), s.budget)
	defer cancel()
	if list, err := sessionlog.NewStore(root).List(ctx, event.SessionFilter{}); err == nil {
		got.Sessions = len(list)
	}
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			got.Partial = true
			return fs.SkipAll
		}
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			got.Bytes += info.Size()
		}
		return nil
	})
	s.data, s.dataAsked = got, time.Now()
	return got
}
