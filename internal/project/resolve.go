package project

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Canonical returns path absolute, clean, with symlinks resolved and spelled the
// way the disk spells it, so two spellings of a folder compare equal, on a volume
// that ignores case too. A path that doesn't exist yet, such as a folder a project
// is moving to, keeps its missing tail, which has no spelling to find.
func Canonical(path string) (string, error) {
	return newSpeller().canonical(path)
}

// ErrByNumber refuses a path through /.vol, which macOS reaches any file through
// by its volume's and its own number, so that no rule about where it is applies to
// it. Nothing a person gives omni needs it.
var ErrByNumber = errors.New("project: a path through /.vol names a file by number; give its own path")

// volfs is where macOS names files by number.
const volfs = "/.vol"

// byNumber says path is through /.vol, on macOS.
func byNumber(path string) bool {
	return runtime.GOOS == "darwin" && (path == volfs || strings.HasPrefix(path, volfs+"/"))
}

// linksByNumber says path is a link that leads, link by link, into /.vol.
func linksByNumber(path string) (string, bool) {
	for range 40 {
		if !isLink(path) {
			return "", false
		}
		to, err := os.Readlink(path)
		if err != nil {
			return "", false
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(filepath.Dir(path), to)
		}
		path = filepath.Clean(to)
		if byNumber(path) {
			return path, true
		}
	}
	return "", false
}

func isLink(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// dataVolume is where macOS keeps what a person can change. The system volume
// reaches its folders through firmlinks, /Users and /private among them, so each is
// also under here by another name.
const dataVolume = "/System/Volumes/Data"

// offDataVolume spells a resolved path on the data volume the way the system volume
// reaches it, when that is the same folder, so that /System/Volumes/Data/Users/me
// is /Users/me. Without it a grant or a check spelled the long way misses every rule
// about the home. The data volume's root, and anything a firmlink doesn't reach,
// keep their names.
func offDataVolume(path string) string {
	if runtime.GOOS != "darwin" || !strings.HasPrefix(path, dataVolume+"/") {
		return path
	}
	short := path[len(dataVolume):]
	long, err := os.Stat(path)
	if err != nil {
		return path
	}
	if same, err := os.Stat(short); err == nil && os.SameFile(long, same) {
		return short
	}
	return path
}

// Moved returns where a recorded path is now, canonical, and whether that is
// another place: every path on a record was canonical when it was written, so a link
// has come to stand on the way. Only spelling can differ in the same place.
func Moved(path string) (string, bool, error) { return newSpeller().moved(path) }

func (sp *speller) moved(path string) (string, bool, error) {
	real, err := sp.canonical(path)
	if err != nil {
		return "", false, err
	}
	if real == path {
		return real, false, nil
	}
	// Spelling alone can differ, on a volume that folds names, or through macOS's
	// data volume, but so can a link.
	_, link := linkOn(string(filepath.Separator), path)
	short := path
	if strings.HasPrefix(path, dataVolume+"/") {
		short = path[len(dataVolume):]
	}
	return real, link || !sameName(real, short), nil
}

// speller finds how paths are spelled on disk. Where the kernel can't say, only a
// directory's listing can, so it keeps each listing, sorted, and one that checks
// many paths lists each directory once. left is how many names it may still go
// through, listing or comparing them.
type speller struct {
	listed map[string][]string
	left   int
}

func newSpeller() *speller { return &speller{listed: map[string][]string{}, left: math.MaxInt} }

func (sp *speller) canonical(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("project: %w", err)
	}
	if byNumber(abs) {
		return "", fmt.Errorf("%w: %s", ErrByNumber, abs)
	}
	tail := ""
	for dir := abs; ; dir = filepath.Dir(dir) {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			if byNumber(resolved) {
				return "", fmt.Errorf("%w: %s leads to %s", ErrByNumber, abs, resolved)
			}
			resolved = offDataVolume(resolved)
			spelled, err := sp.spell(resolved)
			if err != nil {
				return "", fmt.Errorf("project: %w", err)
			}
			return filepath.Join(spelled, tail), nil
		}
		if !errors.Is(err, os.ErrNotExist) || dir == filepath.Dir(dir) {
			return "", fmt.Errorf("project: %w", err)
		}
		// A link into /.vol can't be followed here, as /.vol/<volume> can't be looked
		// at, so it looks like nothing; whatever opens it later still gets there.
		if to, ok := linksByNumber(dir); ok {
			return "", fmt.Errorf("%w: %s leads to %s", ErrByNumber, abs, to)
		}
		tail = filepath.Join(filepath.Base(dir), tail)
	}
}

