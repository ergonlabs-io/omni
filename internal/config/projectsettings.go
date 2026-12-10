package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Project settings are a project's own layer of configuration: what a person set once
// for every session in a project, native and wrapped, across all its folders. The
// daemon keeps them in the project's record under the omni home, which no repository
// can write, so unlike ./.omni.conf they are the person's own words. They sit above the
// repo file and below OMNI_* and the command line:
//
//  1. built-in defaults
//  2. gateways, in settings.d/gateways.toml
//  3. client settings, in settings.d/app.toml
//  4. ~/.omni/omni.conf [defaults] and the global tables
//  5. ~/.omni/omni.conf [agents.<agent>]
//  6. ./.omni.conf
//  7. project settings
//  8. OMNI_* environment variables
//  9. command-line flags and -c
//
// They use omni.conf's names, and go through one validator, ParseProjectSettings, which
// rejects an unknown key and a key that stays global, naming where that key lives.
//
// Some keys only ever tighten, whatever layer is higher: a project can't take back a
// read_only path a repo asked for, a tool a global table denies, or a network a global
// omni.conf turned off. Those merge (see applyProjectSettings), and where a project's
// value lost to a tighter one, Effective.Tightened says so.

// ProjectLayer is one project's settings as its record keeps them: TOML, in omni.conf's
// names. Settings is the text a person wrote, or that omni wrote for them.
type ProjectLayer struct {
	ID       string
	Name     string
	Settings string
}

// Source is what `omni config show` and the API call this layer: it names the project
// and its ID, so a value can be traced to the record that set it.
func (p ProjectLayer) Source() string { return ProjectSource(p.Name, p.ID) }

// ProjectSource labels a value that came from a project's settings.
func ProjectSource(name, id string) string {
	return fmt.Sprintf("project settings of %s (%s)", name, id)
}

// IsProjectSource reports whether a source is a project's settings.
func IsProjectSource(source string) bool { return strings.HasPrefix(source, "project settings of ") }

// Tightening is a project setting that lost to a tighter value in a lower layer. These
// keys merge so they never loosen, and this is how explain says so.
type Tightening struct {
	Path string
	// Wanted is what the project asked for, and Kept what applies, with the source that
	// kept it.
	Wanted string
	Kept   string
	By     string
	// Source is the project's own source label.
	Source string
}

func (t Tightening) String() string {
	return fmt.Sprintf("%s: %s asks for %s, but %s keeps %s", t.Path, t.Source, t.Wanted, t.By, t.Kept)
}

// rawProjectSettings mirrors what a project's settings may hold. Every key has the
// name omni.conf gives it, and the few with no global counterpart (bridge, nudge,
// read_only, policy, sandbox.writable, [schedule]) are what a project alone can say.
type rawProjectSettings struct {
	Sharing  []event.SharingEntry `toml:"sharing"`
	Mode     *string              `toml:"mode"`
	Route    []rawRoute           `toml:"route"`
	Native   rawNative            `toml:"native"`
	Models   map[string]rawModel  `toml:"models"`
	Sandbox  rawProjectSandbox    `toml:"sandbox"`
	MCP      map[string]rawMCP    `toml:"mcp"`
	Budget   rawBudget            `toml:"budget"`
	Policy   []string             `toml:"policy"`
	ReadOnly []string             `toml:"read_only"`
	Bridge   *bool                `toml:"bridge"`
	Nudge    *bool                `toml:"nudge"`
	Schedule rawScheduleDefaults  `toml:"schedule"`
}

type rawProjectSandbox struct {
	Env      rawSandboxEnv `toml:"env"`
	Network  *bool         `toml:"network"`
	Writable []string      `toml:"writable"`
}

// rawScheduleDefaults are what a schedule made in the project starts with when its
// own spec says nothing.
type rawScheduleDefaults struct {
	TimeZone           *string `toml:"time_zone"`
	OnMissed           *string `toml:"on_missed"`
	ExpiresIn          *string `toml:"expires_in"`
	MaxTokensPerFiring *int64  `toml:"max_tokens_per_firing"`
	MaxTokensTotal     *int64  `toml:"max_tokens_total"`
}

