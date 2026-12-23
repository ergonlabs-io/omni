package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keyhelper"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// NativeAgent is what config is loaded for: no agent, so nothing per-agent applies.
const NativeAgent = "native"

// Models picks native sessions' models and APIs from config. It reads config every
// time, because the daemon outlives a change to it, and a person who has just added
// a key expects that to be the end of the problem. A request that asks it several
// things asks a Snapshot, which reads once.
type Models struct {
	Home string
	// Overrides are `omni -c` keys, which last as long as this daemon does.
	Overrides map[string]string
	// Helpers runs backends' api_key_helper, and holds what they print. Only a daemon
	// has one, and a key it holds goes to a model API and nowhere else.
	Helpers *keyhelper.Set
	// Secrets is what redactors look for. The helpers add to it as they get keys.
	Secrets *tools.Secrets
	// Keys are the provider keys a person added to omni, in the OS keychain. A key
	// goes to its provider's API for a session in a project it covers, and nowhere
	// else. Nil is none.
	Keys *apikeys.Store

	// bases moves a family's own API, for a test. Config has no way to.
	bases map[string]string
	// org is where the organization's policy is, for a test. Nil is this device's.
	org *org.Source
	// snap, if set, is config as this Models first read it: see Snapshot.
	snap *configSnapshot
}

// configSnapshot is config as one request read it: each project's once, the first
// time something asked, so every accessor answers from that read.
type configSnapshot struct {
	mu    sync.Mutex
	reads map[event.ProjectID]*configRead
}

type configRead struct {
	once sync.Once
	eff  *config.Effective
	err  error
}

// Snapshot is a Models for one request, which reads config once and answers every
// accessor from that, so a request that asks several can't see a change land between
// two. Each call is a read of its own; the Models it came from goes on reading every
// time. A read that fails stays failed for the request, which would otherwise go by
// two configs; the next request reads again. What has to be asked as config is at
// the moment, such as Gone, reads live.
func (m Models) Snapshot() Models {
	m.snap = &configSnapshot{reads: map[event.ProjectID]*configRead{}}
	return m
}

// live is m reading config every time, whatever snapshot it is.
func (m Models) live() Models {
	m.snap = nil
	return m
}

// runConfig is what a run starts from, bound to m.
func (m Models) runConfig() runConfig {
	return runConfig{
		DefaultModel: m.Default, ProjectModel: m.DefaultIn, Provider: m.Provider, Account: m.Account,
		Settings: m.SettingsIn, Secrets: m.Known, SandboxEnv: m.SandboxEnvIn, External: m.SandboxExternal, Budget: m.BudgetIn,
	}
}

func (c *configSnapshot) read(id event.ProjectID) *configRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.reads[id]
	if r == nil {
		r = &configRead{}
		c.reads[id] = r
	}
	return r
}

func (m Models) orgSource() org.Source {
	if m.org != nil {
		return *m.org
	}
	return org.System(m.Home)
}

// gatewayMoving keeps a gateway's address and its key together. A move drops the key and
// then writes the address, in two files, and config reads one and then the other, so
// anything about to send holds this for reading while it reads and builds. Without it
// one load could pair the new address with the old key. A daemon has one home, so one
// lock is enough, and a Models needs no setting up to be safe.
var gatewayMoving sync.RWMutex

// load reads config as it is now.
func (m Models) load() (*config.Effective, error) { return m.loadIn("") }

// loadIn reads config as it is now for a session in project, whose settings go in
// between ./.omni.conf and the daemon's -c, or as a snapshot first read it. A
// project that is gone has no settings, and the empty one is none. A record that
// can't be read is an error: going on without its settings could be running with
// less care than they ask for.
func (m Models) loadIn(id event.ProjectID) (*config.Effective, error) {
	return m.loadPinned(id, false)
}

// loadInHeld is loadIn for a caller that holds gatewayMoving for reading, which a
// snapshot's read can't take again.
func (m Models) loadInHeld(id event.ProjectID) (*config.Effective, error) {
	return m.loadPinned(id, true)
}

func (m Models) loadPinned(id event.ProjectID, held bool) (*config.Effective, error) {
	if m.snap == nil {
		return m.read(id)
	}
	r := m.snap.read(id)
	r.once.Do(func() {
		// The read a whole request goes by reads a gateway's key and address
		// together, whatever asked first.
		if !held {
			gatewayMoving.RLock()
			defer gatewayMoving.RUnlock()
		}
		r.eff, r.err = m.read(id)
	})
	return r.eff, r.err
}

