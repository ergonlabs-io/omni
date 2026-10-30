package sandbox

import (
	"path/filepath"
	"slices"
	"strings"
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

// stripEnv reduces environ to keptEnv, and points what a command writes for
// itself into the session's scratch directory. HOME moves too: the real one
// can't be read, and a program that finds nothing there behaves better than one
// refused at the door. git dies on a config file it may not read.
func (s *Sandbox) stripEnv(environ []string) []string {
	last := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && slices.Contains(keptEnv, k) {
			last[k] = v
		}
	}
	out := make([]string, 0, len(last)+8)
	for _, k := range keptEnv {
		if v, ok := last[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	out = append(out,
		envMarker+"=1",
		"HOME="+filepath.Join(s.scratch, "home"),
		"TMPDIR="+filepath.Join(s.scratch, "tmp"),
		"XDG_CACHE_HOME="+filepath.Join(s.scratch, "cache"),
		"GOCACHE="+filepath.Join(s.scratch, "cache", "go-build"),
		"npm_config_cache="+filepath.Join(s.scratch, "cache", "npm"),
		"PIP_CACHE_DIR="+filepath.Join(s.scratch, "cache", "pip"),
	)
	if s.gitConfig != "" {
		out = append(out, "GIT_CONFIG_GLOBAL="+s.gitConfig)
	}
	return out
}
