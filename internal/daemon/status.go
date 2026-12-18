package daemon

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// sandboxFreshFor is how long one answer about the sandbox stands. Asking runs a
// command, and clients poll while a person sets things up.
const sandboxFreshFor = time.Minute

// Readiness answers daemon.status. It's the check a run makes, with nothing run: a
// session that would fail for a reason here reads as not ready, and a first turn
// doesn't have to fail to say so.
type Readiness struct {
	Models Models
	// Sandbox says if this machine can confine a session, with what to do if not.
	Sandbox func() error
	// Relays is how the daemon's relay connections stand, or nil with none set.
	Relays func() ([]api.RelayStatus, *api.PeerInboundStatus)

	mu      sync.Mutex
	asked   time.Time
	refused error

	// chrome is the last check of an installed Chrome for Testing, which hashes
	// nothing but looks at every file, so it stands for a while as the sandbox's does.
	chromeAsked time.Time
	chromeErr   error
}

// sandboxProbe builds and proves a sandbox, the way a run does, and closes it. It
// covers no folders, because what's in question is the machine.
func sandboxProbe(home string) func() error {
	return func() error {
		s, err := sandbox.New(sandbox.Options{
			OmniHome: home,
			Policy:   func() (sandbox.Policy, error) { return sandbox.Policy{}, nil },
		})
		if err != nil {
			return err
		}
		return s.Close()
	}
}

// Status reads config afresh, because that's what a run does, and a person who has
// just set a model should see it take effect.
func (r *Readiness) Status() api.StatusResult {
	got := api.StatusResult{Providers: []api.ProviderStatus{}, Sandbox: r.sandbox(), Browser: browser(), BrowserSetup: r.browserSetup()}
	if r.Relays != nil {
		got.Relays, got.PeerInbound = r.Relays()
	}
	eff, err := config.LoadFrom(r.Models.Home, NativeAgent, config.AgentDefaults{})
	if err != nil {
		got.Model = api.ModelStatus{ReasonCode: api.ReasonConfig, Problem: err.Error()}
		return got
	}
	got.Model = r.model(eff)
	got.Destination = destination(eff, got.Model.Default)
	got.Providers = providers(eff, got.Model.Default, r.Models)
	got.Ready = got.Model.Ready && (got.Sandbox.State == api.SandboxAvailable || got.Sandbox.State == api.SandboxExternal)
	return got
}

// externalDetail is what status says of sandbox.external, for a person.
const externalDetail = "omni isn't sandboxing new native sessions' commands: sandbox.external in omni.conf says this machine is already isolated, so only that isolation holds them"