// read reads config from its files.
func (m Models) read(id event.ProjectID) (*config.Effective, error) {
	src := m.orgSource()
	opts := config.LoadOptions{Org: &src}
	if id != "" {
		p, err := project.NewStore(m.Home).Get(id)
		switch {
		case err == nil:
			opts.Project = p.Layer()
		case !errors.Is(err, project.ErrNotFound):
			return nil, err
		}
	}
	eff, err := config.LoadFromWith(m.Home, NativeAgent, config.AgentDefaults{}, opts)
	if err != nil {
		return nil, err
	}
	if err := eff.Override(m.Overrides, config.OverrideSource); err != nil {
		return eff, err
	}
	// What the organization's policy refuses is an error here, not a line in config
	// show: an enrolled device with no policy it can trust, or a model or upstream the
	// policy doesn't allow, runs nothing.
	if err := eff.OrgError(); err != nil {
		return nil, err
	}
	// What a model costs is omni.conf's to say, the same for every project: a
	// project's settings can't set a price.
	ledger.UseListedPrices(eff.ListedPrices)
	ledger.UseConfigPrices(eff.ModelPrices())
	return eff, nil
}

// ModelAllowed says why a session in project can't run on model under the
// organization's policy, or nil if it can: the model has to be on its allow-list, and
// the API it would be sent to on a host the policy allows.
func (m Models) ModelAllowed(id event.ProjectID, model string) error {
	eff, err := m.loadIn(id)
	if err != nil {
		return err
	}
	return m.orgAllows(eff, model)
}

// OrgStatus is the organization's policy as it is now.
func (m Models) OrgStatus() org.Status { return org.Load(m.orgSource()) }

// NetworkAllowed says why the organization's policy keeps every session's commands
// off the network, or nil if it doesn't.
func (m Models) NetworkAllowed() error {
	st := org.Load(m.orgSource())
	if st.Err != nil {
		return st.Err
	}
	if on, set := st.Policy.SetValue("sandbox.network"); set && !on {
		return errors.New("the organization's policy keeps sessions' commands off the network")
	}
	return nil
}

// orgAllows checks a model, and where its requests would go, against the
// organization's allow-lists: the model, the host, and the provider.
func (m Models) orgAllows(eff *config.Effective, model string) error {
	p := eff.OrgPolicy().Policy
	if p == nil {
		return nil
	}
	if !p.Allowed("models", model) {
		return fmt.Errorf("the organization's policy doesn't allow the model %s, so nothing was sent", model)
	}
	if !p.Restricts("hosts") && !p.Restricts("providers") {
		return nil
	}
	base, err := m.destFor(eff, model)
	if err != nil {
		return err
	}
	if host := config.HostOf(base); !p.Allowed("hosts", host) {
		return fmt.Errorf("the organization's policy doesn't allow %s, where %s would be sent, so nothing was", host, model)
	}
	if why := p.ProviderRefusal(base); why != "" {
		return fmt.Errorf("%s, so nothing was sent for %s", why, model)
	}
	return nil
}

// destFor is where a session on model sends its requests: its backend's base URL,
// which a Vertex backend's is too (its location's host unless it set its own), or
// its family's own API's.
func (m Models) destFor(eff *config.Effective, model string) (string, error) {
	if name := eff.NativeBackend.V; name != "" {
		b, ok := eff.Backends.V[name]
		if !ok {
			if why := eff.OrgDropped(name); why != "" {
				return "", fmt.Errorf("native.backend names %q: %s", name, why)
			}
			return "", fmt.Errorf("native.backend names %q, and there is no such backend", name)
		}
		return b.BaseURL, nil
	}
	family, ok := provider.FamilyOf(model)
	if !ok {
		return "", fmt.Errorf("omni can't tell which API serves model %q", model)
	}
	base := m.bases[family]
	if base == "" {
		base = provider.DefaultBase(family)
	}
	if base == "" {
		return "", fmt.Errorf("omni can't tell where the %s API is", family)
	}
	return base, nil
}

// Default is the model of a session that names none, or nothing if config has none.
// A config that can't be read has none: Provider is what reports that.
func (m Models) Default() string {
	model, _ := m.DefaultIn("")
	return model
}

// DefaultIn is Default for a session in project, and says whether the project's
// settings are what chose it, which makes it a model the session follows when they
// change.
func (m Models) DefaultIn(id event.ProjectID) (string, bool) {
	eff, err := m.loadIn(id)
	if err != nil {
		return "", false
	}
	if eff.NativeModel.V != "" {
		return eff.NativeModel.V, config.IsProjectSource(eff.NativeModel.Source)
	}
	return eff.Backends.V[eff.NativeBackend.V].Model, config.IsProjectSource(eff.NativeBackend.Source)
}

