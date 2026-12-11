package sandbox

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools/gitconfig"
)

// configSnap is a git config file a command under a git_write_grant can write, as
// it was before the command.
type configSnap struct {
	Data   []byte      `json:"data,omitempty"`
	Exists bool        `json:"exists"`
	Known  bool        `json:"known"` // Data is all of it, from a regular file, or there was none
	Mode   fs.FileMode `json:"mode"`
	// What the file is, for one that can't be read as config: one that is still
	// the same file, of the same size and time, is unchanged.
	Dev   uint64 `json:"dev,omitempty"`
	Ino   uint64 `json:"ino,omitempty"`
	Size  int64  `json:"size,omitempty"`
	MTime int64  `json:"mtime,omitempty"`
	CTime int64  `json:"ctime,omitempty"` // which, unlike mtime, a command can't set back
	// Via are the links on the way to the file, for one config includes: one that
	// is on the way now and wasn't could lead anywhere, and nothing there is touched.
	Via []string `json:"via,omitempty"`
}

// sameFile says before and after are one file, not changed since: what is known of
// one that can't be read.
func (s configSnap) sameAs(after configSnap) bool {
	return s.Exists && after.Exists && s.Ino != 0 && s.Dev == after.Dev && s.Ino == after.Ino && s.Size == after.Size && s.MTime == after.MTime && s.CTime == after.CTime
}

// repoSnap is a git directory's config files as they were, by name.
type repoSnap struct {
	Dir   string                `json:"dir"`
	Files map[string]configSnap `json:"files"`
}

// gitDirID is a git directory by what it is, not how it is spelled: a command that
// renames .git to .GIT, which macOS lets through as one name, or reaches it another
// way, has the same one.
type gitDirID struct{ dev, ino uint64 }

// configWatch is what a command under a git_write_grant could leave in git's
// config: the config files of the repositories found before it, as they were then,
// and the read-write folders, to look in again for repositories it made.
//
// Each command is judged against the files as they were just before it, so a change
// the person makes between commands is theirs. What a command can't do, two can't
// either, since no command can add a remote for the next to route a push to.
type configWatch struct {
	mu       sync.Mutex
	home     string
	roots    []string // to look in again for repositories the command made
	folders  []string // the session's read-write folders, which asOwner keeps to
	repos    map[gitDirID]*repoSnap
	includes map[string]configSnap // the files config includes, where they lead, as they were
	walkFull bool                  // the look before the command got through every folder
	pending  string
	stop     chan struct{}
	stopped  sync.Once
	ended    bool
}

// watchConfigs reads, before a command, the config files a git_write_grant opens:
// those of every repository found, and of their worktrees and submodules. It keeps
// them in omni's home too, under pendingDir, until the command has been checked, so
// that a daemon that stops first checks them when it starts: see UndoLeftovers.
func (p *plan) watchConfigs(omniHome string) *configWatch {
	w := &configWatch{home: p.home, roots: slices.Clone(p.repoRoots), folders: slices.Clone(p.repoRoots), walkFull: p.walkFull, stop: make(chan struct{})}
	w.repos = snapRepos(gitDirsOf(slices.Concat(p.gitDirs, p.gitKids)), nil)
	w.includes = map[string]configSnap{}
	// Where each leads now: a link, as dotfiles have, is read where it leads, as
	// git reads it. Only those a command could write: the person's own are theirs to
	// change while it runs, and the locks hold the rest.
	for _, inc := range p.includes {
		if watchable(p, inc) {
			w.includes[inc] = snapInclude(inc)
		}
	}
	if omniHome != "" {
		w.pending = filepath.Join(omniHome, pendingDir, randomName()+".json")
		w.keep()
	}
	return w
}

// watchMissingIncludes watches, for a command without the grant, only the files
// config includes that aren't there and that it could make: not the repositories,
// whose config is locked, and not what it makes, whose config is the person's to
// judge then.
func (p *plan) watchMissingIncludes(omniHome string) *configWatch {
	w := &configWatch{home: p.home, folders: slices.Clone(p.repoRoots), repos: map[gitDirID]*repoSnap{}, includes: map[string]configSnap{}, walkFull: true, stop: make(chan struct{})}
	for _, inc := range p.includes {
		if watchable(p, inc) && !exists(inc) {
			w.includes[inc] = snapInclude(inc)
		}
	}
	if omniHome != "" {
		w.pending = filepath.Join(omniHome, pendingDir, randomName()+".json")
		w.keep()
	}
	return w
}

