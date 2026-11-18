package config

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
)

// excludePatternRe is what [sandbox.env] exclude takes: a variable's name, with * and ?.
var excludePatternRe = regexp.MustCompile(`^[A-Za-z0-9_*?]+$`)

// SandboxEnv is what config says about the environment of a command a native session
// runs. The zero value leaves it to the sandbox's own list. internal/tools/sandbox
// applies it, and refuses again what RefusedCommandEnv refuses.
type SandboxEnv struct {
	// Inherit names variables to keep beyond the sandbox's list. They are names and not
	// patterns, because a pattern can't say what it will catch on another machine.
	Inherit []string
	// Exclude is globs, for variables to drop. It beats Inherit and the sandbox's list.
	Exclude []string
	// Set is variables to give a command, whatever it would have had.
	Set map[string]string
	// OrgExclude are the organization's globs for variables to drop. Unlike Exclude
	// they beat Set too: no layer below the org can give a command one.
	OrgExclude []string
	// OrgInherit, when OrgRestricts is set, are the only names a command inherits, the
	// sandbox's own list included: the organization's allow-list.
	OrgInherit   []string
	OrgRestricts bool
}

// ownedCommandEnv are the variables the sandbox gives every command, which is what
// confines where a command writes. A test in internal/tools/sandbox holds this to what
// stripEnv sets.
var ownedCommandEnv = []string{
	"OMNI_SANDBOX", "HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "npm_config_cache", "PIP_CACHE_DIR", "GIT_CONFIG_GLOBAL",
}

// RefusedCommandEnv says why no setting can give a variable to a command, or nothing if
// one can. This is part of the sandbox's floor, so no key lifts it:
//
//   - A name a credential goes by. It catches the usual names, not all of them, which is
//     why the sandbox's list says what to keep. [Effective.SandboxEnv] adds the names
//     this config knows hold a credential.
//   - What the dynamic linker reads. The environment goes to the sandbox's wrapper, which
//     runs outside the sandbox. A command can set these for what it starts, but nothing
//     may set them for the wrapper.
//   - What a shell runs at startup, for the same reason.
//   - omni's own, which say where a command is and where omni's home is.
func RefusedCommandEnv(name string) string {
	upper := strings.ToUpper(name)
	switch {
	case credentialName(upper):
		return "it is a name credentials go by, and no setting gives a command a credential"
	case strings.HasPrefix(upper, "LD_"), strings.HasPrefix(upper, "DYLD_"), upper == "GLIBC_TUNABLES":
		return "it changes how programs load, and reaches the sandbox's wrapper too"
	case upper == "BASH_ENV", upper == "ENV":
		return "it runs code when a shell starts"
	case strings.HasPrefix(upper, "OMNI_"), ownedEnv(name):
		return "omni sets it for every command"
	}
	return ""
}

// ownedEnv reports whether the sandbox sets a variable itself.
func ownedEnv(name string) bool {
	return slices.ContainsFunc(ownedCommandEnv, func(owned string) bool { return strings.EqualFold(owned, name) })
}

// credentialName reports whether an upper-case name is one credentials go by. AUTH has
// to be a whole word of the name, or GIT_AUTHOR_NAME would be one.
func credentialName(upper string) bool {
	for _, word := range []string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL"} {
		if strings.Contains(upper, word) {
			return true
		}
	}
	return slices.Contains(strings.Split(upper, "_"), "AUTH")
}

// LooksLikeCredential reports whether a value has the shape of a key, which says so
// when a variable's name doesn't.
func LooksLikeCredential(s string) bool { return looksLikeCredential(s) }