// APIStyle says which API style a model speaks in a project, as config has it now: its backend's,
// if native.backend names one, or else its name's. False means it can't be told, and
// is for whoever runs the session to say. It reads config only, so it costs no
// credential.
func (m Models) APIStyle(id event.ProjectID, model string) (string, bool) {
	eff, err := m.loadIn(id)
	if err != nil {
		return "", false
	}
	if name := eff.NativeBackend.V; name != "" {
		b, ok := eff.Backends.V[name]
		if !ok {
			return "", false
		}
		style, _ := b.StyleFor(model)
		return style, style != ""
	}
	return provider.FamilyOf(model)
}

// Reach says where the API Provider built sends a session's turns.
type Reach struct {
	// Hosted is a model a real credential reaches: a provider's own API on a key a
	// person added, a backend native.allow_real_credentials let through, or any other
	// backend credentialHold holds. So is a backend that forwards whatever it holds: a
	// gateway, or one with headers of its own (see forwards). Every such run is on a
	// hosted model, whatever let it start, and enablement.RealModel applies to it. A
	// plain keyless backend on a loopback address isn't, as far as omni can tell: what
	// it forwards to is its own business, which real_model's status says.
	Hosted bool
	// Overridden says native.allow_real_credentials is what let the run start, which
	// the session has to log.
	Overridden bool
}

// Provider builds the API a session calls, and says what it reaches. What it
// returns as an error is what the person sees in the session's log, so it says what
// to do.
func (m Models) Provider(meta event.SessionMeta) (provider.Provider, Reach, error) {
	gatewayMoving.RLock()
	defer gatewayMoving.RUnlock()
	eff, err := m.loadInHeld(meta.ProjectID)
	if err != nil {
		return nil, Reach{}, err
	}
	if meta.Model == "" {
		return nil, Reach{}, errors.New("this session has no model: set native.model in omni.conf, or name one when you create it")
	}
	// Whatever chose the model (a person creating the session, a fork, a change of
	// model, a project's default), it is checked here, as every run gets its API here.
	if err := m.orgAllows(eff, meta.Model); err != nil {
		return nil, Reach{}, err
	}
	hold := credentialHold(eff, meta.Model)
	if hold != nil && orgHoldsCredentials(eff) {
		// Before the added key: the org's no is to every real credential, one a person
		// added to omni included.
		return nil, Reach{}, errors.New("the organization's policy doesn't let native sessions use real provider credentials, so nothing was sent")
	}
	if hold != nil && eff.NativeBackend.V == "" {
		// A provider's own API, on a key a person added to omni. That is the key a
		// session uses, whatever else is about: a variable that happens to be set was
		// never given to omni.
		family, _ := provider.FamilyOf(meta.Model)
		p, err := m.addedKey(family, meta.ProjectID)
		switch {
		case err == nil:
			return p, Reach{Hosted: true}, nil
		case !errors.Is(err, apikeys.ErrNoKey):
			return nil, Reach{}, err
		}
	}
	b, declared := eff.Backends.V[eff.NativeBackend.V]
	declared = declared && eff.NativeBackend.V != ""
	// given says the person's own key for this gateway is what lets it run.
	given := hold != nil && declared && onGivenKey(eff, b)
	if hold != nil && !given && !eff.NativeRealCredentials.V {
		return nil, Reach{}, hold
	}
	p, err := provider.ForModel(eff, meta.Model, m.Helpers)
	if err == nil && declared && b.Gateway {
		// The gateway is asked about at each request, as config is then, not as the
		// run's snapshot read it.
		p = onGateway{Provider: p, models: m.live(), name: b.Name, base: b.BaseURL}
	}
	if err != nil {
		return p, Reach{}, err
	}
	return p, Reach{Hosted: hold != nil || forwards(eff), Overridden: hold != nil && !given}, nil
}

// Sending says where pictures of a document's pages would go from a session on
// meta's model, and whether they may: only a model on a real provider credential
// reads them, as one only a hold lifts. A model that needs none, on a loopback
// backend, is a stand-in, and nothing is sent to it.
func (m Models) Sending(meta event.SessionMeta) docs.Sending {
	if meta.Model == "" {
		return docs.Sending{Hold: "this session has no model"}
	}
	eff, err := m.loadIn(meta.ProjectID)
	if err != nil {
		return docs.Sending{Hold: "omni couldn't read its settings to tell where this session's model is"}
	}
	if credentialHold(eff, meta.Model) == nil {
		return docs.Sending{Model: meta.Model, Hold: "this session's model, " + meta.Model + ", runs without real provider credentials"}
	}
	return docs.Sending{Model: meta.Model}
}