// pendingDir holds, in omni's home, the git config of commands still running.
const pendingDir = "git-pending"

// pendingWatch is a watch as kept in pendingDir.
type pendingWatch struct {
	PID   int      `json:"pid"`
	Home  string   `json:"home"`
	Roots []string `json:"roots"`
	// Folders are the session's read-write folders, which Roots are too when set.
	Folders []string    `json:"folders,omitempty"`
	Repos   []*repoSnap `json:"repos"`
	// Includes are the files config includes, as they were.
	Includes map[string]configSnap `json:"includes,omitempty"`
}

// keep writes the watch to pending, as it is: under w.mu, or before anything else
// has w.
func (w *configWatch) keep() {
	if w.pending == "" {
		return
	}
	kept := pendingWatch{PID: os.Getpid(), Home: w.home, Roots: w.roots, Folders: w.folders, Includes: w.includes}
	for _, r := range w.repos {
		kept.Repos = append(kept.Repos, r)
	}
	data, err := json.Marshal(kept)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(w.pending), 0o700); err == nil {
		_ = writeAtomic(w.pending, data)
	}
}

func randomName() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// writeAtomic replaces the file at path whole, so a daemon stopped halfway leaves
// the old one or the new.
func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// UndoLeftovers checks what commands under a git_write_grant left in git's config
// when the daemon that ran them stopped before they were checked, as undo would
// have, and says what it did, in words for the person. Run it as a daemon starts.
func UndoLeftovers(omniHome string) []string {
	dir := filepath.Join(omniHome, pendingDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var said []string
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var kept pendingWatch
		if json.Unmarshal(data, &kept) != nil {
			os.Remove(path)
			continue
		}
		if kept.PID != os.Getpid() && running(kept.PID) {
			continue
		}
		w := &configWatch{home: kept.Home, roots: kept.Roots, folders: kept.Folders, repos: map[gitDirID]*repoSnap{}, includes: kept.Includes, walkFull: true}
		if w.folders == nil {
			w.folders = kept.Roots
		}
		for _, r := range kept.Repos {
			if id, ok := identify(r.Dir); ok {
				w.repos[id] = r
			}
		}
		w.pending = path
		notes, stuck := w.undo(true)
		said = append(said, stuck...)
		if len(notes) > 0 {
			said = append(said, "A command still running when omni stopped had changed git config, checked now: "+strings.Join(notes, "; "))
		}
		os.Remove(path)
	}
	return said
}

// running says a process of that id is there.
func running(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// gitDirsOf is the git directories paths name: each that is one, and what each
// .git file leads to, without the same one twice.
func gitDirsOf(paths []string) []string {
	var dirs []string
	ids := map[gitDirID]bool{}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			continue
		}
		if info.Mode().IsRegular() {
			to, ok := gitFileTarget(path)
			if !ok {
				continue
			}
			path = to
		}
		id, ok := identify(path)
		if !ok || ids[id] {
			continue
		}
		ids[id] = true
		dirs = append(dirs, path)
	}
	return dirs
}

// gitFileTarget reads a .git file, gitdir: <path>, as git does.
func gitFileTarget(path string) (string, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", false
	}
	to, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	to = strings.TrimSpace(to)
	if !filepath.IsAbs(to) {
		to = filepath.Join(filepath.Dir(path), to)
	}
	return filepath.Clean(to), true
}

// identify is a directory's identity, links followed.
func identify(dir string) (gitDirID, bool) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return gitDirID{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return gitDirID{}, false
	}
	return gitDirID{uint64(st.Dev), uint64(st.Ino)}, true //nolint:unconvert // their types differ by platform
}