// spell returns an existing path with no symlinks in it as the disk spells it.
//
// The kernel is asked about directories only. A file can have several names, and
// which one it gives needn't be the one in this path, or even in this directory.
func (sp *speller) spell(path string) (string, error) {
	dir, leaf := path, ""
	if fi, err := os.Lstat(path); err == nil && !fi.IsDir() {
		dir, leaf = filepath.Dir(path), filepath.Base(path)
	}
	spelled, ok := onDisk(dir)
	if !ok || !sameName(spelled, dir) {
		return sp.walk(path)
	}
	if leaf == "" {
		return spelled, nil
	}
	leaf, err := sp.entry(spelled, leaf)
	if err != nil {
		return "", err
	}
	return filepath.Join(spelled, leaf), nil
}

// walk spells path one directory at a time.
func (sp *speller) walk(path string) (string, error) {
	out := filepath.VolumeName(path) + string(filepath.Separator)
	if path == out {
		return path, nil
	}
	for _, name := range strings.Split(path[len(out):], string(filepath.Separator)) {
		name, err := sp.entry(out, name)
		if err != nil {
			return "", err
		}
		out = filepath.Join(out, name)
	}
	return out, nil
}

// entry returns the name in dir that name reaches. An exact match wins, as on a
// volume that tells case apart it is the only one. Past that the path exists but
// isn't listed, so the volume is folding it, by case and by Unicode form.
//
// A directory that can be entered but not listed keeps the name as given. Nothing
// here can do better, and refusing would break every path through such a folder.
func (sp *speller) entry(dir, name string) (string, error) {
	if sp.left < 0 {
		return "", ErrTooManyNames
	}
	names, ok := sp.listed[dir]
	if !ok {
		var err error
		names, err = listNames(dir)
		if err != nil && !errors.Is(err, fs.ErrPermission) {
			return "", err
		}
		sp.listed[dir] = names
		if err := sp.spend(len(names)); err != nil {
			return "", err
		}
	}
	if _, ok := slices.BinarySearch(names, name); ok {
		return name, nil
	}
	if err := sp.spend(len(names)); err != nil {
		return "", err
	}
	for _, n := range names {
		if sameName(n, name) {
			return n, nil
		}
	}
	return name, nil
}

func (sp *speller) spend(names int) error {
	if sp.left -= names; sp.left < 0 {
		return ErrTooManyNames
	}
	return nil
}

// ErrTooManyNames means a Lookup used up what it was given.
var ErrTooManyNames = errors.New("too many file names to go through")

// Lookup answers for one piece of work that a repo can make expensive: it lists each
// directory once, and stops with ErrTooManyNames past the names it was given. Listing
// a name and comparing one both count.
type Lookup struct{ sp *speller }

// NewLookup returns a Lookup that goes through at most limit names.
func NewLookup(limit int) Lookup {
	sp := newSpeller()
	sp.left = limit
	return Lookup{sp}
}

// Moved is the package's Moved, at the Lookup's cost.
func (l Lookup) Moved(path string) (string, bool, error) { return l.sp.moved(path) }

// Spelled returns how the disk spells a name in dir, if it is there. The one error
// is ErrTooManyNames.
func (l Lookup) Spelled(dir, name string) (string, error) {
	spelled := l.sp.existing(dir, name)
	if l.sp.left < 0 {
		return "", ErrTooManyNames
	}
	return spelled, nil
}

// existing returns how the disk spells a name, if it is there. entry takes a name to
// exist, and on a volume that tells case apart a missing one would land on another
// that differs only in case. A missing name has no spelling.
func (sp *speller) existing(dir, name string) string {
	if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
		return name
	}
	if spelled, err := sp.entry(dir, name); err == nil {
		return spelled
	}
	return name
}

// sameName reports whether a volume that folds names could take a and b for one.
func sameName(a, b string) bool {
	return strings.EqualFold(norm.NFC.String(a), norm.NFC.String(b))
}

func listNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

// contains reports whether path is folder or below it. Both must be canonical.
func contains(folder, path string) bool {
	if path == folder {
		return true
	}
	if !strings.HasSuffix(folder, string(filepath.Separator)) {
		folder += string(filepath.Separator)
	}
	return strings.HasPrefix(path, folder)
}