// Gone says why a session on this gateway can't go on with it, or nil if it can. A
// gateway has gone if it was removed, if a person stopped using it, or, when base names
// where the session is sending, if it has moved. Choosing another gateway isn't one of
// these: a session stays where it is until it next starts, as gatewayNotes says.
func (m Models) Gone(name, base string) error {
	const after = "so nothing was sent to it. Try again to carry on with what omni is set to use now."
	if _, err := config.LoadGateways(m.Home); err != nil {
		return fmt.Errorf("omni can't read its list of services, so nothing was sent to %s: %w", name, err)
	}
	// Whether a gateway has gone is about now, so it never answers from a snapshot.
	eff, err := m.live().load()
	if err != nil {
		return err
	}
	b, ok := eff.Backends.V[name]
	switch {
	case !ok || !b.Gateway:
		return fmt.Errorf("The service %s was removed, %s", name, after)
	case eff.NativeBackend.V == "":
		return fmt.Errorf("omni is no longer using %s, %s", name, after)
	case base != "" && b.BaseURL != base:
		// The new address is said, so that carrying on is a person agreeing to it. The
		// key saved for the old one was dropped when it moved.
		return fmt.Errorf("The address of %s was changed to %s, so nothing was sent. If you changed it, try again to use the new one.", name, hostAndPort(b.BaseURL))
	}
	return nil
}

// hostAndPort is where a saved address points, short enough to read in a sentence.
func hostAndPort(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// onGateway is a session's API while it's on a gateway. A run holds its API for as long
// as it lasts, which can be long after a person told omni to stop, so each request asks.
type onGateway struct {
	provider.Provider
	models     Models
	name, base string
}

var _ provider.OnGateway = onGateway{}

func (g onGateway) Gateway() string { return g.name }

func (g onGateway) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if err := g.models.Gone(g.name, g.base); err != nil {
		return nil, &provider.Error{Family: g.Family(), Kind: provider.KindGatewayGone, Message: err.Error(), Err: err}
	}
	return g.Provider.Stream(ctx, req)
}

// Known brings Secrets up to date with the keys this machine holds, which can change
// while the daemon runs, and returns it. Keys that have gone stay, as text can still
// hold them. Nothing about them is logged, and a config that can't be read costs only
// the backends' keys, which no session can be using then either.
func (m Models) Known() *tools.Secrets {
	m.Secrets.Add(heldKeys(m.Home)...)
	if eff, err := m.load(); err == nil {
		for _, b := range eff.Backends.V {
			if key, _, ok := eff.BackendSecret(b); ok {
				m.Secrets.Add(key)
			}
		}
	}
	return m.Secrets
}

// Account names the provider account a family's requests count against, and gives
// its limit. A backend is an account of its own, and otherwise the family is: there is
// one key per family. It reads config every time, so a new limit applies from a
// session's next run. A config that can't be read has no limit to give, and Provider
// is what reports that.
func (m Models) Account(family string) (string, int) {
	eff, err := m.load()
	if err != nil {
		return family, 0
	}
	name := family
	if eff.NativeBackend.V != "" {
		name = eff.NativeBackend.V
	}
	if n, ok := eff.NativeProviderMaxInflight.V[name]; ok {
		return name, n
	}
	return name, eff.NativeMaxInflight.V
}

// FirstParty names the first-party MCP servers a person has turned on. It reads config
// every time, so a change applies from a session's next run. A config that can't be
// read turns on nothing.
func (m Models) FirstParty() []string {
	eff, err := m.load()
	if err != nil {
		return nil
	}
	return eff.NativeFirstParty.V
}

// LocalOCR says whether a person turned on native.local_ocr, letting omni doc look
// use an OCR model installed on this machine. A config that can't be read says no.
func (m Models) LocalOCR() bool {
	eff, err := m.load()
	return err == nil && eff.NativeLocalOCR.V
}

// RecordedSkills says whether a person turned on native.recorded_skills. A
// config that can't be read says no.
func (m Models) RecordedSkills() bool {
	eff, err := m.load()
	return err == nil && eff.NativeRecordedSkills.V
}

// MCPScript says whether a person turned on native.mcp_script. A config that can't be
// read says no.
func (m Models) MCPScript() bool {
	eff, err := m.load()
	return err == nil && eff.NativeMCPScript.V
}

// LocalOCRGPU says whether a person let the local OCR model use the GPU
// (native.local_ocr_gpu). A config that can't be read says no.
func (m Models) LocalOCRGPU() bool {
	eff, err := m.load()
	return err == nil && eff.NativeLocalOCRGPU.V
}

// BrowserHeaded says whether omni's browser has a window. A config that can't be read
// says no.
func (m Models) BrowserHeaded() bool {
	eff, err := m.load()
	if err != nil {
		return false
	}
	return eff.NativeBrowserHeaded.V
}

