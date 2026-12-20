package mcp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	folderAccess "github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// StdioAuth is what a session can ask of the secrets people have bound to stdio
// servers. It hands values over, because a stdio server runs in the sandbox and has
// to be given them, but only for a command that is exactly what was bound.
type StdioAuth interface {
	Env(auth.Command) []auth.EnvSecret
}

// secretsFor is what a stdio server gets, if anything. A server with secrets bound to
// it starts only when the session can't change the program it runs: a session that
// could would only have to rewrite it to read them.
func (m *Servers) secretsFor(s Server) ([]auth.EnvSecret, error) {
	launch := s.Launch()
	bound, ok := m.opts.Auth.(StdioAuth)
	if launch == nil || !ok || m.opts.Project == "" {
		return nil, nil
	}
	secrets := bound.Env(auth.Command{Project: m.opts.Project, Argv: launch, Dir: s.LaunchDir()})
	if len(secrets) == 0 {
		return nil, nil
	}
	if err := m.cantRewrite(s); err != nil {
		return nil, err
	}
	if m.opts.Secrets != nil {
		for _, e := range secrets {
			m.opts.Secrets.Add(e.Value.Reveal())
		}
	}
	return secrets, nil
}

// cantRewrite refuses a server with secrets whose program the session could change.
// It is asked before the approval, so nobody is asked about a start that won't
// happen, and again after it, as a person can take a while to answer and the
// session's background commands go on meanwhile.
func (m *Servers) cantRewrite(s Server) error {
	var folders []event.Folder
	if m.opts.Folders != nil {
		folders = m.opts.Folders()
	}
	if why := rewritable(s, folders); why != "" {
		return refused("%s has a secret bound to it, and %s, so it isn't started: the session could change what it runs, and read the secret. Install it somewhere the session can't write", s.Name, why)
	}
	return nil
}

// secretNote is what an approval adds for a server with secrets: their names, never
// their values.
func (m *Servers) secretNote(secrets []auth.EnvSecret) string {
	if len(secrets) == 0 {
		return ""
	}
	names := make([]string, len(secrets))
	for i, e := range secrets {
		names[i] = e.Name
	}
	note := " omni will give it the secret you bound to this command as " + strings.Join(names, ", ") +
		". It runs beside the session's commands, so anything they could change of what it loads could read that."
	if m.opts.Tainted == nil || m.opts.Tainted() {
		note += " This session has taken in outside content."
	}
	return note
}

// rewritable says how a session could replace what a server runs, or "" if it found
// no way: the program, wherever PATH finds it and wherever a link leads, a directory
// on PATH before it, where it starts, and any argument that names a file, all have
// to be somewhere the session can't write. Where it starts matters because npx looks
// for a package there first, and Python imports from it. Its home and caches are its
// own: see connectStdio.
func rewritable(s Server, folders []event.Folder) string {
	writable := func(path string) bool { return passesThrough(path, folders) }
	start := s.Dir
	if start == "" {
		// Nothing a session does can write there: a server can't escalate to full,
		// one with a secret doesn't start under sandbox.external, and under
		// bubblewrap the root is the server's own.
		start = tools.NeutralDir
	} else if writable(start) {
		return "it starts in " + start + ", a folder the session can write"
	}
	program := s.Command
	if strings.Contains(program, "/") {
		if !filepath.IsAbs(program) {
			return "its program is a path relative to the session's folder"
		}
		if writable(program) {
			return "its program is in a folder the session can write"
		}
	} else {
		found := false
		for _, dir := range filepath.SplitList(serverPATH()) {
			if dir == "" || !filepath.IsAbs(dir) {
				return "PATH has a relative directory in it"
			}
			if writable(dir) {
				return "PATH has a folder the session can write before its program"
			}
			candidate := filepath.Join(dir, program)
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				if writable(candidate) {
					return "its program is in a folder the session can write"
				}
				found = true
				break
			}
		}
		if !found {
			return "its program isn't on PATH"
		}
	}
	for _, arg := range s.Args {
		for _, word := range []string{arg, after(arg, "=")} {
			if word == "" {
				continue
			}
			path := word
			if !filepath.IsAbs(path) {
				path = filepath.Join(start, path)
			}
			_, err := os.Lstat(path)
			exists := err == nil || !errors.Is(err, fs.ErrNotExist)
			if (exists || strings.Contains(word, "/")) && writable(path) {
				return "it runs " + shellLine([]string{word}) + ", which is in a folder the session can write"
			}
		}
	}
	return ""
}

// passesThrough says whether finding path goes by anywhere the session can write: a
// link anywhere on the way that the session could point somewhere else, or the place
// it ends up. It follows links a name at a time, as the kernel does, because a link
// out of a folder and back again resolves to somewhere harmless while the session can
// still change where it goes.
func passesThrough(path string, folders []event.Folder) bool {
	split := func(p string) []string {
		return strings.FieldsFunc(p, func(r rune) bool { return r == filepath.Separator })
	}
	resolved := string(filepath.Separator)
	parts := split(filepath.Clean(path))
	for links := 0; len(parts) > 0; {
		next := filepath.Join(resolved, parts[0])
		parts = parts[1:]
		if writableIn(folders, next) {
			return true
		}
		target, err := os.Readlink(next)
		if err != nil {
			resolved = next
			continue
		}
		if links++; links > 40 {
			return true
		}
		if filepath.IsAbs(target) {
			resolved = string(filepath.Separator)
		}
		parts = append(split(target), parts...)
	}
	return false
}

// writableIn says whether the session can write a path.
func writableIn(folders []event.Folder, path string) bool {
	access, ok := folderAccess.Access(folders, filepath.Clean(path))
	return ok && access == event.AccessRW
}

// after is what follows the first sep in s, or "".
func after(s, sep string) string {
	_, rest, _ := strings.Cut(s, sep)
	return rest
}
