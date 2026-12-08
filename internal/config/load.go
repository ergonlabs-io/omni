package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// AgentDefaults supplies the profile facts used by semantic checks. It is the
// zero value for an agent with no profile, such as native sessions.
type AgentDefaults struct {
	APIStyle string
	Upstream string
}

// Load calls LoadWith with zero options to resolve the effective configuration
// for agent by applying these layers in order:
//
//  1. built-in defaults
//  2. gateways, in settings.d/gateways.toml
//  3. client settings, in settings.d/app.toml
//  4. ~/.omni/omni.conf [defaults] and the global tables
//  5. ~/.omni/omni.conf [agents.<agent>]
//  6. ./.omni.conf (current working directory only — never an ancestor)
//  7. project settings, from the project's record (LoadWith only)
//  8. OMNI_* environment variables
//
// defaults carries the agent profile's API style and default upstream, so
// semantic checks can use them without this package knowing about agents.
//
// Layer 9 (CLI flags) is not applied here — call (*Effective).Override
// with the flags cmd/omni parsed.
//
// Load returns a non-nil error, in which case the returned *Effective must
// not be used to run the proxy, in two cases: some layer contains a
// credential-shaped value, or ~/.omni/credentials exists with permissions
// that let someone other than its owner read it. The first is
// the rule "no credentials in config, ever", and
// this package enforces it at Load rather than only at `omni config check`; the second is the same rule seen from the other side — the
// one file that may hold a key has to keep it. Every other problem — an
// unknown key, a disallowed project-config key, a mode typo — is recorded in
// Effective.Issues at LevelError or LevelWarning and does not stop Load;
// that is what `omni config check` reports.
func Load(agent string, defaults AgentDefaults) (*Effective, error) {
	return LoadWith(agent, defaults, LoadOptions{})
}

// LoadOptions are what LoadWith takes besides the agent and its defaults.
type LoadOptions struct {
	// Project is the settings of the project the session belongs to, or nil for none.
	Project *ProjectLayer
	// Org is where the organization's policy is. Nil is this device's: see org.System.
	Org *org.Source
}

// LoadWith is Load with options.
func LoadWith(agent string, defaults AgentDefaults, opts LoadOptions) (*Effective, error) {
	home, err := Home()
	if err != nil {
		return nil, err
	}
	return LoadFromWith(home, agent, defaults, opts)
}

// LoadFrom is Load with an explicit home directory, mainly for tests (which
// must point $OMNI_HOME at a t.TempDir() rather than call this directly —
// see the package tests for why: Load must go through Home() so it behaves
// exactly as it will for real users).
func LoadFrom(home, agent string, defaults AgentDefaults) (*Effective, error) {
	return LoadFromWith(home, agent, defaults, LoadOptions{})
}

// LoadFromWith is LoadFrom with options: with opts.Project set, the project's settings
// go in as the layer between ./.omni.conf and OMNI_*.
func LoadFromWith(home, agent string, defaults AgentDefaults, opts LoadOptions) (*Effective, error) {
	e := builtinDefaults(agent)
	e.agentDefaults = defaults
	e.home = home

	// Credentials first: they are not a layer and set nothing, but the
	// checks below ask whether each backend's key resolves, and an answer
	// that ignored the file would warn about a credential omni can see.
	creds, credIssues := loadCredentials(home)
	e.creds = creds
	e.Issues = append(e.Issues, credIssues...)

	loadGatewayLayer(e, home)
	loadAppLayer(e, home)
	if err := loadGlobalLayer(e, home, agent); err != nil {
		return nil, err
	}
	if err := loadProjectLayer(e); err != nil {
		return nil, err
	}
	if err := loadProjectSettingsLayer(e, opts.Project); err != nil {
		return nil, err
	}
	loadEnvLayer(e, agent)

	src := org.System(home)
	if opts.Org != nil {
		src = *opts.Org
	}
	e.org = org.Load(src)
	runChecks(e)

	if e.HasFatal() {
		return e, fmt.Errorf("config: refusing to load: %s", firstFatal(e.allIssues()))
	}
	return e, nil
}

