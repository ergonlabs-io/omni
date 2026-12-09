package sandbox

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/tools/gitconfig"
)

// configSnap is a git config file a command under a git_write_grant can write, as
// it was before the command.
type configSnap struct {
	path   string
	data   []byte
	exists bool
	known  bool // data is all of it, from a regular file, or there was none
	mode   fs.FileMode
}

// configWatch is what a command under a git_write_grant could leave in git's
// config: the config files of the repositories found before it, as they were, and
// the read-write folders, to look in again for repositories it made.
type configWatch struct {
	roots    []string
	snaps    map[string]configSnap
	walkFull bool // the look before the command got through every folder
}

// watchConfigs reads, before a command, the config files a git_write_grant opens:
// those of every repository found, and of their worktrees and submodules.
func (p *plan) watchConfigs() *configWatch {
	w := &configWatch{roots: slices.Clone(p.repoRoots), snaps: map[string]configSnap{}, walkFull: p.walkFull}
	for _, path := range configFiles(p.gitDirs, p.gitKids) {
		w.snaps[path] = snapConfig(path)
	}
	return w
}

// configFiles lists config and config.worktree in each git directory.
func configFiles(gitDirs, kids []string) []string {
	var files []string
	for _, git := range gitDirs {
		if info, err := os.Lstat(git); err != nil || !info.IsDir() {
			// A pointer: what it leads to is a child found here, or out of reach.
			continue
		}
		for _, name := range gitConfigNames {
			files = append(files, filepath.Join(git, name))
		}
	}
	for _, kid := range kids {
		for _, name := range gitConfigNames {
			files = append(files, filepath.Join(kid, name))
		}
	}
	slices.Sort(files)
	return slices.Compact(files)
}

func snapConfig(path string) configSnap {
	s := configSnap{path: path, mode: 0o644}
	info, err := os.Lstat(path)
	if err != nil {
		s.known = os.IsNotExist(err)
		return s
	}
	s.exists = true
	if !info.Mode().IsRegular() {
		return s
	}
	s.mode = info.Mode().Perm()
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return s
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxGitFile+1))
	if err != nil || len(data) > maxGitFile {
		return s
	}
	s.data, s.known = data, true
	return s
}

// undo checks each config file after a command and puts back any setting that
// makes git run or read something which the command added or changed. It returns
// what it did, in words for the session, and in stuck what it couldn't put back
// or check, in words for the person, since the session is the party a command
// setting one may be working for. A folder the command made read-only to keep a
// setting is made writable for as long as it takes: see asOwner.
//
// A repository the command made, git init x say, wasn't there to be read before,
// so the read-write folders are looked through again, the way lockRepos looks
// before every command: shallowest first, up to repoScanDirs directories a folder,
// into dot-directories, vendor and node_modules. Its config had nothing before, so
// every listed setting in it goes. That costs a command under the grant a second
// walk, as much as the first, and no more: it goes as deep as the locks do, since a
// repository past that is one the next command can't lock either. A command that
// makes more directories than that can put one past it, and is told so.
func (w *configWatch) undo() (notes, stuck []string) {
	paths := slices.Collect(maps.Keys(w.snaps))
	full := true
	for _, root := range w.roots {
		gits, done := walkGitDirs(root, repoScanDirs)
		full = full && done
		var kids []string
		for _, git := range gits {
			kids = append(kids, gitChildren(git)...)
		}
		paths = append(paths, configFiles(gits, kids)...)
	}
	slices.Sort(paths)
	for _, path := range slices.Compact(paths) {
		before, ok := w.snaps[path]
		if !ok {
			before = configSnap{path: path, known: true, mode: 0o644}
		}
		note, alert := undoConfig(before, w.roots)
		if note != "" {
			notes = append(notes, note)
		}
		if alert != "" {
			stuck = append(stuck, alert)
		}
	}
	if w.walkFull && !full {
		notes = append(notes, fmt.Sprintf("the command left a folder holding more than %d directories, which is as far as omni looks for repositories, so one it made past that wasn't checked for git settings that run something. The person has been told", repoScanDirs))
		stuck = append(stuck, fmt.Sprintf("A command left a folder holding more than %d directories, past which omni doesn't look for repositories, so a repository it made there wasn't checked for git settings that run a program. Check before running git in one", repoScanDirs))
	}
	return notes, stuck
}

// undoConfig puts back what a command changed in one config file, and says so.
// alert is for the person, when it couldn't, or couldn't check.
func undoConfig(before configSnap, folders []string) (note, alert string) {
	after := snapConfig(before.path)
	if after.known && before.known && after.exists == before.exists && bytes.Equal(after.data, before.data) {
		return "", ""
	}
	if !after.exists {
		// Taking config away makes git run nothing more.
		return "", ""
	}
	var was *gitconfig.File
	if before.known {
		var err error
		if was, err = gitconfig.Parse(before.data); err != nil {
			was = nil
		}
	}
	if after.known {
		now, err := gitconfig.Parse(after.data)
		if err == nil && was != nil {
			changes := gitconfig.Changes(was, now)
			if len(changes) == 0 {
				return "", ""
			}
			data := gitconfig.Undo(was, now, changes)
			if err := asOwner(before.path, folders, func() error { return replaceFile(before.path, data, after.mode) }); err != nil {
				return fmt.Sprintf("%s in %s makes git run a program or read a file outside the sandbox, and putting it back failed: %v. The person has been told", names(changes), before.path, err),
					fmt.Sprintf("A command set %s in %s, which makes git run a program or read a file, and omni couldn't put it back: %v. Remove it with git config --unset before running git there", names(changes), before.path, err)
			}
			return fmt.Sprintf("%s in %s was undone: it makes git run a program or read a file, and the person's own git would obey it later, outside the sandbox. A command can't set it, even with git-write; only the person can, outside omni", names(changes), before.path), ""
		}
	}
	// What can't be read as git does can't be checked: the file goes back as it was.
	if !before.known {
		return fmt.Sprintf("%s changed and can't be checked for settings that make git run something, and what it was before is unknown, so it was left as it is. The person has been told", before.path),
			fmt.Sprintf("A command changed %s so that omni can't check it for git settings that run a program, and what it was before is unknown, so it was left as it is. Look at it before running git there", before.path)
	}
	err := asOwner(before.path, folders, func() error {
		if before.exists {
			return replaceFile(before.path, before.data, before.mode)
		}
		return removeMade(before.path)
	})
	if err != nil {
		return fmt.Sprintf("%s changed in a way that can't be checked for settings that make git run something, and putting it back failed: %v. The person has been told", before.path, err),
			fmt.Sprintf("A command changed %s so that omni can't check it for git settings that run a program, and putting it back failed: %v. Look at it before running git there", before.path, err)
	}
	return fmt.Sprintf("%s was put back as it was before the command: it couldn't be read as git config, so it couldn't be checked for settings that make git run a program or read a file outside the sandbox. Write config with git config", before.path), ""
}

func names(changes []gitconfig.Change) string {
	var out []string
	for _, c := range changes {
		name := c.Name
		if c.Before {
			name += " (put back as it was)"
		}
		out = append(out, name)
	}
	return strings.Join(out, ", ")
}

// replaceFile writes a file by renaming a new one over it, so that a link a
// command put at path is replaced and not followed.
func replaceFile(path string, data []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".omni-config-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