func (r *Readiness) sandbox() api.SandboxStatus {
	// What a new session would run under, so it isn't kept with the probe's answer.
	if r.Models.SandboxExternal() {
		return api.SandboxStatus{State: api.SandboxExternal, Detail: externalDetail}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asked.IsZero() || time.Since(r.asked) > sandboxFreshFor {
		r.refused = r.Sandbox()
		r.asked = time.Now()
	}
	if r.refused != nil {
		return api.SandboxStatus{State: api.SandboxUnavailable, Detail: r.refused.Error()}
	}
	return api.SandboxStatus{State: api.SandboxAvailable}
}

func (r *Readiness) model(eff *config.Effective) api.ModelStatus {
	model := r.Models.Default()
	status := api.ModelStatus{Default: model}
	if model == "" {
		status.ReasonCode = api.ReasonNoModel
		status.Problem = "no default model: set native.model in omni.conf, or name one when you create a session"
		return status
	}
	hold := credentialHold(eff, model)
	if family, ok := provider.FamilyOf(model); ok && hold != nil && eff.NativeBackend.V == "" {
		if _, added := r.Models.addedEntry(family); added {
			status.Ready = true
			return status
		}
		if !eff.NativeRealCredentials.V {
			status.ReasonCode = api.ReasonNoCredential
			status.Problem = hold.Error()
			return status
		}
	}
	b, declared := eff.Backends.V[eff.NativeBackend.V]
	given := declared && eff.NativeBackend.V != "" && onGivenKey(eff, b)
	if hold != nil && !given && !eff.NativeRealCredentials.V {
		status.ReasonCode = api.ReasonHeld
		status.Problem = hold.Error()
		return status
	}
	if _, err := provider.ForModel(eff, model, r.Models.Helpers); err != nil {
		status.ReasonCode = api.ReasonProvider
		if name := activeProvider(eff, model); name != "" && needsCredential(eff, name) {
			status.ReasonCode = api.ReasonNoCredential
		}
		status.Problem = err.Error()
		return status
	}
	status.Ready = true
	return status
}

// browser is each level of browser and computer use. It reads no config, which is
// the point: see package enablement.
func browser() []api.LevelStatus {
	list := []api.LevelStatus{}
	for _, l := range enablement.Levels {
		status := api.LevelStatus{Level: l.String(), Title: l.Title(), Allowed: true}
		if err := enablement.Check(l); err != nil {
			status.Allowed, status.ReasonCode, status.Problem = false, api.LevelControlsMissing, err.Error()
			for _, c := range enablement.Missing(l) {
				status.Missing = append(status.Missing, c.What)
			}
		}
		list = append(list, status)
	}
	return list
}

// browserOffWords is what status says of a browser omni.conf turned off.
const browserOffWords = "native.first_party_servers in ~/.omni/omni.conf leaves omni's browser out, so native sessions don't have it. " +
	"Take that line out, or add \"omni.browser\" to it, to turn it back on."

// browserSetup says whether omni's browser is on and, on macOS, whether its Chrome
// for Testing is installed. A config that can't be read turns it off, as it does for
// a session (Models.FirstParty).
func (r *Readiness) browserSetup() *api.BrowserSetup {
	if !slices.Contains(r.Models.FirstParty(), firstparty.BrowserName) {
		return &api.BrowserSetup{Off: browserOffWords}
	}
	setup := &api.BrowserSetup{On: true}
	if goos != "darwin" || r.Models.Home == "" {
		return setup
	}
	// The app's browser is used only where prepareBrowser uses it: for a browser that
	// keeps no sign-ins. One that keeps them still needs Chrome for Testing.
	if _, ok := appBrowser(); ok && !keepsSignIns(firstparty.Catalog()) {
		setup.Chrome = api.ChromeApp
		return setup
	}
	c, err := driver.ChromeForTestingIn(filepath.Join(r.Models.Home, shippedServers))
	if err != nil {
		return setup
	}
	if !c.Present() {
		setup.Chrome, setup.Problem = api.ChromeMissing, notReady(c.NotInstalled()).Error()
		return setup
	}
	r.mu.Lock()
	if r.chromeAsked.IsZero() || time.Since(r.chromeAsked) > sandboxFreshFor {
		_, r.chromeErr = c.Find()
		r.chromeAsked = time.Now()
	}
	err = r.chromeErr
	r.mu.Unlock()
	switch {
	case err == nil:
		setup.Chrome = api.ChromeInstalled
	case errors.Is(err, driver.ErrNoCfT):
		setup.Chrome, setup.Problem = api.ChromeMissing, notReady(err).Error()
	default:
		setup.Chrome, setup.Problem = api.ChromeChanged, notReady(err).Error()
	}
	return setup
}

// activeProvider names what a session of this model calls, if anything does.
func activeProvider(eff *config.Effective, model string) string {
	if eff.NativeBackend.V != "" {
		return eff.NativeBackend.V
	}
	family, _ := provider.FamilyOf(model)
	return family
}

// needsCredential says if a provider is short of only its key.
func needsCredential(eff *config.Effective, name string) bool {
	if b, ok := eff.Backends.V[name]; ok {
		if b.APIKeyEnv == "" {
			return false
		}
		_, _, found := eff.BackendSecret(b)
		return !found
	}
	return name == provider.FamilyAnthropic || name == provider.FamilyOpenAI
}

// providers lists every way config offers of reaching a model: each provider's own
// API, then each backend. The state of one is what a session using it would meet.
func providers(eff *config.Effective, model string, m Models) []api.ProviderStatus {
	helpers := m.Helpers
	active := activeProvider(eff, model)
	held := !eff.NativeRealCredentials.V
	list := []api.ProviderStatus{}
	for _, family := range []string{provider.FamilyAnthropic, provider.FamilyOpenAI} {
		p := api.ProviderStatus{Name: family, Kind: "family", Active: family == active}
		_, err := provider.New(eff, family)
		e, added := m.addedEntry(family)
		switch {
		case added:
			p.State = api.ProviderReady
			if !e.Scope.All {
				p.Detail = fmt.Sprintf("on the key you added, in the %s it's enabled for", projectCount(len(e.Scope.Projects)))
			}
		case held && err != nil:
			p.State, p.Detail = api.ProviderNoCredential, familyHold(family).Error()
		case err != nil:
			p.State, p.Detail = api.ProviderNoCredential, err.Error()
		case held:
			p.State, p.Detail = api.ProviderHeld, familyHold(family).Error()
		default:
			p.State = api.ProviderReady
		}
		list = append(list, p)
	}
	for _, name := range slices.Sorted(maps.Keys(eff.Backends.V)) {
		b := eff.Backends.V[name]
		p := api.ProviderStatus{Name: name, Kind: "backend", Active: name == active}
		_, err := provider.NewBackend(eff, b, helpers)
		switch {
		case err != nil && needsCredential(eff, name):
			p.State, p.Detail = api.ProviderNoCredential, err.Error()
		case err != nil:
			p.State, p.Detail = api.ProviderUnusable, err.Error()
		case heldBackend(eff, b) != nil:
			p.State, p.Detail = api.ProviderHeld, heldBackend(eff, b).Error()
		default:
			p.State = api.ProviderReady
		}
		list = append(list, p)
	}
	return list
}

func projectCount(n int) string {
	if n == 1 {
		return "1 project"
	}
	return fmt.Sprintf("%d projects", n)
}