// ScheduleDefaultsIn is what project's settings give a new schedule. A config that
// can't be read gives nothing.
func (m Models) ScheduleDefaultsIn(id event.ProjectID) schedule.Spec {
	eff, err := m.loadIn(id)
	if err != nil {
		return schedule.Spec{}
	}
	return schedule.Spec{
		TimeZone: eff.ScheduleTimeZone.V, OnMissed: eff.ScheduleOnMissed.V, ExpiresIn: eff.ScheduleExpiresIn.V,
		MaxTokensPerFiring: eff.ScheduleMaxTokensPerFiring.V, MaxTokensTotal: eff.ScheduleMaxTokensTotal.V,
	}
}

// NetworkIn is sandbox.network for a session in project. A config that can't be read
// says off, which is what a session gets without one.
func (m Models) NetworkIn(id event.ProjectID) (bool, error) {
	eff, err := m.loadIn(id)
	if err != nil {
		return false, err
	}
	return eff.SandboxNetwork.V, nil
}

// TreeLimits says how far a tree of nested sessions can go. A config that can't be
// read has nothing to say, and the defaults hold.
func (m Models) TreeLimits() api.TreeLimits { return m.TreeLimitsIn("") }

// TreeLimitsIn is TreeLimits for a tree in project.
func (m Models) TreeLimitsIn(id event.ProjectID) api.TreeLimits {
	eff, err := m.loadIn(id)
	if err != nil {
		return api.DefaultTreeLimits()
	}
	return api.TreeLimits{
		MaxDepth:  eff.NativeMaxDepth.V,
		MaxTokens: eff.NativeTreeMaxTokens.V,
		MaxWall:   time.Duration(eff.NativeTreeMaxMinutes.V) * time.Minute,
		MaxTasks:  eff.NativeTreeMaxTasks.V,
	}
}

// Budget is [budget]. Unlike a tree's limits it has no default to fall back on, so a
// config that can't be read is an error: no budget would be every limit lifted.
func (m Models) Budget() (api.Budget, error) { return m.BudgetIn("") }

// BudgetIn is Budget for a session in project.
func (m Models) BudgetIn(id event.ProjectID) (api.Budget, error) {
	eff, err := m.loadIn(id)
	if err != nil {
		return api.Budget{}, err
	}
	return api.Budget(eff.Budget()), nil
}

// Settings says what a session on a model runs with. A config that can't be read has
// nothing to say, and a session's defaults hold.
func (m Models) Settings(model string) SessionSettings { return m.SettingsIn("", model) }

// SettingsIn is Settings for a session in project.
func (m Models) SettingsIn(id event.ProjectID, model string) SessionSettings {
	eff, err := m.loadIn(id)
	if err != nil {
		return SessionSettings{}
	}
	set := eff.ModelSettings(model)
	// A backend that doesn't set these has zeroes, which are the loop's defaults.
	b := eff.Backends.V[eff.NativeBackend.V]
	return SessionSettings{
		Limits: loop.Limits{
			MaxSteps:         eff.NativeMaxSteps.V,
			MaxTokens:        set.MaxOutputTokens,
			MaxAttempts:      b.MaxAttempts.V,
			RetryBudget:      b.RetryBudget.V,
			ContextWindow:    set.ContextWindow,
			CompactAtPercent: eff.NativeCompactAtPercent.V,
			MaxSkills:        eff.NativeMaxSkills.V,
			MaxSkillBytes:    eff.NativeMaxSkillBytes.V,
		},
		ReasoningEffort: set.ReasoningEffort,
		Thinking:        set.Thinking,
		Images:          eff.TakesImages(eff.NativeBackend.V, model),
		ImageLongEdge:   eff.NativeImageLongEdge.V,
		SubagentModel:   eff.NativeSubagentModel.V,
	}
}

// TakesImages says whether a session in project on model is shown pictures.
func (m Models) TakesImages(id event.ProjectID, model string) bool {
	eff, err := m.loadIn(id)
	if err != nil {
		return provider.TakesImages(model)
	}
	return takesImages(eff, eff.NativeBackend.V, model)
}

// ImageLongEdge is native.image_long_edge for a session in project, and 0, the
// default, if config doesn't say or can't be read.
func (m Models) ImageLongEdge(id event.ProjectID) int {
	eff, err := m.loadIn(id)
	if err != nil {
		return 0
	}
	return eff.NativeImageLongEdge.V
}

// SandboxEnv is [sandbox.env]. A config that can't be read says nothing, which leaves
// a command what the sandbox keeps. Whether the run goes ahead is Provider's to say.
func (m Models) SandboxEnv() config.SandboxEnv { return m.SandboxEnvIn("") }

// SandboxEnvIn is SandboxEnv for a session in project.
func (m Models) SandboxEnvIn(id event.ProjectID) config.SandboxEnv {
	eff, err := m.loadIn(id)
	if err != nil {
		return config.SandboxEnv{}
	}
	return eff.SandboxEnv()
}