// longest returns the most specific folder containing path, which is the one
// that decides access to it.
func longest(folders []event.Folder, path string) (event.Folder, bool) {
	var best event.Folder
	found := false
	for _, f := range folders {
		if f.Access != event.AccessName && contains(f.Path, path) && (!found || len(f.Path) > len(best.Path)) {
			best, found = f, true
		}
	}
	return best, found
}

// Access returns what folders give path, by the most specific folder containing
// it, or false if none does. Path must be canonical. Anything but AccessRW must
// be treated as no more than read-only.
func Access(folders []event.Folder, path string) (event.FolderAccess, bool) {
	f, ok := longest(folders, path)
	return f.Access, ok
}

// match finds the project for a canonical path. A linked worktree resolves as
// the same place in the main checkout would, never by where it happens to sit on
// disk, so all of a repo's worktrees land on the same project.
func match(records []record, repo repoInfo, path string) (record, bool) {
	if repo.linked {
		path = repo.inMain(path)
	}
	var best record
	bestLen := -1
	for _, r := range records {
		if f, ok := longest(r.Folders, path); ok && len(f.Path) > bestLen {
			best, bestLen = r, len(f.Path)
		}
	}
	return best, bestLen >= 0
}

// maxGitFile bounds what is read from a git pointer file, which holds one path.
const maxGitFile = 4096

// repoInfo says where a path sits in a git repo. The zero value means it isn't
// in one.
type repoInfo struct {
	root   string // the checkout holding the path
	main   string // the repo's main checkout; for a bare repo, the repo itself
	linked bool   // root is a linked worktree of main
}

func (r repoInfo) none() bool { return r.root == "" }

// inMain maps a path under the worktree to the same place in the main checkout.
func (r repoInfo) inMain(path string) string {
	rel, err := filepath.Rel(r.root, path)
	if err != nil {
		return r.main
	}
	return filepath.Join(r.main, rel)
}

// findRepo finds the repo holding a canonical path.
//
// It reads git's files instead of running git, because this runs on repos
// nobody has vetted, and git would load their config, which can run commands.
func findRepo(path string) repoInfo {
	for dir := path; ; dir = filepath.Dir(dir) {
		dotGit := filepath.Join(dir, ".git")
		fi, err := os.Lstat(dotGit)
		switch {
		case err != nil:
		case fi.IsDir():
			if head, err := os.Stat(filepath.Join(dotGit, "HEAD")); err == nil && head.Mode().IsRegular() {
				return repoInfo{root: dir, main: dir}
			}
		case fi.Mode().IsRegular():
			return linkedRepo(dir, dotGit)
		}
		if dir == filepath.Dir(dir) {
			return repoInfo{}
		}
	}
}

// linkedRepo reads the .git file of the checkout at dir. A submodule has one
// too, as does a repo made with --separate-git-dir. Those are repos of their
// own, and only a linked worktree's git dir has a commondir file.
//
// The file is in the repo, so it proves nothing by itself: naming another
// project's git dir would borrow that project, and its folders. So do the files
// it leads to, since a repo can ship a git dir of its own. What a repo can't
// write is the repo it claims, so the link only counts if the git dir is one of
// that repo's worktrees and points back at this checkout.
func linkedRepo(dir, dotGit string) repoInfo {
	own := repoInfo{root: dir, main: dir}
	content, err := readSmall(dotGit)
	if err != nil {
		return own
	}
	gitDir, ok := strings.CutPrefix(content, "gitdir: ")
	if !ok {
		return own
	}
	gitDir, err = Canonical(relativeTo(dir, gitDir))
	if err != nil {
		return own
	}
	common, err := readSmall(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return own
	}
	back, err := readSmall(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return own
	}
	if backPath, err := Canonical(relativeTo(gitDir, back)); err != nil || backPath != dotGit {
		return own
	}
	commonDir, err := Canonical(relativeTo(gitDir, common))
	if err != nil || filepath.Dir(gitDir) != filepath.Join(commonDir, "worktrees") {
		return own
	}
	main := commonDir
	if filepath.Base(commonDir) == ".git" {
		main = filepath.Dir(commonDir)
	}
	return repoInfo{root: dir, main: main, linked: true}
}

func relativeTo(dir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// readSmall reads a short file git wrote, without its line ending. The path can
// come from a repo, so anything that could block a read is refused.
func readSmall(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxGitFile {
		return "", fmt.Errorf("project: %s is not a git pointer file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
