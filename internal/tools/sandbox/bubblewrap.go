package sandbox

import (
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
)

//go:embed profiles/bubblewrap.args
var bubblewrapBase string

// seccompFD is where the filter lands: the first of Command.ExtraFiles.
const seccompFD = 3

type bubblewrap struct {
	path string
	arch string
}

func newBubblewrap() (backend, error) {
	path, err := exec.LookPath("bwrap")
	if err != nil {
		return nil, fmt.Errorf("%w: bubblewrap is not installed.\n%s", ErrUnavailable, remedy("linux"))
	}
	return bubblewrap{path: path, arch: runtime.GOARCH}, nil
}

func (bubblewrap) systemRoots() []string {
	return []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/etc", "/opt", "/nix", "/proc", "/dev"}
}

func (b bubblewrap) wrap(s *Sandbox, p *plan, argv []string, dir string) ([]string, []*os.File, error) {
	args, held := bubblewrapArgs(p, dir, s.placeholder)
	p.cleanup = func() {
		for _, path := range held {
			s.release(path)
		}
	}
	filter, err := seccompFile(b.arch, p.network)
	if err != nil {
		p.cleanup()
		return nil, nil, err
	}
	out := append([]string{b.path}, args...)
	out = append(out, "--seccomp", fmt.Sprint(seccompFD), "--")
	return append(out, argv...), []*os.File{filter}, nil
}

// A mount at a path, and which of several at the same path wins: the highest.
const (
	rankAnchor = iota
	rankFolder // says read-only or not, which an anchor doesn't
	rankUnlock
	rankLock
)

type mount struct {
	flag, path string
	rank       int
}

// planMounts lists the mounts over the session's folders, deepest last, since
// a mount covers what is under it. A directory that holds a mount can still be
// renamed, which would carry a lock away from its path, while a mountpoint
// itself can't be. So each anchor gets a bind of its own.
func planMounts(p *plan, rw []string, hold func(lockedName) bool) (mounts []mount, held []string) {
	for _, f := range p.folders {
		switch {
		case f.path == "/" || !exists(f.path):
			// Nothing to mount, and nothing to protect yet.
		case f.write:
			mounts = append(mounts, mount{"--bind", f.path, rankFolder})
		default:
			mounts = append(mounts, mount{"--ro-bind", f.path, rankFolder})
		}
	}
	for _, path := range p.anchors {
		if info, err := os.Lstat(path); err == nil && info.IsDir() && withinAny(rw, path) {
			mounts = append(mounts, mount{"--bind", path, rankAnchor})
		}
	}
	for _, path := range p.unlocked {
		if exists(path) && withinAny(rw, path) {
			mounts = append(mounts, mount{"--bind", path, rankUnlock})
		}
	}
	kinds := map[string]bool{}
	for _, l := range p.lockNames {
		kinds[l.name] = l.dir
	}
	for _, path := range p.locked {
		if !withinAny(rw, path) {
			continue
		}
		if !exists(path) {
			dir, known := kinds[path]
			// git would read an empty commondir, so those aren't invented.
			if !known || (strings.Contains(path, "/.git/") && !dir) || !hold(lockedName{path, dir}) {
				continue
			}
			held = append(held, path)
		}
		mounts = append(mounts, mount{"--ro-bind", path, rankLock})
	}
	slices.SortStableFunc(mounts, func(a, b mount) int {
		return cmp.Or(cmp.Compare(len(a.path), len(b.path)), cmp.Compare(a.rank, b.rank))
	})
	// The strongest at each path is the one to keep.
	var kept []mount
	for i, m := range mounts {
		if i+1 == len(mounts) || mounts[i+1].path != m.path {
			kept = append(kept, m)
		}
	}
	return kept, held
}

// bubblewrapArgs builds the arguments. Order is the policy: a later mount covers
// an earlier one, so the deepest folder comes last and the floor after that.
// hold is asked to put something at a locked path that doesn't exist; the paths
// it held are returned.
func bubblewrapArgs(p *plan, dir string, hold func(lockedName) bool) ([]string, []string) {
	var base []string
	for _, line := range strings.Split(bubblewrapBase, "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			base = append(base, strings.Fields(line)...)
		}
	}
	full := slices.ContainsFunc(p.folders, func(a access) bool { return a.path == "/" })
	if full {
		// The whole machine replaces the short list of the system's own trees.
		i := slices.Index(base, "--ro-bind")
		base = slices.Concat(base[:i], []string{"--bind", "/", "/", "--proc", "/proc", "--dev", "/dev"})
	}
	args := base
	if !p.network {
		args = append(args, "--unshare-net")
	} else if !full {
		args = append(args, "--ro-bind-try", "/run/systemd/resolve", "/run/systemd/resolve")
	}

	for _, path := range p.read {
		args = append(args, "--ro-bind-try", path, path)
	}
	args = append(args, "--bind", p.scratch, p.scratch)

	rw := []string{p.scratch}
	if full {
		rw = append(rw, "/")
	}
	for _, f := range p.folders {
		if f.write && f.path != "/" && exists(f.path) {
			rw = append(rw, f.path)
		}
	}
	mounts, held := planMounts(p, rw, hold)
	for _, m := range mounts {
		args = append(args, m.flag, m.path, m.path)
	}
	for _, path := range p.hidden {
		if !withinAny(p.reachable(), path) {
			continue
		}
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if !withinAny(rw, path) || !hold(lockedName{path, true}) {
				continue
			}
			held = append(held, path)
			args = append(args, "--tmpfs", path, "--remount-ro", path)
		case err != nil:
			continue
		case info.IsDir():
			args = append(args, "--tmpfs", path, "--remount-ro", path)
		case info.Mode().IsRegular():
			args = append(args, "--ro-bind", "/dev/null", path)
		}
	}
	return append(args, "--chdir", dir), held
}
