package config

import (
	"errors"
	"fmt"
	"os"
)

// loadProjectConfig reads and filters ./.omni.conf, the per-project,
// repo-local config layer. This is the SECURITY-CRITICAL boundary in this
// package: a repo you `cd` into and did not write is untrusted input, and
// must not be able to change omni's binary, upstream, redaction, recording,
// traffic scope, or proxy bind address. Only mode, route, read_only and policy
// are honored; every other key found in the file is dropped and reported as a
// LevelWarning Issue (not an error — a stray key here is a mistake, not a
// reason to fail the launch).
//
// [[route]] is honored here only in its rename form. A rule naming a
// backend is rejected outright — see assignProjectRoutes.
//
// Unlike loadGlobal/loadAgentFile, this does not decode into a typed
// struct first and then check keys — it walks the untyped document and
// only ever assigns a field for a key it has explicitly allowed. That
// ordering is deliberate: it means a field this package does not yet know
// about (or one added to rawAgent for other layers) can never leak into a
// project config's effect just because a struct tag matched.
func loadProjectConfig(path string) (rawAgent, *fileLoad, error) {
	fl, err := readFile(path)
	if err != nil {
		return rawAgent{}, nil, err
	}
	generic, err := decodeGeneric(fl)
	if err != nil {
		return rawAgent{}, fl, err
	}
	leaves := map[string]interface{}{}
	flattenLeaves("", generic, leaves)

	var out rawAgent
	for _, p := range sortedLeaves(leaves) {
		v := leaves[p]
		if !projectAllowedPath(p) {
			fl.issues = append(fl.issues, Issue{
				Path: p,
				Message: fmt.Sprintf(
					"%q is not permitted in project config (./.omni.conf may only set mode, route, read_only and policy) — ignored",
					p,
				),
				Source: fl.src(p),
				Level:  LevelWarning,
			})
			continue
		}
		if iss := assignProjectLeaf(&out, p, v, fl.src(p)); iss != nil {
			fl.issues = append(fl.issues, *iss)
		}
	}
	return out, fl, nil
}

// assignProjectLeaf sets the one field on dst that path names, after
// projectAllowedPath has already confirmed path is on the allowlist. It
// type-checks the untyped TOML value on the way, since nothing has decoded
// this file into a typed struct.
func assignProjectLeaf(dst *rawAgent, path string, v interface{}, source string) *Issue {
	switch path {
	case "mode":
		s, ok := v.(string)
		if !ok {
			iss := typeIssue(path, "string", v, source)
			return &iss
		}
		dst.Mode = &s
		return nil

	case "route":
		return assignProjectRoutes(dst, path, v, source)

	case "read_only", "policy":
		// Nothing to merge: LoadProjectReadOnly and LoadProjectPolicy read these for
		// the session that needs them. This only reports a bad value to `omni config
		// check`.
		if _, ok := stringList(v); !ok {
			iss := typeIssue(path, "array of strings", v, source)
			return &iss
		}
		return nil

	default:
		// Unreachable: caller only invokes this after projectAllowedPath(path).
		return nil
	}
}

// maxProjectFile bounds what a project list loader will read. The file is the
// repo's to choose, and the reader is a daemon that everything else waits on.
const maxProjectFile = 1 << 20

// LoadProjectReadOnly returns the read_only list of the .omni.conf in dir, as
// written, or nil if there is none. Each entry names a path under dir that a
// session must not write, and the caller has to check that: nothing here makes
// an entry safe.
//
// Failing to read the list is an error rather than an empty list, because the
// repo's owner asked for less access and the caller can't tell what they asked
// for. Only this one key is ever looked at, so the rest of the file, whatever
// it holds, has no effect.
func LoadProjectReadOnly(dir string) ([]string, error) {
	return loadProjectList(dir, "read_only")
}

// LoadProjectPolicy returns the policy rules of the .omni.conf in dir, as written,
// or nil if there are none. They can only narrow what other layers allow, which the
// policy package guarantees, and failing to read them is an error for the reason it
// is above.
func LoadProjectPolicy(dir string) ([]string, error) {
	return loadProjectList(dir, "policy")
}

// loadProjectList reads one list out of the .omni.conf in dir.
func loadProjectList(dir, key string) ([]string, error) {
	path := ProjectConfigPath(dir)
	// Only the file being absent means no list. A link to nothing is one that can't
	// be read, and a checkout can hold a link that only resolves in another.
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	// The sandbox holds this path with a directory while a command runs on Linux.
	if fi.IsDir() {
		return nil, nil
	}
	// A FIFO or a device would block the read, or never end it.
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Size() > maxProjectFile {
		return nil, fmt.Errorf("%s is over %d bytes", path, maxProjectFile)
	}
	fl, err := readFile(path)
	if err != nil {
		return nil, err
	}
	generic, err := decodeGeneric(fl)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	v, present := generic[key]
	if !present {
		return nil, nil
	}
	list, ok := stringList(v)
	if !ok {
		return nil, fmt.Errorf("%s: %s must be an array of strings", path, key)
	}
	return list, nil
}

// stringList converts a TOML array of strings as decodeGeneric hands it back.
func stringList(v interface{}) ([]string, bool) {
	elems, ok := v.([]interface{})
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(elems))
	for _, el := range elems {
		s, ok := el.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// assignProjectRoutes accepts a project config's [[route]] list, but only
// the rules that rename a model within the agent's own provider.
//
// A rule carrying `backend` is refused. Renaming a model is a local
// preference a repository can reasonably express; choosing which third
// party receives your prompts, and bills you for them, is not — and the
// backend it named would be one the *user* declared globally, which makes
// the escalation quiet rather than obvious. See loadProjectConfig.
func assignProjectRoutes(dst *rawAgent, path string, v interface{}, source string) *Issue {
	elems, ok := routeElements(v)
	if !ok {
		iss := typeIssue(path, "array of tables", v, source)
		return &iss
	}
	for _, el := range elems {
		if b, present := el["backend"]; present {
			return &Issue{
				Path: path,
				Message: fmt.Sprintf(
					"project config may not route to a backend (%v) — ./.omni.conf can rename a "+
						"model but not change its destination; move this to ~/.omni/omni.conf if you meant it",
					b,
				),
				Source: source,
				Level:  LevelError,
			}
		}
	}
	for _, el := range elems {
		var r rawRoute
		if m, ok := el["match"].(string); ok {
			r.Match = &m
		}
		if m, ok := el["model"].(string); ok {
			r.Model = &m
		}
		dst.Route = append(dst.Route, r)
	}
	return nil
}

// routeElements normalizes the shapes BurntSushi/toml can hand back for an
// array of tables.
func routeElements(v interface{}) ([]map[string]interface{}, bool) {
	switch t := v.(type) {
	case []map[string]interface{}:
		return t, true
	case []interface{}:
		out := make([]map[string]interface{}, 0, len(t))
		for _, el := range t {
			m, ok := el.(map[string]interface{})
			if !ok {
				return nil, false
			}
			out = append(out, m)
		}
		return out, true
	default:
		return nil, false
	}
}