// projectSettingsNative are the [native] keys a project may set: its model, its child
// sessions and what one session may use. What a provider account shares between
// projects, and what only omni.conf may turn on, stay out.
var projectSettingsNative = []string{
	"model", "backend", "subagent_model",
	"max_depth", "tree_max_tokens", "tree_max_minutes", "tree_max_tasks",
	"max_steps", "compact_at_percent", "max_skills", "max_skill_bytes",
}

// projectSettingsScalars are every exact key a project's settings may hold. models.*,
// mcp.*, sandbox.env.set.* and route are checked on their own.
var projectSettingsScalars = func() map[string]bool {
	out := map[string]bool{
		"sharing": true, "mode": true, "bridge": true, "nudge": true, "policy": true, "read_only": true,
		"sandbox.network": true, "sandbox.writable": true,
		"sandbox.env.inherit": true, "sandbox.env.exclude": true,
		"schedule.time_zone": true, "schedule.on_missed": true, "schedule.expires_in": true,
		"schedule.max_tokens_per_firing": true, "schedule.max_tokens_total": true,
	}
	for _, k := range projectSettingsNative {
		out["native."+k] = true
	}
	for k := range knownBudgetPaths {
		if !peerBudgetKey("budget." + k) {
			out["budget."+k] = true
		}
	}
	return out
}()

// ProjectSettingKeys lists the keys a project's settings take, for a client to offer.
// A pattern stands for a name a person picks.
func ProjectSettingKeys() []string {
	keys := slices.Sorted(maps.Keys(projectSettingsScalars))
	keys = append(keys, "route", "sandbox.env.set.<NAME>")
	for _, k := range slices.Sorted(maps.Keys(knownModelPaths)) {
		if !isPriceKey(k) {
			keys = append(keys, "models.<glob>."+k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(knownMCPPaths)) {
		keys = append(keys, "mcp.<server>."+k)
	}
	return keys
}

// isPriceKey reports whether a [models.<glob>] key is one of its price_* keys, which only
// omni.conf sets: what a model costs is one figure, whatever project runs it.
func isPriceKey(k string) bool { return strings.HasPrefix(k, "price_") }

// globalOnly says where a key a project can't set lives instead, or "" if a project
// may set it or it isn't a key at all.
func globalOnly(path string) string {
	under := func(prefix string) bool { return path == prefix || strings.HasPrefix(path, prefix+".") }
	switch {
	case under("backends"):
		return "backends are declared in ~/.omni/omni.conf's [backends] tables; a project names one with native.backend or a [[route]] rule"
	case path == realCredentialsKey, path == firstPartyKey, path == browserHeadedKey, path == sandboxExternalKey:
		return path + " is read from ~/.omni/omni.conf and nowhere else"
	case under("native.max_inflight"), under("native.provider_max_inflight"):
		return path + " is shared by every project on a provider account, so it stays in ~/.omni/omni.conf's [native] table"
	case peerBudgetKey(path):
		return path + " limits messages between sessions, which can be in different projects, so it stays in ~/.omni/omni.conf's [budget] table"
	case under("sessions"):
		return "retention is kept for the whole machine, in ~/.omni/omni.conf's [sessions] table"
	case under("audit"):
		return "audit export is kept for the whole machine, in ~/.omni/omni.conf's [audit] table"
	case under("relay"):
		return "the relays this device connects to are kept for the whole machine, in ~/.omni/omni.conf's [relay] table"
	case under("daemon"), under("gateways"), under("serve"):
		return "daemon settings are kept for the whole machine: use omni.conf, `omni serve -c` or the app's settings"
	case under("defaults"), under("agents"):
		return "this is a table of ~/.omni/omni.conf itself"
	case under("binary"), under("upstream"), under("redact"), under("record"), under("listen_port"), under("chatgpt_routing"), under("env"):
		return path + " is set per agent, in ~/.omni/omni.conf's [agents.<name>] table"
	}
	return ""
}

// peerBudgetKey reports a [budget] key that limits peer delivery rather than what a
// session spends.
func peerBudgetKey(path string) bool {
	switch path {
	case "budget.wake_day_max_wakes", "budget.wake_day_max_tokens", "budget.message_max_hops", "budget.channel_day_max_messages", "budget.channel_day_max_tokens", "budget.message_max_bytes":
		return true
	}
	return false
}

// ProjectSettings is a project's settings, checked.
type ProjectSettings struct {
	raw rawProjectSettings
	// Text is what was checked, as it was given.
	Text string
}

// Raw values a client or the daemon reads without loading the whole config.

// Sharing returns the explicit sharing audiences. No entries means owner only.
func (p *ProjectSettings) Sharing() []event.SharingEntry {
	if p == nil {
		return nil
	}
	return slices.Clone(p.raw.Sharing)
}

// SharingRank orders the three sharing levels. Unknown levels have no authority.
func SharingRank(level string) int {
	switch level {
	case "view":
		return 1
	case "chat":
		return 2
	case "control":
		return 3
	}
	return 0
}

// CheckSharing rejects malformed entries and duplicate audiences.
func CheckSharing(entries []event.SharingEntry) error {
	if len(entries) > maxListEntries {
		return fmt.Errorf("%w: too many sharing entries", ErrProjectSettings)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.Audience == "" || looksLikeCredential(e.Audience) || strings.TrimSpace(e.Audience) != e.Audience || len(e.Audience) > maxEntryBytes || strings.ContainsAny(e.Audience, "\x00\n\r") || seen[e.Audience] || SharingRank(e.Level) == 0 {
			return fmt.Errorf("%w: invalid or duplicate sharing audience or level", ErrProjectSettings)
		}
		// Only a peer: entry is bound to a key, and the daemon writes it.
		if e.Key != "" && (!strings.HasPrefix(e.Audience, "peer:") || len(e.Key) > maxEntryBytes || strings.ContainsAny(e.Key, "\x00\n\r \t")) {
			return fmt.Errorf("%w: invalid sharing key", ErrProjectSettings)
		}
		seen[e.Audience] = true
	}
	return nil
}

// Bridge says the project turns the bridge on.
func (p *ProjectSettings) Bridge() bool { return p != nil && p.raw.Bridge != nil && *p.raw.Bridge }

// BridgeSet says what the project says of the bridge, and whether it says anything:
// a wrapped session has it unless something turns it off.
func (p *ProjectSettings) BridgeSet() (on, set bool) {
	if p == nil || p.raw.Bridge == nil {
		return false, false
	}
	return *p.raw.Bridge, true
}

// Nudge says the project turns nudging on.
func (p *ProjectSettings) Nudge() bool { return p != nil && p.raw.Nudge != nil && *p.raw.Nudge }

// Model is native.model as the project sets it, or "".
func (p *ProjectSettings) Model() string {
	if p == nil || p.raw.Native.Model == nil {
		return ""
	}
	return *p.raw.Native.Model
}

// ReadOnly is read_only as the project sets it.
func (p *ProjectSettings) ReadOnly() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.raw.ReadOnly)
}