func loadGlobalLayer(e *Effective, home, agent string) error {
	path := GlobalConfigPath(home)
	g, fl, err := loadGlobal(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("config: %s: %w", path, err)
	}
	applyDefaults(e, g.Defaults, func(p string) string { return fl.src("defaults." + p) }, &e.Issues)
	// Backends are global-only: no agent, project, or env layer declares
	// them. See Backend's doc comment for why a repo-local file must not.
	applyBackends(e, g.Backends, fl.src, &e.Issues)
	applyNative(e, g.Native, fl.src, &e.Issues)
	applyModels(e, g.Models, fl.src, &e.Issues)
	applySandbox(e, g.Sandbox, fl.src, &e.Issues)
	applyMCP(e, g.MCP, fl.src, &e.Issues)
	applyBudget(e, g.Budget, fl.src, &e.Issues)
	applySessions(e, g.Sessions, fl.src, &e.Issues)
	applyAudit(e, g.Audit, fl.src, &e.Issues)
	applyRelay(e, g.Relay, fl.src, &e.Issues)
	if av, ok := g.Agents[agent]; ok {
		applyAgent(e, av, func(p string) string { return fl.src("agents." + agent + "." + p) }, &e.Issues)
	}
	e.Issues = append(e.Issues, fl.issues...)
	return nil
}

func loadProjectLayer(e *Effective) error {
	cwd, err := os.Getwd()
	if err != nil {
		// Can't determine the project directory; skip this layer rather
		// than fail the whole load over it.
		return nil
	}
	path := ProjectConfigPath(cwd)
	// The sandbox holds this path with a directory while a command runs on Linux.
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		return nil
	}
	r, fl, err := loadProjectConfig(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("config: %s: %w", path, err)
	}
	applyAgent(e, r, func(p string) string { return fl.src(p) }, &e.Issues)
	e.Issues = append(e.Issues, fl.issues...)
	return nil
}

func loadEnvLayer(e *Effective, agent string) {
	d, a, srcD, srcA, issues := envLayers(agent)
	applyDefaults(e, d, func(p string) string { return srcD[p] }, &e.Issues)
	applyAgent(e, a, func(p string) string { return srcA[p] }, &e.Issues)
	e.Issues = append(e.Issues, issues...)
}

func firstFatal(issues []Issue) Issue {
	for _, is := range issues {
		if is.Level == LevelFatal {
			return is
		}
	}
	return Issue{}
}

// OverrideSource is what `omni -c` calls itself in provenance.
const OverrideSource = "-c"

// ParseOverrides turns -c's key=value arguments into what Override takes. A key
// given twice takes its last value. It doesn't repeat what it can't parse: an
// argument with no = could be a key pasted in the wrong place.
func ParseOverrides(pairs []string) (map[string]string, error) {
	out := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" {
			return nil, errors.New("config: -c takes key=value, as in -c mode=off")
		}
		out[key] = value
	}
	return out, nil
}

// BudgetKey reports whether a -c path is in [budget], which wrapped agents keep to as
// well as the daemon.
func BudgetKey(path string) bool { return strings.HasPrefix(path, "budget.") }

// NativeKey reports whether an override key is one the daemon reads. A launched agent
// never looks at these, [budget] aside, and the daemon looks at nothing else.
func NativeKey(path string) bool {
	if strings.HasPrefix(path, "native.") || strings.HasPrefix(path, "models.") || strings.HasPrefix(path, "sandbox.") || strings.HasPrefix(path, "mcp.") || strings.HasPrefix(path, "budget.") {
		return true
	}
	_, key, ok := backendKey(path)
	if !ok {
		return false
	}
	known, _ := setRawBackendField(&rawBackend{}, key, "1")
	return known || omniConfOnly(path)
}

// backendKey splits a backends.<name>.<key> path.
func backendKey(path string) (name, key string, ok bool) {
	rest, ok := strings.CutPrefix(path, "backends.")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, ".")
}