// Retention is sessions.retention_days, and 0 when nothing is to be deleted for
// its age on its own. A config that can't be read gives 0 too: deleting can't be
// undone, so it waits for a setting that reads, rather than going by a default
// the person may have changed. The organization's ceiling holds whatever the
// person's config says, or whether it reads: see retentionCeilings.
func (m Models) Retention() time.Duration {
	days, _ := m.retentionDays()
	return time.Duration(days) * 24 * time.Hour
}

// retentionDays is the retention in days, after the org's ceiling, and why the
// person's own setting couldn't be read, if it couldn't.
func (m Models) retentionDays() (int, error) {
	days := 0
	eff, err := m.userConfig()
	if err == nil {
		days = max(eff.SessionsRetentionDays.V, 0)
	}
	if ceil, ok := m.retentionCeilings().days(); ok && (days < 1 || days > ceil) {
		days = ceil
	}
	return days, err
}

// userConfig is config as it is now, with what the org refuses left in: what omni
// keeps and deletes isn't a session, and a person's mistake (a model the org doesn't
// allow, say) mustn't turn the org's retention off. A config that can't be read at
// all is an error.
func (m Models) userConfig() (*config.Effective, error) {
	src := m.orgSource()
	eff, err := config.LoadFromWith(m.Home, NativeAgent, config.AgentDefaults{}, config.LoadOptions{Org: &src})
	if err != nil {
		return nil, err
	}
	if err := eff.Override(m.Overrides, config.OverrideSource); err != nil {
		return nil, err
	}
	return eff, nil
}

// orgRetention is the org's retention ceilings, in days. A field below 0 is none.
type orgRetention struct{ sessions, captures int }

func (r orgRetention) days() (int, bool)    { return r.sessions, r.sessions > 0 }
func (r orgRetention) capture() (int, bool) { return r.captures, r.captures >= 0 }

// lastRetention is the last ceiling each org source was read with, so a policy that
// stops being readable (expired, say) doesn't turn the sweep off or loosen it.
var (
	lastRetentionMu sync.Mutex
	lastRetention   = map[string]orgRetention{}
)

// RetentionFile keeps the last retention ceilings an org's policy was read with, in
// the org cache, so a restart under a policy that can't be read keeps them.
const RetentionFile = "retention"

// strictestRetention is the shortest windows omni allows: a day, and captures gone at
// once. A device that has had a policy and can't say what it allowed keeps to these.
var strictestRetention = orgRetention{1, 0}

// retentionCeilings reads the org's retention caps from its policy alone, apart from
// the person's config, and keeps them, in memory and in the org cache. An enrolled
// device with no policy it can trust goes by the last ceilings kept. One that has had
// a policy (its version mark is there) and kept none it can read goes by the
// strictest windows: a broken or deleted file never makes them longer. Only a device
// that has never had a policy has no ceiling yet, so enrolling doesn't sweep away
// what was there before the first policy came. The daemon's own user can still delete
// both files and restart, as with the version mark: see the org-policy docs.
func (m Models) retentionCeilings() orgRetention {
	src := m.orgSource()
	key := src.Dir + "\x00" + src.Cache
	st := org.Load(src)
	if !st.Enrolled {
		return orgRetention{-1, -1}
	}
	lastRetentionMu.Lock()
	defer lastRetentionMu.Unlock()
	if st.Err != nil {
		if r, ok := lastRetention[key]; ok {
			return r
		}
		if r, ok := readRetention(src.Cache); ok {
			return r
		}
		if hadPolicy(src.Cache) {
			return strictestRetention
		}
		return orgRetention{-1, -1}
	}
	r := orgRetention{-1, -1}
	if c, ok := st.Policy.Caps["sessions.retention_days"]; ok {
		r.sessions = int(c)
	}
	if c, ok := st.Policy.Caps["sessions.capture_retention_days"]; ok {
		r.captures = int(c)
	}
	lastRetention[key] = r
	if src.Cache != "" {
		if old, ok := readRetention(src.Cache); !ok || old != r {
			_ = writeRetention(src.Cache, r)
		}
	}
	return r
}

// hadPolicy says whether this device has had an org policy: the cache holds its
// version mark, or kept ceilings, readable or not.
func hadPolicy(cache string) bool {
	if cache == "" {
		return false
	}
	for _, name := range []string{org.HighestFile, RetentionFile} {
		if _, err := os.Lstat(filepath.Join(cache, name)); err == nil {
			return true
		}
	}
	return false
}