// applySandbox overlays [sandbox.env] onto e. A list replaces a lower layer's, and set
// adds to it, a name at a time. Anything refused is reported and left out, with the
// rest kept: what's left out is only a variable a command doesn't get.
func applySandbox(e *Effective, r rawSandbox, loc locator, issues *[]Issue) {
	refuse := func(path, message string, level Level) {
		*issues = append(*issues, Issue{Path: path, Message: message, Source: loc(path), Level: level})
	}
	const shaped = "looks like a credential (API key or bearer token), and never goes in config"
	name := func(path, item string) bool {
		switch {
		case looksLikeCredential(item):
			refuse(path, shaped, LevelFatal)
		case !envNameRe.MatchString(item):
			refuse(path, fmt.Sprintf("%q is not a variable's name", item), LevelError)
		case RefusedCommandEnv(item) != "":
			refuse(path, fmt.Sprintf("%s can't be given to a command: %s", item, RefusedCommandEnv(item)), LevelError)
		default:
			return true
		}
		return false
	}
	if r.Network != nil {
		e.SandboxNetwork = Value[bool]{*r.Network, loc("sandbox.network")}
	}
	if r.External != nil {
		e.SandboxExternal = Value[bool]{*r.External, loc(sandboxExternalKey)}
	}
	if r.Env.Inherit != nil {
		const path = "sandbox.env.inherit"
		kept := slices.DeleteFunc(slices.Clone(r.Env.Inherit), func(item string) bool { return !name(path, item) })
		e.SandboxInherit = Value[[]string]{kept, loc(path)}
	}
	if r.Env.Exclude != nil {
		const path = "sandbox.env.exclude"
		kept := slices.DeleteFunc(slices.Clone(r.Env.Exclude), func(item string) bool {
			switch {
			case looksLikeCredential(item):
				refuse(path, shaped, LevelFatal)
			case !excludePatternRe.MatchString(item):
				refuse(path, fmt.Sprintf("%q is not a variable's name, or a pattern with * and ?", item), LevelError)
			case ownedEnv(item):
				refuse(path, fmt.Sprintf("%s can't be dropped: omni sets it for every command", item), LevelError)
			default:
				return false
			}
			return true
		})
		e.SandboxExclude = Value[[]string]{kept, loc(path)}
	}
	if len(r.Env.Set) > 0 {
		merged := maps.Clone(e.SandboxSet)
		for _, item := range slices.Sorted(maps.Keys(r.Env.Set)) {
			path, v := "sandbox.env.set."+item, r.Env.Set[item]
			if looksLikeCredential(item) {
				path = "sandbox.env.set"
			}
			if !name(path, item) {
				continue
			}
			if strings.ContainsRune(v, 0) {
				refuse(path, "a variable can't hold a NUL byte", LevelError)
				continue
			}
			merged[item] = Value[string]{v, loc(path)}
		}
		e.SandboxSet = merged
	}
}

// credentialNames are the variables config knows hold a credential, whatever they're
// called: what a backend or the credentials file names, and the providers' own.
func (e *Effective) credentialNames() []string {
	names := append(e.creds.Names(), "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY")
	for _, b := range e.Backends.V {
		if b.APIKeyEnv != "" {
			names = append(names, b.APIKeyEnv)
		}
	}
	return names
}

// holdsCredential reports whether a variable is one config knows as a credential, or
// its value is what one of those holds, which a key copied to another name would be.
func (e *Effective) holdsCredential(name, value string) bool {
	for _, known := range e.credentialNames() {
		if strings.EqualFold(known, name) {
			return true
		}
		if secret, _, ok := e.SecretFor(known); ok && secret == value {
			return true
		}
	}
	return false
}

// SandboxEnv resolves [sandbox.env] as it stands for a command starting now, leaving
// out what checkSandboxEnv reports.
func (e *Effective) SandboxEnv() SandboxEnv {
	out := SandboxEnv{Exclude: slices.Clone(e.SandboxExclude.V)}
	for _, name := range e.SandboxInherit.V {
		if !e.holdsCredential(name, os.Getenv(name)) {
			out.Inherit = append(out.Inherit, name)
		}
	}
	for name, v := range e.SandboxSet {
		if e.holdsCredential(name, v.V) {
			continue
		}
		if out.Set == nil {
			out.Set = map[string]string{}
		}
		out.Set[name] = v.V
	}
	if p := e.org.Policy; p != nil {
		out.OrgExclude = slices.Clone(p.Require["sandbox.env.exclude"])
		if p.Restricts("sandbox.env.inherit") {
			out.OrgInherit, out.OrgRestricts = slices.Clone(p.Allow["sandbox.env.inherit"]), true
		}
	}
	return out
}

// checkSandboxEnv reports a variable that a backend or the credentials file shows to
// be a credential, which applySandbox couldn't know of when it read the name.
func checkSandboxEnv(e *Effective) {
	report := func(path, source string) {
		e.checkIssues = append(e.checkIssues, Issue{
			Path:    path,
			Message: "this is a credential omni knows of, and no setting gives a command a credential, so it is left out",
			Source:  source,
			Level:   LevelError,
		})
	}
	for _, name := range e.SandboxInherit.V {
		if e.holdsCredential(name, os.Getenv(name)) {
			report("sandbox.env.inherit", e.SandboxInherit.Source)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(e.SandboxSet)) {
		if e.holdsCredential(name, e.SandboxSet[name].V) {
			report("sandbox.env.set."+name, e.SandboxSet[name].Source)
		}
	}
}