// Writable is sandbox.writable as the project sets it.
func (p *ProjectSettings) Writable() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.raw.Sandbox.Writable)
}

// Policy is the project's policy rules.
func (p *ProjectSettings) Policy() []string {
	if p == nil {
		return nil
	}
	return slices.Clone(p.raw.Policy)
}

// maxProjectSettings bounds a project's settings, as it does a repo's file.
const maxProjectSettings = maxProjectFile

// maxListEntries and maxEntryBytes bound read_only, policy and sandbox.writable, which
// every session in the project carries.
const (
	maxListEntries = 1000
	maxEntryBytes  = 1024
)

// ErrProjectSettings marks settings that can't be taken. Its message says every
// problem, one to a line, and what to do about each.
var ErrProjectSettings = errors.New("project settings")

// ParseProjectSettings checks a project's settings and returns them. Anything wrong is
// an error, never a warning: these are written through omni, and the person writing
// them is there to hear it. An unknown key is refused with what it might have meant,
// and a key that stays global with where it lives.
func ParseProjectSettings(text string) (*ProjectSettings, error) {
	if len(text) > maxProjectSettings {
		return nil, fmt.Errorf("%w: over %d bytes", ErrProjectSettings, maxProjectSettings)
	}
	ps := &ProjectSettings{Text: text}
	if strings.TrimSpace(text) == "" {
		return ps, nil
	}
	var generic map[string]interface{}
	if _, err := toml.Decode(text, &generic); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProjectSettings, err)
	}
	var problems []string
	leaves := map[string]interface{}{}
	flattenLeaves("", generic, leaves)
	for _, p := range sortedLeaves(leaves) {
		if msg := checkProjectLeaf(p, leaves[p]); msg != "" {
			problems = append(problems, msg)
		}
	}
	if len(problems) == 0 {
		md, err := toml.Decode(text, &ps.raw)
		if err != nil {
			problems = append(problems, err.Error())
		} else if undecoded := md.Undecoded(); len(undecoded) > 0 {
			for _, k := range undecoded {
				problems = append(problems, fmt.Sprintf("%s: unknown key", k.String()))
			}
		}
	}
	if len(problems) == 0 {
		problems = append(problems, ps.semanticProblems()...)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w:\n  %s", ErrProjectSettings, strings.Join(problems, "\n  "))
	}
	return ps, nil
}