// snapRepos reads the config files of dirs, taking each that judged has as it is
// there: what was judged, or written back, not what is on disk by now, which a
// command still running could have changed since.
func snapRepos(dirs []string, judged map[string]configSnap) map[gitDirID]*repoSnap {
	repos := map[gitDirID]*repoSnap{}
	for _, dir := range dirs {
		id, ok := identify(dir)
		if !ok {
			continue
		}
		r := &repoSnap{Dir: dir, Files: map[string]configSnap{}}
		for _, name := range gitConfigNames {
			path := filepath.Join(dir, name)
			if snap, ok := judged[path]; ok {
				r.Files[name] = snap
			} else {
				r.Files[name] = snapConfig(path)
			}
		}
		repos[id] = r
	}
	return repos
}

// watchable says inc is a file config includes that a command could write, named
// with no link on the way: one named through a link is watched where it leads,
// which p.includes has too, judged by its own folder, which may be the person's.
func watchable(p *plan, inc string) bool {
	writable, _ := p.writable(filepath.Dir(inc))
	return writable && len(linksTo(inc)) == 0
}

// snapInclude reads a file config includes, and the links on the way to it.
func snapInclude(path string) configSnap {
	s := snapConfig(path)
	s.Via = linksTo(path)
	return s
}

// linksTo lists the links on the way to path, the folders it is in: not path
// itself, which a command can make a link, and which is then removed, not followed.
func linksTo(path string) []string {
	steps, _, _, _ := kernelWalk(filepath.Dir(path))
	return slices.DeleteFunc(steps, func(step string) bool { return !isLink(step) })
}

// newLink is a link on the way to path that via doesn't have, or "".
func newLink(path string, via []string) string {
	for _, link := range linksTo(path) {
		if !slices.Contains(via, link) {
			return link
		}
	}
	return ""
}

func snapConfig(path string) configSnap {
	s := configSnap{Mode: 0o644}
	info, err := os.Lstat(path)
	if err != nil {
		s.Known = os.IsNotExist(err)
		return s
	}
	s.Exists = true
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		s.Dev, s.Ino = uint64(st.Dev), uint64(st.Ino) //nolint:unconvert // their types differ by platform
		s.CTime = changed(st)
	}
	s.Size, s.MTime = info.Size(), info.ModTime().UnixNano()
	if !info.Mode().IsRegular() {
		return s
	}
	s.Mode = info.Mode().Perm()
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return s
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxGitFile+1))
	if err != nil || len(data) > maxGitFile {
		return s
	}
	s.Data, s.Known = data, true
	return s
}

// background checks the repositories it knows every tick while the command goes on
// in the background, from now, so that what it sets doesn't wait for it to end to
// be undone, while the person's own git could obey it. It stops at done.
func (w *configWatch) background(tick time.Duration, done func(notes, stuck []string)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		return
	}
	go func() {
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			notes, stuck := w.undo(false)
			done(notes, stuck)
			select {
			case <-w.stop:
				return
			case <-t.C:
			}
		}
	}()
}

// end stops background checks.
func (w *configWatch) end() {
	w.stopped.Do(func() {
		close(w.stop)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.ended = true
	})
}

// drop takes out what was kept for a daemon that stops, once the last check is done.
func (w *configWatch) drop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending != "" {
		os.Remove(w.pending)
		w.pending = ""
	}
}

