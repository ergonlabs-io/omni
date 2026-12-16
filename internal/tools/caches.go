package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/ergonlabs-io/omni/internal/project"
)

// Reading a toolchain or a dependency doesn't taint: their caches count as the
// project's, for reading and searching only. An edit
// there still taints, and so does anything a link inside a cache leads to elsewhere,
// as every answer here is about where a path leads.

// dependencyDirs are the folders a project keeps its dependencies in. One counts
// wherever it sits under a folder the session was given.
var dependencyDirs = []string{"node_modules", "vendor", ".venv", "venv", "__pypackages__", "bower_components", "site-packages", "dist-packages"}

var (
	cachesOnce sync.Once
	caches     []string
)

// Caches are where toolchains keep what they downloaded or ship, canonical, found from
// each tool's own settings, as the daemon's environment has them, and its defaults
// where it has none, once for the daemon's life. A place that can't be resolved isn't
// one: what is in it taints. It is a variable for tests.
var Caches = func() []string {
	cachesOnce.Do(func() { caches = findCaches(os.Getenv, runtime.GOOS) })
	return caches
}

func findCaches(getenv func(string) string, goos string) []string {
	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	at := func(parts ...string) string {
		if home == "" {
			return ""
		}
		return filepath.Join(append([]string{home}, parts...)...)
	}
	env := func(name, fallback string) string {
		if v := getenv(name); v != "" && filepath.IsAbs(v) {
			return v
		}
		return fallback
	}
	xdg := func(name string, parts ...string) string {
		if v := getenv(name); v != "" && filepath.IsAbs(v) {
			return v
		}
		return at(parts...)
	}
	cache := xdg("XDG_CACHE_HOME", ".cache")
	data := xdg("XDG_DATA_HOME", ".local", "share")
	join := func(dir string, parts ...string) string {
		if dir == "" {
			return ""
		}
		return filepath.Join(append([]string{dir}, parts...)...)
	}

	var places []string
	// Go: GOROOT is where the go command on PATH lives, as go itself finds it.
	places = append(places, env("GOROOT", goRoot()))
	gopath := at("go")
	if v := getenv("GOPATH"); v != "" {
		gopath = filepath.SplitList(v)[0]
	}
	places = append(places, env("GOMODCACHE", join(gopath, "pkg", "mod")))
	// npm, pnpm and yarn.
	places = append(places,
		env("npm_config_cache", env("NPM_CONFIG_CACHE", at(".npm"))),
		env("npm_config_store_dir", join(data, "pnpm", "store")),
		env("YARN_CACHE_FOLDER", join(cache, "yarn")),
		at(".yarn", "berry", "cache"))
	// pip and uv.
	places = append(places,
		env("PIP_CACHE_DIR", join(cache, "pip")),
		env("UV_CACHE_DIR", join(cache, "uv")))
	if goos == "darwin" {
		places = append(places,
			at("Library", "pnpm", "store"),
			at("Library", "Caches", "Yarn"),
			at("Library", "Caches", "pip"))
	}
	// site-packages: the user's own, and those of the python3 on PATH.
	var globs []string
	if home != "" {
		globs = append(globs, at(".local", "lib", "python3*", "site-packages"), at("Library", "Python", "*", "lib", "python", "site-packages"))
	}
	if prefix := pythonPrefix(); prefix != "" {
		globs = append(globs, filepath.Join(prefix, "lib", "python3*", "site-packages"))
	}
	for _, g := range globs {
		found, _ := filepath.Glob(g)
		places = append(places, found...)
	}

	places = append(places, systemTrees(goos)...)

	var out []string
	for _, p := range places {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		real, err := project.Canonical(p)
		if err != nil {
			continue
		}
		// A cache at the top of the disk or the home would be everything.
		if real == string(filepath.Separator) || (home != "" && real == canonicalOr(home)) {
			continue
		}
		if !slices.Contains(out, real) {
			out = append(out, real)
		}
	}
	return out
}

// systemTreesFor are where a system installs its own software and tools, each a tree
// only the administrator can write: macOS seals most of them, and Linux's packages
// own the rest. Reading one doesn't taint, as a toolchain's cache doesn't. /usr/local,
// /opt and Homebrew's prefix aren't here: a person can write them, and so can any
// command they let run with full access, a package manager's download included.
var systemTreesFor = map[string][]string{
	"darwin": {
		"/System", "/bin", "/sbin",
		"/usr/bin", "/usr/sbin", "/usr/lib", "/usr/libexec", "/usr/share", "/usr/include", "/usr/standalone",
		"/Library/Developer/CommandLineTools", "/Library/Apple",
		"/Applications/Xcode.app/Contents/Developer",
	},
	"linux": {
		"/bin", "/sbin", "/lib", "/lib64",
		"/usr/bin", "/usr/sbin", "/usr/lib", "/usr/lib64", "/usr/libexec", "/usr/share", "/usr/include",
	},
}

// systemTrees are the system's trees on this machine that are what they say: owned
// by root, and writable by nobody else, at the top. One that isn't, such as an Xcode
// a person dragged in, isn't one.
func systemTrees(goos string) []string {
	var out []string
	for _, t := range systemTreesFor[goos] {
		if rootOnly(t) {
			out = append(out, t)
		}
	}
	return out
}

// rootOnly says a folder, as a link leads, is root's, and that neither its group nor
// anyone else can write it. Where omni itself runs as root, as in a container, root's
// folders are the session's own, so none counts. A variable for tests.
var rootOnly = func(path string) bool {
	if os.Geteuid() == 0 {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		return false
	}
	uid, ok := ownerOf(info)
	return ok && uid == 0
}

func canonicalOr(path string) string {
	if real, err := project.Canonical(path); err == nil {
		return real
	}
	return path
}

// goRoot is the root of the go command's own tree: bin/go under it.
func goRoot() string {
	return toolPrefix("go", "src")
}

// pythonPrefix is the prefix of the python3 on PATH: bin/python3 under it.
func pythonPrefix() string {
	return toolPrefix("python3", "lib")
}

// toolPrefix is the directory above the bin a program on PATH really lives in, if it
// has the directory a real install would.
func toolPrefix(name, has string) string {
	bin, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return ""
	}
	prefix := filepath.Dir(filepath.Dir(real))
	if info, err := os.Stat(filepath.Join(prefix, has)); err != nil || !info.IsDir() {
		return ""
	}
	return prefix
}

// InCache reports whether a canonical path is in one of caches.
func InCache(caches []string, real string) bool {
	return slices.ContainsFunc(caches, func(c string) bool { return within(c, real) })
}

// InDependencies reports whether a canonical path is a dependency folder of one of
// folders, which are canonical, or in one: below it, with one of dependencyDirs on the
// way, so that a search can start at one.
func InDependencies(folders []string, real string) bool {
	for _, f := range folders {
		if !within(f, real) || f == real {
			continue
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(real, f), string(filepath.Separator))
		parts := strings.Split(rel, string(filepath.Separator))
		if slices.ContainsFunc(parts, func(p string) bool { return slices.Contains(dependencyDirs, p) }) {
			return true
		}
	}
	return false
}