// checkProjectLeaf says what is wrong with one key, or "".
func checkProjectLeaf(path string, v interface{}) string {
	if looksLikeCredential(path) {
		return "a key looks like a credential (API key or bearer token), and those never go in config"
	}
	if s, ok := v.(string); ok && looksLikeCredential(s) {
		return path + ": looks like a credential (API key or bearer token), and those never go in config"
	}
	if list, ok := v.([]interface{}); ok {
		for _, el := range list {
			if s, ok := el.(string); ok && looksLikeCredential(s) {
				return path + ": looks like a credential (API key or bearer token), and those never go in config"
			}
		}
	}
	if where := globalOnly(path); where != "" {
		return fmt.Sprintf("%s can't be set for a project: %s", path, where)
	}
	if path == "sharing" {
		return ""
	}
	if path == "route" {
		if issues := checkRouteKeys(v, "route", ""); len(issues) > 0 {
			return issues[0].Message
		}
		return ""
	}
	if projectSettingsScalars[path] {
		return ""
	}
	if name, ok := strings.CutPrefix(path, "sandbox.env.set."); ok && name != "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(path, "models."); ok {
		if i := strings.LastIndexByte(rest, '.'); i > 0 && isPriceKey(rest[i+1:]) {
			return fmt.Sprintf("%s: a model's price is the same in every project, so it is set in omni.conf", path)
		}
	}
	for _, table := range []struct {
		prefix string
		known  map[string]bool
	}{{"models.", knownModelPaths}, {"mcp.", knownMCPPaths}} {
		rest, ok := strings.CutPrefix(path, table.prefix)
		if !ok {
			continue
		}
		i := strings.LastIndexByte(rest, '.')
		if i > 0 && table.known[rest[i+1:]] {
			return ""
		}
		if i <= 0 {
			return fmt.Sprintf("%s: a [%s<name>] table holds keys, not a value", path, strings.TrimSuffix(table.prefix, "."))
		}
		return unknownKeyIssue(path, rest[i+1:], "", table.known).Message
	}
	return unknownKeyIssue(path, path, "", projectSettingsScalars).Message
}

// semanticProblems applies the settings to the built-in defaults, which runs every
// range check omni.conf's values get, and checks the lists only a project has.
func (p *ProjectSettings) semanticProblems() []string {
	e := builtinDefaults(NativeAgentName)
	var issues []Issue
	applyProjectSettings(e, p, func(string) string { return "" }, &issues)
	var out []string
	if err := CheckSharing(p.raw.Sharing); err != nil {
		out = append(out, err.Error())
	}
	for _, is := range issues {
		if is.Level >= LevelError {
			out = append(out, fmt.Sprintf("%s: %s", is.Path, is.Message))
		}
	}
	for _, list := range []struct {
		path  string
		items []string
	}{{"read_only", p.raw.ReadOnly}, {"policy", p.raw.Policy}, {"sandbox.writable", p.raw.Sandbox.Writable}} {
		if len(list.items) > maxListEntries {
			out = append(out, fmt.Sprintf("%s: %d entries, over the limit of %d", list.path, len(list.items), maxListEntries))
		}
		for _, item := range list.items {
			switch {
			case len(item) > maxEntryBytes:
				out = append(out, fmt.Sprintf("%s: an entry is over %d bytes", list.path, maxEntryBytes))
			case strings.TrimSpace(item) == "", strings.ContainsRune(item, 0):
				out = append(out, fmt.Sprintf("%s: %q can't be an entry", list.path, item))
			}
		}
	}
	for _, w := range p.raw.Sandbox.Writable {
		if !strings.HasPrefix(w, "/") {
			out = append(out, fmt.Sprintf("sandbox.writable: %q is not an absolute path", w))
		}
	}
	s := p.raw.Schedule
	if s.OnMissed != nil && *s.OnMissed != "skip" && *s.OnMissed != "run" {
		out = append(out, fmt.Sprintf("schedule.on_missed: %q is not run or skip", *s.OnMissed))
	}
	for _, n := range []struct {
		path string
		v    *int64
	}{{"schedule.max_tokens_per_firing", s.MaxTokensPerFiring}, {"schedule.max_tokens_total", s.MaxTokensTotal}} {
		if n.v != nil && *n.v < 1 {
			out = append(out, fmt.Sprintf("%s: %d is out of range (want 1 or more)", n.path, *n.v))
		}
	}
	if s.ExpiresIn != nil {
		if _, ok := durationOK(s.ExpiresIn, "schedule.expires_in", func(string) string { return "" }, &[]Issue{}); !ok {
			out = append(out, fmt.Sprintf("schedule.expires_in: %q is not a duration", *s.ExpiresIn))
		}
	}
	return out
}

