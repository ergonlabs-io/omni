package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/project"
)

// Limits on one snapshot. A file past maxFileBytes is left out and named. A folder
// past the others isn't something a session can undo at this price, such as a
// person's whole home, so checkpoints stop for the run rather than take seconds
// before every call.
const (
	maxFileBytes  = 16 << 20
	maxTreeBytes  = 8 << 30
	maxSkipListed = 256
	// racyWindow is how long a file has to have sat still when it was read for its
	// size and times to stand for its content. Less than this and a write could land
	// in the same tick of the clock and look like nothing happened.
	racyWindow = 2 * time.Second
)

// maxEntries is a variable so that a test needn't make 200,000 files.
var maxEntries = 200_000

// ErrTooBig means a folder is past what a snapshot can take.
var ErrTooBig = errors.New("this folder is too big to keep checkpoints of")

// Skipped is a file that was seen and left out, so that a revert can say it wasn't
// put back. Only its name and stat go in the store.
type Skipped struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	MtimeNs int64  `json:"mtimeNs"`
}

// statKey is what makes a file the same as last time without reading it.
type statKey struct {
	size, mtime, ctime int64
	ino                uint64
	perm               uint32
}

// cached is what a file held when it was last read.
type cached struct {
	key statKey
	oid oid
	at  time.Time
	// marked says the file, as it was at key, carried a download mark or couldn't
	// be asked. Adding or taking off a mark changes the file's ctime, and so its key.
	marked bool
}

func (c cached) settled() bool {
	return max(c.key.mtime, c.key.ctime) < c.at.Add(-racyWindow).UnixNano()
}

// snapshot is one walk of the working tree.
type snapshot struct {
	tree     oid
	skipped  []Skipped
	docs     []DocOrigin
	docsOver bool // more Office files than maxDocOrigins
	// marked are the other files that carried a download mark, or couldn't be asked.
	marked     []string
	markedOver bool // more of them than maxDocOrigins
}

// walker holds what one walk needs.
type walker struct {
	s       *Store
	ctx     context.Context
	base    string
	held    map[string]bool
	entries int
	bytes   int64
	skipped []Skipped
	next    map[string]cached
	docs    []DocOrigin
	marked  []string
}