// Override applies layer 9 (CLI flags) on top of an already-loaded
// Effective. keys are dotted config paths in the same namespace as the file
// layers (e.g. "mode", "native.max_steps", "models.gpt-5*.context_window");
// source labels every value it sets, e.g. OverrideSource.
//
// This is the hook cmd/omni uses: parse its own flags, translate them to
// this map, and call Override once after Load.
//
// What a file layer can't set, this can't either. A credential-shaped key or value
// is refused without being repeated, what only a person may turn on is omni.conf's
// alone, and anything with no scalar key here (route, env, what a backend is) is
// unknown.
func (e *Effective) Override(overrides map[string]string, source string) error {
	if len(overrides) == 0 {
		return nil
	}
	var patch overridePatch
	var unknown []string
	for path, v := range overrides {
		if looksLikeCredential(path) || looksLikeCredential(v) {
			return errors.New("config: refusing override: it looks like a credential (API key or bearer token), " +
				"and those never go in config")
		}
		if omniConfOnly(path) {
			return fmt.Errorf("config: %s can only be set in omni.conf", path)
		}
		known, err := patch.set(path, v)
		if err != nil {
			return fmt.Errorf("config: override %s=%q: %w", path, v, err)
		}
		if !known {
			unknown = append(unknown, path)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return fmt.Errorf("config: unknown override key(s): %v", unknown)
	}
	loc := func(string) string { return source }
	applyDefaults(e, patch.defaults, loc, &e.Issues)
	applyAgent(e, patch.agent, loc, &e.Issues)
	applyNative(e, patch.native, loc, &e.Issues)
	applyModels(e, patch.models, loc, &e.Issues)
	applySandbox(e, patch.sandbox, loc, &e.Issues)
	applyMCP(e, patch.mcp, loc, &e.Issues)
	applyBudget(e, patch.budget, loc, &e.Issues)
	if err := applyBackendOverrides(e, patch.backends, loc); err != nil {
		return fmt.Errorf("config: refusing override: %w", err)
	}
	runChecks(e)
	if e.HasFatal() {
		return fmt.Errorf("config: refusing override: %s", firstFatal(e.allIssues()))
	}
	return nil
}

// overridePatch is one Override's keys, sorted into the layers that apply them.
type overridePatch struct {
	defaults rawDefaults
	agent    rawAgent
	native   rawNative
	models   map[string]rawModel
	backends map[string]rawBackend
	sandbox  rawSandbox
	mcp      map[string]rawMCP
	budget   rawBudget
}

func (p *overridePatch) set(path, v string) (bool, error) {
	if rest, ok := strings.CutPrefix(path, "native."); ok {
		return setRawNativeField(&p.native, rest, v)
	}
	if rest, ok := strings.CutPrefix(path, "sandbox."); ok {
		return setRawSandboxField(&p.sandbox, rest, v)
	}
	if rest, ok := strings.CutPrefix(path, "budget."); ok {
		return setRawBudgetField(&p.budget, rest, v)
	}
	if rest, ok := strings.CutPrefix(path, "mcp."); ok {
		// The key is what's after the last dot, as a server's name can hold dots of its own.
		i := strings.LastIndexByte(rest, '.')
		if i <= 0 {
			return false, nil
		}
		if p.mcp == nil {
			p.mcp = map[string]rawMCP{}
		}
		r := p.mcp[rest[:i]]
		known, err := setRawMCPField(&r, rest[i+1:], v)
		if known && err == nil {
			p.mcp[rest[:i]] = r
		}
		return known, err
	}
	if rest, ok := strings.CutPrefix(path, "models."); ok {
		// The key is what's after the last dot, as a glob can hold dots of its own.
		i := strings.LastIndexByte(rest, '.')
		if i <= 0 {
			return false, nil
		}
		if p.models == nil {
			p.models = map[string]rawModel{}
		}
		r := p.models[rest[:i]]
		known, err := setRawModelField(&r, rest[i+1:], v)
		if known && err == nil {
			p.models[rest[:i]] = r
		}
		return known, err
	}
	if name, key, ok := backendKey(path); ok {
		if p.backends == nil {
			p.backends = map[string]rawBackend{}
		}
		r := p.backends[name]
		known, err := setRawBackendField(&r, key, v)
		if known && err == nil {
			p.backends[name] = r
		}
		return known, err
	}
	if known, err := setRawDefaultsField(&p.defaults, path, v); known {
		return known, err
	}
	return setRawAgentField(&p.agent, path, v)
}

// DeriveUpstream sets the upstream a launch decision implies, unless the user
// has already named one, and re-runs the derived checks: the host a backend is
// compared against decides whether the agent's credential may be forwarded to
// it, so those checks must see the upstream the launch will really use.
func (e *Effective) DeriveUpstream(upstream, source string) {
	if e.Upstream.V != "" {
		return
	}
	e.Upstream = Value[string]{upstream, source}
	runChecks(e)
}