// NativeAgentName is the agent native sessions load config for.
const NativeAgentName = "native"

// applyProjectSettings overlays a project's settings onto e. Most keys replace what
// lower layers said, as any layer's do. The ones that guard something merge instead,
// so a project can add to them and never take away: see the doc comment at the top.
func applyProjectSettings(e *Effective, p *ProjectSettings, loc locator, issues *[]Issue) {
	if p == nil {
		return
	}
	r := p.raw
	if r.Mode != nil {
		applyMode(e, *r.Mode, loc("mode"), issues)
	}
	applyRoutes(e, r.Route, loc, issues)

	// Only what ParseProjectSettings let through can be here, and the rest is cleared
	// again so nothing added to rawNative later reaches a project by accident.
	var native rawNative
	native.Model, native.Backend, native.SubagentModel = r.Native.Model, r.Native.Backend, r.Native.SubagentModel
	native.MaxDepth, native.TreeMaxTokens, native.TreeMaxMinutes, native.TreeMaxTasks = r.Native.MaxDepth, r.Native.TreeMaxTokens, r.Native.TreeMaxMinutes, r.Native.TreeMaxTasks
	native.MaxSteps, native.CompactAtPercent, native.MaxSkills, native.MaxSkillBytes = r.Native.MaxSteps, r.Native.CompactAtPercent, r.Native.MaxSkills, r.Native.MaxSkillBytes
	applyNative(e, native, loc, issues)
	applyModels(e, r.Models, loc, issues)
	applySandbox(e, rawSandbox{Env: r.Sandbox.Env}, loc, issues)
	applyProjectMCP(e, r.MCP, loc, issues)
	applyBudget(e, r.Budget, loc, issues)

	if r.Sandbox.Network != nil {
		wanted := *r.Sandbox.Network
		if wanted && e.SandboxNetwork.Source != builtinSource && !e.SandboxNetwork.V {
			e.Tightened = append(e.Tightened, Tightening{Path: "sandbox.network", Wanted: "true", Kept: "false", By: e.SandboxNetwork.Source, Source: loc("sandbox.network")})
		} else {
			e.SandboxNetwork = Value[bool]{wanted, loc("sandbox.network")}
		}
	}
	if r.Sandbox.Writable != nil {
		e.SandboxWritable = Value[[]string]{slices.Clone(r.Sandbox.Writable), loc("sandbox.writable")}
	}
	if r.ReadOnly != nil {
		e.ProjectReadOnly = Value[[]string]{slices.Clone(r.ReadOnly), loc("read_only")}
	}
	if r.Policy != nil {
		e.ProjectPolicy = Value[[]string]{slices.Clone(r.Policy), loc("policy")}
	}
	if r.Bridge != nil {
		e.Bridge = Value[bool]{*r.Bridge, loc("bridge")}
	}
	if r.Nudge != nil {
		e.Nudge = Value[bool]{*r.Nudge, loc("nudge")}
	}
	s := r.Schedule
	setString := func(v *string, dst *Value[string], path string) {
		if v != nil {
			*dst = Value[string]{*v, loc(path)}
		}
	}
	setString(s.TimeZone, &e.ScheduleTimeZone, "schedule.time_zone")
	setString(s.OnMissed, &e.ScheduleOnMissed, "schedule.on_missed")
	setString(s.ExpiresIn, &e.ScheduleExpiresIn, "schedule.expires_in")
	if s.MaxTokensPerFiring != nil {
		e.ScheduleMaxTokensPerFiring = Value[int64]{*s.MaxTokensPerFiring, loc("schedule.max_tokens_per_firing")}
	}
	if s.MaxTokensTotal != nil {
		e.ScheduleMaxTokensTotal = Value[int64]{*s.MaxTokensTotal, loc("schedule.max_tokens_total")}
	}
}

