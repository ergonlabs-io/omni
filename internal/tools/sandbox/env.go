package sandbox

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/glob"
)

// keptEnv is every variable a command inherits. It is a list of what to keep
// rather than what to drop, because no pattern catches every name a credential
// goes by. The dynamic linker's variables and BASH_ENV go the same way.
var keptEnv = []string{
	"PATH", "USER", "LOGNAME", "SHELL", "TZ",
	"TERM", "COLORTERM", "NO_COLOR", "LANG", "LC_ALL", "LC_CTYPE",
	"PAGER", "MANPAGER", "GIT_PAGER", "GH_PAGER",
	"EDITOR", "VISUAL", "GIT_EDITOR", "GIT_TERMINAL_PROMPT",
}

// keeps reports whether a variable in the caller's environment reaches a command.
// config.RefusedCommandEnv is asked again here, as this is what a setting has to get
// past, and a value shaped like a key says what a name it was inherited under doesn't.
func (s *Sandbox) keeps(k, v string) bool {
	if s.orgDrops(k) || (s.env.OrgRestricts && !s.orgInherits(k)) {
		return false
	}
	if slices.ContainsFunc(s.env.Exclude, func(pattern string) bool { return glob.Match(pattern, k) }) {
		return false
	}
	if slices.Contains(keptEnv, k) {
		return true
	}
	return slices.Contains(s.env.Inherit, k) && config.RefusedCommandEnv(k) == "" && !config.LooksLikeCredential(v)
}

// orgDrops says the organization excludes a variable, which nothing below it can give
// a command back, Set included.
func (s *Sandbox) orgDrops(k string) bool {
	return slices.ContainsFunc(s.env.OrgExclude, func(pattern string) bool { return glob.Match(pattern, k) })
}

// orgInherits says a variable is on the organization's allow-list of what a command
// may inherit, which holds for the sandbox's own list too.
func (s *Sandbox) orgInherits(k string) bool { return slices.Contains(s.env.OrgInherit, k) }

// stripEnv reduces environ to keptEnv and what [sandbox.env] adds, and points what a
// command writes for itself into the session's scratch directory. HOME moves too: the
// real one can't be read, and a program that finds nothing there behaves better than
// one refused at the door. git dies on a config file it may not read.
//
// As in Codex's shell_environment_policy, a variable is inherited, then excluded, then
// set, so set beats exclude. Unlike it, nothing here inherits everything: that would
// rest on a pattern to catch every credential.
func (s *Sandbox) stripEnv(environ []string) []string {
	return s.stripEnvAt(environ, s.scratch, s.omni != nil)
}

// stripEnvAt is stripEnv with scratch standing for the session's: a command with a
// private directory of its own has its home and caches there. With omni, the
// daemon's omni goes first on PATH: see Options.Omni.
func (s *Sandbox) stripEnvAt(environ []string, scratch string, omni bool) []string {
	last := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && s.keeps(k, v) {
			last[k] = v
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.env.Set)) {
		if config.RefusedCommandEnv(k) == "" && !s.orgDrops(k) {
			last[k] = s.env.Set[k]
		}
	}
	if path, ok := last["PATH"]; ok && omni {
		last["PATH"] = config.OmniFirst(path, s.omni.link)
	}
	out := make([]string, 0, len(last)+8)
	for _, k := range slices.Sorted(maps.Keys(last)) {
		out = append(out, k+"="+last[k])
	}
	out = append(out,
		envMarker+"=1",
		"HOME="+filepath.Join(scratch, "home"),
		"TMPDIR="+filepath.Join(scratch, "tmp"),
		"XDG_CACHE_HOME="+filepath.Join(scratch, "cache"),
		"GOCACHE="+filepath.Join(scratch, "cache", "go-build"),
		"npm_config_cache="+filepath.Join(scratch, "cache", "npm"),
		"PIP_CACHE_DIR="+filepath.Join(scratch, "cache", "pip"),
	)
	if s.gitConfig != "" {
		out = append(out, "GIT_CONFIG_GLOBAL="+s.gitConfig)
	}
	return out
}