// holdKey spells a path the way held does, which on macOS has to fold case.
func holdKey(p string) string {
	if runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

// walk stores the working tree as it is now. It never leaves the root and follows
// no link: each directory is entered through its parent's descriptor, and each file
// is checked to be what was looked at, so a command that swaps something under it
// can't send the daemon, which no sandbox holds, somewhere it shouldn't go.
func (s *Store) walk(ctx context.Context) (snapshot, error) {
	real, moved, err := project.Moved(s.root)
	if err != nil {
		return snapshot{}, fmt.Errorf("checkpoint: %w", err)
	}
	// A link put where the folder was is refused by the sandbox as well: see plan.
	if moved {
		return snapshot{}, fmt.Errorf("checkpoint: %s now leads to %s", s.root, real)
	}
	w := &walker{s: s, ctx: ctx, base: real, held: map[string]bool{}, next: map[string]cached{}}
	if s.opts.Held != nil {
		paths, err := s.opts.Held()
		if err != nil {
			return snapshot{}, fmt.Errorf("checkpoint: %w", err)
		}
		for _, p := range paths {
			w.held[holdKey(p)] = true
		}
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return snapshot{}, fmt.Errorf("checkpoint: %w", err)
	}
	defer root.Close()
	s.startBatch()
	defer s.dropBatch()
	tree, err := w.dir(root, "", nil)
	if err != nil {
		return snapshot{}, err
	}
	if err := s.finishBatch(); err != nil {
		return snapshot{}, fmt.Errorf("checkpoint: %w", err)
	}
	s.stats = w.next
	over := len(w.docs) > maxDocOrigins
	if over {
		w.docs = nil
	}
	markedOver := len(w.marked) > maxDocOrigins
	if markedOver {
		w.marked = nil
	}
	return snapshot{tree: tree, skipped: w.skipped, docs: w.docs, docsOver: over, marked: w.marked, markedOver: markedOver}, nil
}

// enter opens a directory through its parent, and makes sure of what it opened: the
// name can have become a link since it was looked at, and OpenRoot follows one.
func enter(parent *os.Root, name string, seen os.FileInfo) (*os.Root, bool) {
	sub, err := parent.OpenRoot(name)
	if err != nil {
		return nil, false
	}
	opened, err := sub.Stat(".")
	if err != nil || !os.SameFile(opened, seen) {
		sub.Close()
		return nil, false
	}
	return sub, true
}

// dir stores one directory and returns its tree. What a person made unreadable
// isn't an error: nothing in it can be stored, so it is skipped like a socket.
func (w *walker) dir(d *os.Root, rel string, ignores []*ignoreFile) (oid, error) {
	if err := w.ctx.Err(); err != nil {
		return oid{}, err
	}
	handle, err := d.Open(".")
	if err != nil {
		return w.s.put(typeTree, nil)
	}
	entries, err := handle.ReadDir(-1)
	handle.Close()
	if err != nil && len(entries) == 0 {
		return w.s.put(typeTree, nil)
	}
	for _, e := range entries {
		if e.Name() == ".gitignore" && e.Type().IsRegular() {
			if data, _, err := readNoFollow(d, ".gitignore", maxIgnoreBytes); err == nil {
				ignores = append(ignores[:len(ignores):len(ignores)], parseIgnore(rel, data))
			}
		}
	}
	var tree []named
	for _, e := range entries {
		name := e.Name()
		child := path.Join(rel, name)
		if w.entries++; w.entries > maxEntries {
			return oid{}, ErrTooBig
		}
		if w.held[holdKey(path.Join(w.base, child))] {
			continue
		}
		kind := e.Type()
		if kind.IsDir() {
			if keptOut(name) || IsSecret(name, true) || ignored(ignores, child, true) {
				continue
			}
			seen, err := d.Lstat(name)
			if err != nil || !seen.IsDir() {
				continue
			}
			sub, ok := enter(d, name, seen)
			if !ok {
				continue
			}
			o, err := w.dir(sub, child, ignores)
			sub.Close()
			if err != nil {
				return oid{}, err
			}
			tree = append(tree, named{name, entry{mode: modeDir, oid: o}})
			continue
		}
		// A linked worktree's .git is a file, and is no more a working file than the
		// directory is.
		if keptOut(name) || (!kind.IsRegular() && kind&os.ModeSymlink == 0) {
			continue
		}
		secret := IsSecret(name, false)
		if !secret && ignored(ignores, child, false) {
			continue
		}
		info, err := d.Lstat(name)
		if err != nil {
			continue
		}
		if secret || (info.Mode().IsRegular() && info.Size() > maxFileBytes) {
			w.skip(child, info)
			continue
		}
		e, ok, err := w.file(d, name, child, info)
		if err != nil {
			return oid{}, err
		}
		if ok {
			tree = append(tree, named{name, e})
		}
	}
	return w.s.put(typeTree, encodeTree(tree))
}

func (w *walker) skip(rel string, info os.FileInfo) {
	if len(w.skipped) < maxSkipListed {
		w.skipped = append(w.skipped, Skipped{Path: rel, Size: info.Size(), MtimeNs: info.ModTime().UnixNano()})
	}
}

// file stores one file or link. ok is false if it went away or can't be read.
func (w *walker) file(d *os.Root, name, rel string, info os.FileInfo) (e entry, ok bool, err error) {
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := d.Readlink(name)
		if err != nil {
			return entry{}, false, nil
		}
		o, err := w.s.put(typeBlob, []byte(target))
		return entry{mode: modeLink, oid: o}, err == nil, err
	}
	if !info.Mode().IsRegular() {
		return entry{}, false, nil
	}
	mode := modeFile | uint32(info.Mode().Perm())
	key := keyOf(info)
	if old, found := w.s.stats[rel]; found && old.key == key && old.settled() {
		w.next[rel] = old
		w.origin(d, name, rel, key)
		w.note(rel, old.marked)
		return entry{mode: mode, oid: old.oid}, true, nil
	}
	at := time.Now()
	data, opened, err := readNoFollow(d, name, maxFileBytes)
	if err != nil {
		return entry{}, false, nil
	}
	if w.bytes += int64(len(data)); w.bytes > maxTreeBytes {
		return entry{}, false, ErrTooBig
	}
	o, err := w.s.put(typeBlob, data)
	if err != nil {
		return entry{}, false, err
	}
	c := cached{key: keyOf(opened), oid: o, at: at}
	if w.s.opts.Downloaded != nil && !docPath(rel) {
		c.marked = w.asked(d, name, c.key)
	}
	w.next[rel] = c
	w.origin(d, name, rel, c.key)
	w.note(rel, c.marked)
	return entry{mode: modeFile | uint32(opened.Mode().Perm()), oid: o}, true, nil
}

