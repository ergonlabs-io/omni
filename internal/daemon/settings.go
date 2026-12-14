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
	"github.com/ergonlabs-io/omni/internal/project"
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
	// Projects names the projects a provider key covers. May be nil.
	Projects *project.Store

	// mu makes reading the app layer, changing it and writing it back one step.
	mu sync.Mutex

	dataMu    sync.Mutex
	dataAsked time.Time
	data      api.DataSettings
	budget    time.Duration

	catalog catalog
}

var _ api.Settings = (*Settings)(nil)

// NewSettings returns the settings of an omni home.
func NewSettings(home string, r *Readiness) *Settings {
	self, _ := os.Executable()
	fresh := agentFreshFor
	// Test hook: a test that drives a serve child can't move its clock, so it sets
	// this to make every ask run the status commands afresh (it can only shorten the cache, never lengthen it). Unset in real use.
	if v, err := time.ParseDuration(os.Getenv(agentFreshEnv)); err == nil && v >= 0 && v < fresh { // it can only shorten the cache
		fresh = v
	}
	return &Settings{
		Home: home, Readiness: r, budget: dataCountBudget, Self: self,
		Probe: &AgentProbe{Home: home, Timeout: agentProbeTimeout, Fresh: fresh},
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

// Models lists what new sessions can be given: for each provider, what it listed at
// its last refresh and what config names, and the agents a person linked. It reads
// config and what refreshes kept, and never reaches a provider, so opening a picker
// costs nothing and sends no key. A provider's state is daemon.status's.
func (s *Settings) Models() api.ModelListResult { return s.ModelsIn("") }

// ModelsIn implements api.ProjectModels: Models as a session in project sees them,
// with its own settings' backend and default.
func (s *Settings) ModelsIn(id event.ProjectID) api.ModelListResult {
	got := api.ModelListResult{Models: []api.ModelInfo{}, Providers: []api.ModelProvider{}, Agents: s.modelAgents()}
	eff, err := s.Readiness.Models.loadIn(id)
	if err != nil {
		return got
	}
	got.Default, _ = s.Readiness.Models.DefaultIn(id)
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
	for _, p := range providers(eff, got.Default, s.Readiness.Models) {
		states[p.Name] = p
	}
	stateOf := func(name string) api.ProviderStatus {
		if state := states[name]; state.State != "" {
			return state
		}
		return api.ProviderStatus{State: api.ProviderUnusable}
	}
	type key struct{ model, backend string }
	have := map[key]bool{}
	add := func(model, backend, name string, listed bool) {
		if model == "" || have[key{model, backend}] {
			return
		}
		have[key{model, backend}] = true
		state := stateOf(name)
		m := api.ModelInfo{
			Model: model, Backend: backend, Provider: name, Listed: listed,
			Default: model == got.Default && backend == got.Backend,
			State:   state.State, Detail: state.Detail,
			Images: takesImages(eff, backend, model),
		}
		if b, ok := eff.Backends.V[backend]; ok {
			m.Destination = backendDestination(b)
		}
		got.Models = append(got.Models, m)
	}
	group := func(p api.ModelProvider) {
		state := stateOf(p.Name)
		p.State, p.Detail = state.State, state.Detail
		got.Providers = append(got.Providers, p)
	}

	for _, family := range []string{provider.FamilyAnthropic, provider.FamilyOpenAI} {
		p, listed := s.shown(family, familyOrigin(family, s.catalog.baseOf(family)), nil)
		p.Kind, p.Label = "family", familyLabel(family)
		for _, model := range listed {
			add(model, "", family, true)
		}
		group(p)
	}
	saved, _ := config.LoadGateways(s.Home)
	for _, name := range slices.Sorted(maps.Keys(eff.Backends.V)) {
		b := eff.Backends.V[name]
		var file *config.Gateway
		if g, ok := saved[name]; ok && b.Gateway {
			file = &g
		}
		p, listed := s.shown(name, backendOrigin(b), file)
		p.Kind, p.Label = "backend", name
		typed := []string{b.Model}
		if file != nil {
			p.Kind = "gateway"
			typed = append(typed, file.Models...)
		}
		for _, model := range typed {
			add(model, name, name, slices.Contains(listed, model))
		}
		for _, model := range listed {
			add(model, name, name, true)
		}
		group(p)
	}
	if got.Default != "" && !slices.ContainsFunc(got.Models, func(m api.ModelInfo) bool { return m.Default }) {
		add(got.Default, got.Backend, activeProvider(eff, got.Default), false)
	}
	return got
}

// modelAgents are the agents a person linked, as agent.status has them. With none
// linked, nothing runs.
func (s *Settings) modelAgents() []api.ModelAgent {
	got := []api.ModelAgent{}
	app, _ := config.LoadApp(s.Home)
	if len(app.Linked) == 0 || s.Probe == nil {
		return got
	}
	for _, a := range s.Probe.Read() {
		if slices.Contains(app.Linked, a.Name) {
			got = append(got, api.ModelAgent{
				Agent: a.Name, Label: a.Label, State: a.State, Ready: a.State == api.AgentSignedIn, Login: a.Login,
			})
		}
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
	if a := profile.Lookup(p.Model); a != nil && a.Status != nil {
		return api.StatusResult{}, fmt.Errorf("%w: %s is an agent, not a model: start a session with it (session.create with agent %q) instead",
			api.ErrBadSetting, a.Desc, a.Name)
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
		got.Sandbox.Rules = append(got.Sandbox.Rules, "Native sessions use a real provider key only if you added it to omni or saved it for a gateway. Keys from your environment or omni.conf wait for an independent review of their sandbox.")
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

// EffortFor implements api.ModelEffort: the reasoning effort [models] in config asks
// of model in project, or "" for the API's own default.
func (s *Settings) EffortFor(id event.ProjectID, model string) string {
	return s.Readiness.Models.SettingsIn(id, model).ReasoningEffort
}

var (
	_ api.ModelEffort   = (*Settings)(nil)
	_ api.ProjectModels = (*Settings)(nil)
)