func readRetention(cache string) (orgRetention, bool) {
	if cache == "" {
		return orgRetention{}, false
	}
	data, err := os.ReadFile(filepath.Join(cache, RetentionFile))
	if err != nil {
		return orgRetention{}, false
	}
	var r orgRetention
	if n, err := fmt.Sscanf(string(data), "%d %d\n", &r.sessions, &r.captures); err != nil || n != 2 ||
		r.sessions < -1 || r.sessions == 0 || r.sessions > 36500 || r.captures < -1 || r.captures > 36500 {
		return orgRetention{}, false
	}
	return r, true
}

func writeRetention(cache string, r orgRetention) error {
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cache, ".retention-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := fmt.Fprintf(tmp, "%d %d\n", r.sessions, r.captures); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(cache, RetentionFile))
}

// Audit is the [audit] table of omni.conf: where the audit trail goes, if anywhere.
// A config that can't be read gives the table off, so that a trail never goes
// somewhere a half-read file didn't say. It is read once, when the daemon starts.
func (m Models) Audit() config.Audit {
	eff, err := m.load()
	if err != nil {
		return config.Audit{}
	}
	return eff.Audit
}

// RetentionDays is sessions.retention_days as omni.conf says, under the org's
// ceiling, or why it can't be read.
func (m Models) RetentionDays() (int, error) {
	return m.retentionDays()
}

// CheckpointRetention is how old a native session's checkpoint can get: the
// checkpoint store's own 30 days, or sessions.retention_days if that is shorter.
// Checkpoints are copies of working files, kept to undo with, and a longer
// retention for session records isn't a reason to keep more of them.
func (m Models) CheckpointRetention() time.Duration {
	keep := checkpoint.DefaultRetention.MaxAge
	if r := m.Retention(); r > 0 {
		keep = min(keep, r)
	}
	return keep
}

// CaptureRetention is sessions.capture_retention_days. A config that can't be read
// gives the default, the week omni states, not something longer, and the org's
// ceiling holds over either.
func (m Models) CaptureRetention() time.Duration {
	keep := api.DefaultCaptureRetention
	if eff, err := m.userConfig(); err == nil && eff.SessionsCaptureRetentionDays.V >= 0 {
		keep = time.Duration(eff.SessionsCaptureRetentionDays.V) * 24 * time.Hour
	}
	if ceil, ok := m.retentionCeilings().capture(); ok {
		keep = min(keep, time.Duration(ceil)*24*time.Hour)
	}
	return keep
}

// SandboxExternal is sandbox.external. A config that can't be read says no: it is
// only ever on because a person's omni.conf says so.
func (m Models) SandboxExternal() bool {
	eff, err := m.load()
	return err == nil && eff.SandboxExternal.V
}

// MCPLimits is [mcp]. Unlike the rest of this, a config that can't be read is an error:
// no limits would be every server someone turned off, back on.
func (m Models) MCPLimits() (map[string]config.MCPLimit, error) { return m.MCPLimitsIn("") }

// MCPLimitsIn is MCPLimits for a session in project.
func (m Models) MCPLimitsIn(id event.ProjectID) (map[string]config.MCPLimit, error) {
	eff, err := m.loadIn(id)
	if err != nil {
		return nil, err
	}
	return eff.MCPLimits(), nil
}

// addedKey is the API of family on the key a person added for it, for a session in
// project. It's apikeys.ErrNoKey if there is none. What else it returns as an error
// is for the person, and says what to do.
func (m Models) addedKey(family string, project event.ProjectID) (provider.Provider, error) {
	if m.Keys == nil {
		return nil, apikeys.ErrNoKey
	}
	key, _, err := m.Keys.For(family, project)
	switch {
	case errors.Is(err, apikeys.ErrNotEnabled):
		return nil, fmt.Errorf("your %s key isn't enabled for this project, so nothing was sent. "+
			"Enable it here with: omni key enable %s, or in the app's settings", family, family)
	case err != nil:
		return nil, err
	}
	if m.Secrets != nil {
		m.Secrets.Add(key)
	}
	return provider.WithKey(family, key, m.bases[family])
}

// addedEntry says whether a person added a key for family, reading no keychain.
func (m Models) addedEntry(family string) (apikeys.Entry, bool) {
	if m.Keys == nil {
		return apikeys.Entry{}, false
	}
	return m.Keys.Has(family)
}

// holdFix is how to run a native session while the hold is on.
const holdFix = "omni keeps real provider credentials from native sessions until their sandbox has had an independent review. " +
	"Set native.backend in omni.conf to a [backends] entry at a loopback address, such as http://127.0.0.1:11434, with no api_key_env or api_key_helper"

// orgHoldsCredentials says the organization's policy set native.real_credentials off.
func orgHoldsCredentials(eff *config.Effective) bool {
	on, set := eff.OrgPolicy().Policy.SetValue("native.real_credentials")
	return set && !on
}