// applyProjectMCP is applyMCP for a project, which can turn a server off, take tools
// away and narrow the tools it offers, but never undo a lower layer's doing any of
// these: a server omni.conf turned off stays off, a tool it disabled stays disabled,
// and a list of enabled tools only gets shorter.
func applyProjectMCP(e *Effective, tables map[string]rawMCP, loc locator, issues *[]Issue) {
	if len(tables) == 0 {
		return
	}
	before := maps.Clone(e.MCP)
	applyMCP(e, tables, loc, issues)
	for id, was := range before {
		now, ok := e.MCP[id]
		if !ok {
			continue
		}
		base := "mcp." + id + "."
		if was.Enabled.Source != "" && !was.Enabled.V && now.Enabled.V {
			e.Tightened = append(e.Tightened, Tightening{Path: base + "enabled", Wanted: "true", Kept: "false", By: was.Enabled.Source, Source: now.Enabled.Source})
			now.Enabled = was.Enabled
		}
		if was.DisabledTools.Source != "" && now.DisabledTools.Source != was.DisabledTools.Source {
			union := slices.Clone(now.DisabledTools.V)
			for _, t := range was.DisabledTools.V {
				if !slices.Contains(union, t) {
					union = append(union, t)
				}
			}
			slices.Sort(union)
			if len(union) != len(now.DisabledTools.V) {
				e.Tightened = append(e.Tightened, Tightening{Path: base + "disabled_tools", Wanted: strings.Join(now.DisabledTools.V, ", "),
					Kept: strings.Join(union, ", "), By: was.DisabledTools.Source, Source: now.DisabledTools.Source})
			}
			now.DisabledTools = Value[[]string]{union, now.DisabledTools.Source}
			now.unreadable = now.unreadable || was.unreadable
		}
		if was.EnabledTools.Source != "" && now.EnabledTools.Source != was.EnabledTools.Source {
			var both []string
			for _, t := range now.EnabledTools.V {
				if slices.Contains(was.EnabledTools.V, t) {
					both = append(both, t)
				}
			}
			if both == nil {
				both = []string{}
			}
			if len(both) != len(now.EnabledTools.V) {
				e.Tightened = append(e.Tightened, Tightening{Path: base + "enabled_tools", Wanted: strings.Join(now.EnabledTools.V, ", "),
					Kept: strings.Join(both, ", "), By: was.EnabledTools.Source, Source: now.EnabledTools.Source})
			}
			now.EnabledTools = Value[[]string]{both, now.EnabledTools.Source}
		}
		e.MCP[id] = now
	}
}

// loadProjectSettingsLayer applies opts.Project, if there is one. Settings that no
// longer check, which a newer omni's record could hold, refuse the load: the person
// asked for something, and going on without it could be running with less care than
// they asked for.
func loadProjectSettingsLayer(e *Effective, layer *ProjectLayer) error {
	if layer == nil {
		return nil
	}
	ps, err := ParseProjectSettings(layer.Settings)
	if err != nil {
		return fmt.Errorf("config: %s: %w", layer.Source(), err)
	}
	e.Project = &ProjectInfo{ID: layer.ID, Name: layer.Name}
	source := layer.Source()
	applyProjectSettings(e, ps, func(string) string { return source }, &e.Issues)
	return nil
}

// ProjectInfo names the project whose settings an Effective took in.
type ProjectInfo struct {
	ID   string
	Name string
}

// SetProjectSetting sets one key of a project's settings and returns the new text,
// checked. value is TOML, as it would be written after `key = ` in a file, and a word
// that isn't TOML is taken as a string, so `native.model claude-sonnet-5` works
// unquoted. Comments in the text are kept only by edit and import, as the text is
// rewritten.
func SetProjectSetting(text, key, value string) (string, error) {
	doc, err := decodeSettings(text)
	if err != nil {
		return "", err
	}
	v, err := parseSettingValue(value)
	if err != nil {
		return "", err
	}
	if err := setPath(doc, key, v); err != nil {
		return "", err
	}
	return encodeSettings(doc)
}