// undo checks each config file after a command and puts back any setting that
// makes git run or read something, or changes where it goes, which the command
// added or changed: see package gitconfig. It returns what it did, in words for the
// session, and in stuck what it couldn't put back or check, in words for the
// person, since the session is the party a command setting one may be working for.
// A folder the command made read-only to keep a setting is made writable for as
// long as it takes: see asOwner. What it leaves is what the next look starts from.
//
// With walk, a repository the command made, git init x say, which wasn't there to
// be read before, is looked for too, through the read-write folders, the way
// lockRepos looks before every command: shallowest first, up to repoScanDirs
// directories a folder, into dot-directories, vendor and node_modules. That costs a
// command under the grant a second walk, as much as the first, and no more: it goes
// as deep as the locks do, since a repository past that is one the next command
// can't lock either. A command that makes more directories than that can put one
// past it, and is told so.
func (w *configWatch) undo(walk bool) (notes, stuck []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var paths []string
	for _, r := range w.repos {
		paths = append(paths, r.Dir)
	}
	full := true
	if walk {
		for _, root := range w.roots {
			gits, done := walkGitDirs(root, repoScanDirs)
			full = full && done
			paths = append(paths, gits...)
		}
	}
	dirs := gitDirsOf(paths)
	// Worktrees and submodules, of repositories old and new.
	for _, dir := range slices.Clone(dirs) {
		dirs = append(dirs, gitChildren(dir)...)
	}
	dirs = gitDirsOf(dirs)
	slices.Sort(dirs)
	judged := map[string]configSnap{}
	said := func(note, alert string) {
		if note != "" {
			notes = append(notes, note)
		}
		if alert != "" {
			stuck = append(stuck, alert)
		}
	}
	byPath := map[string]*repoSnap{}
	for _, r := range w.repos {
		byPath[strings.ToLower(r.Dir)] = r
	}
	for _, dir := range dirs {
		id, _ := identify(dir)
		before, seen := w.repos[id]
		if !seen {
			// The same place made again is the one that was there.
			before, seen = byPath[strings.ToLower(dir)]
		}
		linked := exists(filepath.Join(dir, "commondir"))
		for _, name := range gitConfigNames {
			if linked && name == "config" {
				// A linked worktree reads its repository's config, judged there.
				continue
			}
			was := configSnap{Known: true, Mode: 0o644}
			if seen {
				was = before.Files[name]
			}
			j := gitconfig.Judge{
				Path:     filepath.Join(dir, name),
				New:      !seen,
				Worktree: name == "config.worktree",
				Other:    w.other(dir, name, before),
				Branch:   func(b string) bool { return gitconfig.HasBranch(dir, b) },
			}
			note, alert, next := undoConfig(j, was, w.folders)
			said(note, alert)
			judged[j.Path] = next
		}
	}
	// What config included before the command, git reads as config: judged so. One
	// it includes now and didn't was named by a setting just undone.
	for _, inc := range slices.Sorted(maps.Keys(w.includes)) {
		before := w.includes[inc]
		if link := newLink(inc, before.Via); link != "" {
			said(fmt.Sprintf("%s now leads through %s, a link that wasn't there before the command, so what it leads to was left alone. The person has been told", inc, link),
				fmt.Sprintf("A command made %s a link, so that %s, which git reads as config, now leads somewhere else. omni left what it leads to alone: remove the link before running git there", link, inc))
			continue
		}
		note, alert, next := undoConfig(gitconfig.Judge{Path: inc}, before, w.folders)
		said(note, alert)
		next.Via = before.Via
		w.includes[inc] = next
	}
	if walk && w.walkFull && !full {
		notes = append(notes, fmt.Sprintf("the command left a folder holding more than %d directories, which is as far as omni looks for repositories, so one it made past that wasn't checked for git settings that run something. The person has been told", repoScanDirs))
		stuck = append(stuck, fmt.Sprintf("A command left a folder holding more than %d directories, past which omni doesn't look for repositories, so a repository it made there wasn't checked for git settings that run a program. Check before running git in one", repoScanDirs))
	}
	w.repos = snapRepos(dirs, judged)
	w.keep()
	return notes, stuck
}

// other is the file git reads with name in dir, as it was before: config.worktree
// for config, and for config.worktree the config of the repository, its own or the
// one a linked worktree's commondir names.
func (w *configWatch) other(dir, name string, before *repoSnap) *gitconfig.File {
	var snap configSnap
	switch {
	case name == "config" && before != nil:
		snap = before.Files["config.worktree"]
	case name == "config":
		return nil
	default:
		common := gitconfig.CommonDir(dir)
		if id, ok := identify(common); ok && w.repos[id] != nil {
			snap = w.repos[id].Files["config"]
		} else {
			snap = snapConfig(filepath.Join(common, "config"))
		}
	}
	if !snap.Known || !snap.Exists {
		return nil
	}
	f, err := gitconfig.Parse(snap.Data)
	if err != nil {
		return nil
	}
	return f
}