// note keeps a file that isn't a document, and carried a download mark, in the
// walk's list. Past maxDocOrigins the list is no use, so it stops growing.
func (w *walker) note(rel string, marked bool) {
	if marked && !docPath(rel) && len(w.marked) <= maxDocOrigins {
		w.marked = append(w.marked, rel)
	}
}

// asked says whether the file the walk read carries a download mark. It asks of the
// file itself, opened by name without following a link, and only if that is the file
// whose stat the walk kept. A name swapped since, a file written since, and a mark
// that can't be read all count as marked: the file's lines can be shown in a turn's
// diff, and not knowing must taint.
func (w *walker) asked(d *os.Root, name string, key statKey) bool {
	seen, err := d.Lstat(name)
	if err != nil || !seen.Mode().IsRegular() {
		return true
	}
	f, err := d.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return true
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(seen, info) || keyOf(info) != key {
		return true
	}
	marked, err := w.s.opts.Downloaded(f)
	return marked || err != nil
}

// origin notes where a document the walk kept may have come from. It asks of the
// file itself, opened by name without following a link, and only if that is the file
// whose stat the walk kept: a name swapped since, or a file written since, can't be
// vouched for, and neither can a mark that can't be read. Not knowing costs a person
// an approval, never a taint. Past maxDocOrigins the list is no use, so nothing more
// is asked.
func (w *walker) origin(d *os.Root, name, rel string, key statKey) {
	if w.s.opts.Downloaded == nil || !docPath(rel) || len(w.docs) > maxDocOrigins {
		return
	}
	o := DocOrigin{Path: rel, ChangedNs: max(key.mtime, key.ctime), Downloaded: true}
	defer func() { w.docs = append(w.docs, o) }()
	seen, err := d.Lstat(name)
	if err != nil || !seen.Mode().IsRegular() {
		return
	}
	f, err := d.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(seen, info) || keyOf(info) != key {
		return
	}
	downloaded, err := w.s.opts.Downloaded(f)
	o.Downloaded = downloaded || err != nil
}

// readNoFollow reads a regular file by name in d, up to limit. It takes nothing else
// that a name might have come to be: not a pipe, which would hang the daemon, and not
// a link. os.Root follows a link that stays inside it whatever the flags say, so a
// link is told by looking at the name first and at what was opened after: anything
// swapped in between isn't the same file. It returns the stat of what it read.
func readNoFollow(d *os.Root, name string, limit int64) ([]byte, os.FileInfo, error) {
	seen, err := d.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !seen.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("checkpoint: %s is not a file to read", name)
	}
	f, err := d.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(seen, info) || info.Size() > limit {
		return nil, nil, fmt.Errorf("checkpoint: %s is not a file to read", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("checkpoint: %s grew past the limit", name)
	}
	return data, info, nil
}