// SetProjectSharing replaces the sharing list in a project's settings, keeping
// everything else, and returns the new text, checked. The daemon uses it to write
// the keys it binds peer: entries to.
func SetProjectSharing(text string, entries []event.SharingEntry) (string, error) {
	doc, err := decodeSettings(text)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		delete(doc, "sharing")
		return encodeSettings(doc)
	}
	list := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		m := map[string]any{"audience": e.Audience, "level": e.Level}
		if e.Key != "" {
			m["key"] = e.Key
		}
		list = append(list, m)
	}
	doc["sharing"] = list
	return encodeSettings(doc)
}

// UnsetProjectSetting takes a key out of a project's settings, and any table it leaves
// empty. Taking out a key that isn't there changes nothing.
func UnsetProjectSetting(text, key string) (string, error) {
	doc, err := decodeSettings(text)
	if err != nil {
		return "", err
	}
	unsetPath(doc, splitKey(key))
	return encodeSettings(doc)
}

// ProjectSettingValue returns one key's value as the settings hold it, or false.
func ProjectSettingValue(text, key string) (any, bool, error) {
	doc, err := decodeSettings(text)
	if err != nil {
		return nil, false, err
	}
	var cur any = doc
	for _, part := range splitKey(key) {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false, nil
		}
		if cur, ok = m[part]; !ok {
			return nil, false, nil
		}
	}
	return cur, true, nil
}

// ProjectSettingsLeaves flattens a project's settings to dotted keys and values.
func ProjectSettingsLeaves(text string) (map[string]any, error) {
	doc, err := decodeSettings(text)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	flattenLeaves("", map[string]interface{}(doc), out)
	return out, nil
}

func decodeSettings(text string) (map[string]any, error) {
	doc := map[string]any{}
	if _, err := toml.Decode(text, &doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProjectSettings, err)
	}
	return doc, nil
}

func encodeSettings(doc map[string]any) (string, error) {
	if len(doc) == 0 {
		return "", nil
	}
	var b bytes.Buffer
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("%w: %v", ErrProjectSettings, err)
	}
	text := b.String()
	if _, err := ParseProjectSettings(text); err != nil {
		return "", err
	}
	return text, nil
}

func parseSettingValue(value string) (any, error) {
	var holder map[string]any
	if _, err := toml.Decode("v = "+value, &holder); err == nil {
		return holder["v"], nil
	}
	if strings.ContainsAny(value, "\n\r\x00") {
		return nil, fmt.Errorf("%w: a value can't hold a line break", ErrProjectSettings)
	}
	return value, nil
}

// splitKey splits a dotted key. A models.<glob> or mcp.<server> name can hold dots of
// its own, so for those the key is what's after the last dot.
func splitKey(key string) []string {
	for _, table := range []string{"models.", "mcp."} {
		if rest, ok := strings.CutPrefix(key, table); ok {
			if i := strings.LastIndexByte(rest, '.'); i > 0 {
				return []string{strings.TrimSuffix(table, "."), rest[:i], rest[i+1:]}
			}
		}
	}
	if rest, ok := strings.CutPrefix(key, "sandbox.env.set."); ok && rest != "" {
		return []string{"sandbox", "env", "set", rest}
	}
	return strings.Split(key, ".")
}

func setPath(doc map[string]any, key string, v any) error {
	parts := splitKey(key)
	if slices.Contains(parts, "") {
		return fmt.Errorf("%w: %q is not a key", ErrProjectSettings, key)
	}
	cur := doc
	for _, part := range parts[:len(parts)-1] {
		next, ok := cur[part].(map[string]any)
		if !ok {
			if _, there := cur[part]; there {
				return fmt.Errorf("%w: %s holds a value, not a table", ErrProjectSettings, part)
			}
			next = map[string]any{}
			cur[part] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = v
	return nil
}

func unsetPath(doc map[string]any, parts []string) {
	if len(parts) == 0 {
		return
	}
	if len(parts) == 1 {
		delete(doc, parts[0])
		return
	}
	sub, ok := doc[parts[0]].(map[string]any)
	if !ok {
		return
	}
	unsetPath(sub, parts[1:])
	if len(sub) == 0 {
		delete(doc, parts[0])
	}
}