// onGivenKey says b is a gateway whose only credential is the key a person saved for
// it, which omni takes as it takes a key added with omni key add: the hold isn't on
// it. Saving a gateway, its key and choosing it are each a person's alone, and the
// key is read from omni's credentials file and dropped when the gateway moves to
// another server. A helper program, a client certificate, a variable or a backend
// omni.conf declares stays held, and the organization's no is to this one too.
func onGivenKey(eff *config.Effective, b config.Backend) bool {
	return b.Gateway && b.APIKeyEnv == config.GatewayKeyEnv(b.Name) && len(b.APIKeyHelper.V) == 0 && b.APIKeyHelper.Source == "" &&
		!b.HasClientCert() && !orgHoldsCredentials(eff)
}

// heldBackend is why nothing goes to b now, or nil if it may.
func heldBackend(eff *config.Effective, b config.Backend) error {
	if eff.NativeRealCredentials.V || onGivenKey(eff, b) {
		return nil
	}
	return backendHold(b)
}

// credentialHold says why config would hand a native session a real credential, or
// nil if it wouldn't. It runs before anything reads one, so it is the same whether
// the key is in the environment, in ~/.omni/credentials, not there at all, or would
// come from a helper, which doesn't run.
//
// A server on this machine stays allowed, because no key goes to it. A key does, if
// the backend names one: nothing says that variable isn't a real key, or that what's
// listening doesn't pass it on. Config ForModel refuses gets past here, and reads no
// credential.
func credentialHold(eff *config.Effective, model string) error {
	name := eff.NativeBackend.V
	if name == "" {
		family, ok := provider.FamilyOf(model)
		if !ok {
			return nil
		}
		return familyHold(family)
	}
	b, ok := eff.Backends.V[name]
	if !ok {
		return nil
	}
	return backendHold(b)
}

// familyHold is a provider's own API with no key added to omni. A key in the
// environment or ~/.omni/credentials doesn't count: it may be there for something
// else, and was never given to omni for this.
func familyHold(family string) error {
	return fmt.Errorf("native sessions call the %s API only on a key you added to omni, and there isn't one. "+
		"Add one with: omni key add %s, or in the app's settings. "+
		"omni doesn't use a key from the environment or ~/.omni/credentials for this", family, family)
}

// forwards says native.backend names a backend that, with no credential of omni's,
// still passes what it gets on to a model elsewhere, as far as its config shows: a
// gateway, which a person adds as a router to models by definition, whatever it
// holds itself; or one that sets headers, which may carry a credential of their own
// (config refuses only a value shaped like a key or bearer token) and are no sign of
// a model on this computer. A run on one is
// on a hosted model for the browser, though no hold applies to it.
func forwards(eff *config.Effective) bool {
	b, ok := eff.Backends.V[eff.NativeBackend.V]
	return ok && eff.NativeBackend.V != "" && (b.Gateway || len(b.Headers) > 0)
}

func backendHold(b config.Backend) error {
	if b.Gateway {
		if onLoopback(b.BaseURL) && b.APIKeyEnv == "" && b.APIKeyHelper.Source == "" && !b.HasClientCert() {
			return nil
		}
		if b.HasClientCert() && b.APIKeyEnv == "" && b.APIKeyHelper.Source == "" {
			return fmt.Errorf("omni didn't call %s. It signs in with a client certificate, and omni keeps real sign-ins away from its own sessions "+
				"until their safety box has been reviewed by someone outside the team. The gateway and its certificate stay saved. "+
				"To use it now, set native.allow_real_credentials in omni.conf yourself.", b.Name)
		}
		return fmt.Errorf("omni didn't call %s, because it isn't using real provider keys yet from a key helper or an organization-restricted "+
			"setup: native sessions can't reach those until their sandbox has had an independent review. The gateway stays saved. "+
			"A key you save for the gateway works. So does native.allow_real_credentials in omni.conf, set by you.", b.Name)
	}
	if !onLoopback(b.BaseURL) {
		return fmt.Errorf("native.backend %q isn't at a loopback address: %s", b.Name, holdFix)
	}
	if b.APIKeyEnv != "" {
		return fmt.Errorf("native.backend %q names api_key_env: %s", b.Name, holdFix)
	}
	if b.APIKeyHelper.Source != "" {
		return fmt.Errorf("native.backend %q names api_key_helper: %s", b.Name, holdFix)
	}
	if b.HasClientCert() {
		return fmt.Errorf("native.backend %q signs in with a client certificate, which is a real sign-in: %s, and no client_cert_file", b.Name, holdFix)
	}
	return nil
}

// onLoopback reports whether a URL's host is a loopback address. Only an address
// counts. A name, even localhost, is whatever the resolver says it is.
func onLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}
