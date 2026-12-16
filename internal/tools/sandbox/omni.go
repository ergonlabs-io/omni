package sandbox

import (
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/project"
)

// omniBinary is the daemon's omni as a sandbox was given it: a link alone in a
// folder the daemon made, and the binary it led to when the sandbox was made.
type omniBinary struct {
	link, dir string // the link, and its folder, canonical
	real      string // the binary, as it was resolved then
	file      os.FileInfo
}

// pinOmni resolves the link once. Nothing later follows it again: a session that
// could swap the binary for a link to somewhere else would choose what its commands
// can read. It is nil when the link doesn't lead to a regular file named omni.
func pinOmni(link string) *omniBinary {
	if !filepath.IsAbs(link) || filepath.Base(link) != "omni" {
		return nil
	}
	dir, err := project.Canonical(filepath.Dir(link))
	if err != nil {
		return nil
	}
	real, err := filepath.EvalSymlinks(link)
	if err != nil {
		return nil
	}
	fi, err := os.Lstat(real)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	return &omniBinary{link: filepath.Join(dir, "omni"), dir: dir, real: real, file: fi}
}

// omniFor is what commands may read for the daemon's omni to run: the link's
// folder and the binary, and nothing beside it. It is nil, and PATH is left as it
// came, when either is somewhere the command could write (a session on the folder
// omni was built in, say), as a program put there would come first on PATH, and a
// binary swapped for a link would pick what is read; and when the binary is no
// longer the one pinned.
func (p *plan) omniFor(o *omniBinary) []string {
	if o == nil {
		return nil
	}
	fi, err := os.Lstat(o.real)
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, o.file) {
		return nil
	}
	for _, path := range []string{o.dir, o.real} {
		if within(p.scratch, path) || within(path, p.scratch) {
			return nil
		}
		for _, f := range p.folders {
			if f.write && (within(f.path, path) || within(path, f.path)) {
				return nil
			}
		}
	}
	return []string{o.dir, o.real}
}