// undoConfig puts back what a command changed in one config file, which was before
// it, judged by j, and says so. alert is for the person, when it couldn't, or
// couldn't check. next is the file as it was judged, or as it was written back:
// what the next look starts from.
func undoConfig(j gitconfig.Judge, before configSnap, folders []string) (note, alert string, next configSnap) {
	path := j.Path
	after := snapConfig(path)
	next = after
	if after.Known && before.Known && after.Exists == before.Exists && bytes.Equal(after.Data, before.Data) {
		return "", "", next
	}
	if !after.Exists && !before.Exists {
		return "", "", next
	}
	// One that can't be read, too big say, and is the same file as before.
	if !before.Known && !after.Known && before.sameAs(after) {
		return "", "", next
	}
	if !after.Exists {
		// Taken away, config runs nothing more, but where git goes can change, as
		// with a person's pushDefault in config.worktree: then it all goes back.
		if was, err := gitconfig.Parse(before.Data); err != nil || !before.Known || len(j.Changes(was, &gitconfig.File{})) == 0 {
			return "", "", next
		}
		after.Known = false
	}
	var was, now *gitconfig.File
	if before.Known {
		var err error
		if was, err = gitconfig.Parse(before.Data); err != nil {
			was = nil
		}
	}
	if after.Known {
		var err error
		if now, err = gitconfig.Parse(after.Data); err != nil {
			now = nil
		}
	}
	if was != nil && now != nil {
		changes := j.Changes(was, now)
		if len(changes) == 0 {
			return "", "", next
		}
		data := j.Undo(was, now, changes)
		err := asOwner(path, folders, func(dir int, name string) error { return replaceAt(dir, name, data, after.Mode) })
		if err != nil {
			return fmt.Sprintf("%s in %s %s, and putting it back failed: %v. The person has been told", names(changes), path, what(changes), err),
				fmt.Sprintf("A command set %s in %s, which %s, and omni couldn't put it back: %v. Put it back with git config before running git there", names(changes), path, what(changes), err), next
		}
		next = configSnap{Data: data, Exists: true, Known: true, Mode: after.Mode}
		return fmt.Sprintf("%s in %s was undone: it %s, and the person's own git would obey it later, outside the sandbox. A command can't set it, even with git-write; only the person can, outside omni%s", names(changes), path, what(changes), personsToRun(changes)), "", next
	}
	// What can't be read as git does can't be checked: the file goes back as it was.
	if !before.Known {
		return fmt.Sprintf("%s changed and can't be checked for settings that make git run something or go somewhere else, and what it was before is unknown, so it was left as it is. The person has been told", path),
			fmt.Sprintf("A command changed %s so that omni can't check it for git settings that run a program or send git elsewhere, and what it was before is unknown, so it was left as it is. Look at it before running git there", path), next
	}
	err := asOwner(path, folders, func(dir int, name string) error {
		if before.Exists {
			return replaceAt(dir, name, before.Data, before.Mode)
		}
		return removeMade(dir, name, path)
	})
	if err != nil {
		return fmt.Sprintf("%s changed in a way that can't be checked for settings that make git run something, and putting it back failed: %v. The person has been told", path, err),
			fmt.Sprintf("A command changed %s so that omni can't check it for git settings that run a program, and putting it back failed: %v. Look at it before running git there", path, err), next
	}
	return fmt.Sprintf("%s was put back as it was before the command: it couldn't be read as git config, so it couldn't be checked for settings that make git run a program or read a file outside the sandbox. Write config with git config", path), "", before
}

// what says what changes do.
func what(changes []gitconfig.Change) string {
	if slices.ContainsFunc(changes, func(c gitconfig.Change) bool { return gitconfig.Where(c.Name) }) {
		return "makes git fetch or push somewhere the person didn't say, or run a program or read a file"
	}
	return "makes git run a program, read a file or fetch and push somewhere else"
}

// personsToRun says, for a change of where git goes, who runs it.
func personsToRun(changes []gitconfig.Change) string {
	if !slices.ContainsFunc(changes, func(c gitconfig.Change) bool { return gitconfig.Where(c.Name) }) {
		return ""
	}
	return ". Adding, changing, renaming or removing a remote, and which remote a branch, push or pull goes to, are the person's to do: ask them to run it, such as git remote add or gh repo fork --remote, themselves"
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
