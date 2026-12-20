// Package checkpoint keeps what a native session's working tree held, so that what
// the session did can be shown turn by turn and undone.
//
// A store is a shadow repository of one session, in the session's own directory
// under omni's home. It never goes near the user's repository: nothing here runs
// git, reads .git, or writes an index, a branch, a hook or a config, and no filter or
// attribute of the repository applies, because nothing here consults one. Files are
// read as bytes and written in git's object format by this package. `git --git-dir`
// can read a store and that is all git has to do with it.
//
// A store is a list of states, each a whole tree, numbered in the order they were
// seen. A state is kept only when the tree differs from the one before, and each says
// how it came about: a tool call, a revert, or neither. The working tree is walked
// before each call that may change it and again after, and it is that first walk
// that tells these apart. If the tree isn't as the last call left it, something
// other than this session changed it: a person, another session, a command still
// running in the background. That difference goes down as an outside state, and
// that is what lets a revert keep people's work.
//
// What goes in. Regular files, links as links, and empty directories, with their
// permission bits. Not secrets by name (IsSecret), .gitignore'd paths, what's in
// keptOutDirs, what Options.Held lists, or a file over maxFileBytes. The name, size and
// time of a secret or an oversized file are kept, never its content, so that a
// revert can say what it didn't put back. Ignore rules come from the working tree and
// a command can write them, which can only keep things out of later states: a state
// already in the store stays as it was. Links aren't followed, by the walk or by a
// revert, because this is the daemon and no sandbox holds it.
//
// Where it lives. The store is under omni's home, which is on the sandbox's floor,
// so commands, read and edit can neither read it nor rewrite its history, under any
// grant or escalation. It is 0700 and its files 0600. It holds copies of working
// files, and so whatever secrets a person kept under a name nothing here recognises:
// no more than the session could read, but for as long as the store lasts.
//
// How long that is. The oldest states go past Retention, by age and by size, when a
// run starts (Prune), and Sweep removes stores nobody has used, so a session that never runs
// again doesn't keep files for ever. Deleting a session deletes its store. Remove
// drops a store whole, which is the way to be rid of a secret that got in: the logs'
// retention has to do the same, or a person's deleted secret lives on here.
//
// A store is per session, and a fork starts one of its own: what a fork copied
// from its source has no states in it. Only the session's first read-write folder is
// kept, not what grants add to it, which can be as wide as a home directory.
//
// A revert puts back exactly what it says. See Store.Revert for the rule.
package checkpoint

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Kind says how a state came about.
type Kind string

const (
	KindBase    Kind = "base"    // as the session found it
	KindCall    Kind = "call"    // a tool call left it like this
	KindOutside Kind = "outside" // something else did
	KindRevert  Kind = "revert"  // a revert did
)

// Record is one state of the working tree.
type Record struct {
	ID         string           `json:"id"`
	Kind       Kind             `json:"kind"`
	Turn       event.TurnID     `json:"turn,omitempty"`
	ToolCallID event.ToolCallID `json:"toolCallId,omitempty"`
	AtMs       int64            `json:"atMs"`
	// Target is the state a revert went to, and Key the request that asked for it, so
	// that a request sent twice happens once.
	Target string `json:"target,omitempty"`
	Key    string `json:"key,omitempty"`
	// Paths is what a revert of only some paths covered. Such a revert took those
	// paths to Target and left the rest, so it isn't where the tree went.
	Paths []string  `json:"paths,omitempty"`
	Skips []Skipped `json:"skipped,omitempty"`
	// Docs is where each document of the state may have come from, and DocsKnown
	// says the list is whole: the store was told how to see a download mark and the
	// state had no more than maxDocOrigins of them. See DocOrigin.
	Docs      []DocOrigin `json:"docs,omitempty"`
	DocsKnown bool        `json:"docsKnown,omitempty"`
	// Marked are the state's other files that carried a download mark, or couldn't
	// be asked, and MarkedKnown says the list is whole, as DocsKnown does for Docs. A
	// turn's diff shows those files' lines from the store, so this is what tells
	// whether that brings outside content to the model.
	Marked      []string `json:"marked,omitempty"`
	MarkedKnown bool     `json:"markedKnown,omitempty"`
	// Trashed is what the call moved to the person's Trash, and where it went, so
	// that putting it back can take the same file back out rather than leave a
	// second copy there.
	Trashed []Trashed `json:"trashed,omitempty"`

	n    int
	tree oid
}

// Options configure a Store.
type Options struct {
	// DocumentDiff compares Office snapshots through a sandboxed worker. It
	// must bound its patch to limit bytes. Nil keeps the binary fallback.
	DocumentDiff func(ctx context.Context, path string, before, after []byte, limit int) (patch string, added, removed, omitted int, err error)

	// Dir is where the store lives. It must be somewhere no sandbox opens.
	Dir string
	// Root is the working tree.
	Root string
	// Held lists the absolute paths a session can't change or mustn't reach, which
	// stay out of the store and which no revert writes. It is asked at every walk, as
	// a grant can change them.
	Held func() ([]string, error)
	// Retention bounds what the store keeps. A zero field takes its default.
	Retention Retention
	// Downloaded says whether an open file carries the mark a browser or a mail client
	// leaves on what it saved. It is asked of each document (an Office file or a PDF) at
	// every walk, and of every other file when the walk reads it, so that a state can
	// say where its files came from. Nil means states don't say, and a diff of a turn
	// that changed one can't vouch for it.
	Downloaded func(f *os.File) (bool, error)
	// Trash is where a revert puts a file it takes away, so that the person can
	// still have it. Nil removes them, which only tests and the CLI's eval choose.
	Trash *trash.Trash
}

// DocOrigin is what a walk saw of a document that the store's copy doesn't keep:
// when it was last changed, at the later of its modification and change times, and
// whether it carried a download mark. A turn's diff shows a document from the store,
// so this is what tells whether showing it brings outside content to the model.
type DocOrigin struct {
	Path       string `json:"path"`
	ChangedNs  int64  `json:"changedNs"`
	Downloaded bool   `json:"downloaded,omitempty"`
}

// maxDocOrigins bounds the list a state keeps. A folder with more documents than
// this has states that don't say, which costs a person an approval, never safety.
// A variable so that a test needn't make 500 files.
var maxDocOrigins = 500

// Store is one session's checkpoints.
type Store struct {
	opts    Options
	dir     string
	root    string
	objects map[oid]location // what's known to be stored, which isn't all of it
	packs   map[string]bool  // the packs read so far
	batch   *packWriter      // where a walk is storing things
	stats   map[string]cached
	records []Record
}

// Open opens a store, making it if need be. A run and a revert can each have one
// open on the same directory: lock orders them, and load keeps them agreed.
// Root is the working tree the store keeps.
func (s *Store) Root() string { return s.opts.Root }

func Open(opts Options) (*Store, error) {
	if opts.Dir == "" || opts.Root == "" {
		return nil, errors.New("checkpoint: a store needs a directory and a working tree")
	}
	opts.Retention = opts.Retention.withDefaults()
	s := &Store{opts: opts, dir: opts.Dir, root: opts.Root, objects: map[oid]location{}, packs: map[string]bool{}, stats: map[string]cached{}}
	if err := s.create(); err != nil {
		return nil, fmt.Errorf("checkpoint: %w", err)
	}
	return s, nil
}

// repoConfig makes the directory a repository git can read, with nothing for it to
// obey: no hooks directory, and no filter, helper or path of any kind.
const repoConfig = `[core]
	repositoryformatversion = 1
	bare = true
[extensions]
	objectformat = sha256
`

func (s *Store) create() error {
	if err := os.MkdirAll(filepath.Join(s.dir, "objects"), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(s.dir, refsDir), 0o700); err != nil {
		return err
	}
	// Whatever made the parents, the store is this user's alone.
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return err
	}
	for name, text := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": repoConfig} {
		path := filepath.Join(s.dir, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			if err := writeAtomic(path, []byte(text)); err != nil {
				return err
			}
		}
	}
	return nil
}

// lock waits for the store. Holding it for the length of a revert is what stops a
// tool call changing the tree underneath one: a call waits at its first walk.
func (s *Store) lock(ctx context.Context) (func(), error) {
	f, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: %w", err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("checkpoint: %w", err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// refsDir holds one ref per state, so dropping a state is deleting a file and needs
// nothing else rewritten.
const refsDir = "refs/checkpoints"

func refName(n int) string { return fmt.Sprintf("%010d", n) }

// recordTitle starts a commit's message, and the rest of it is the record.
const recordTitle = "omni checkpoint"

// load reads the states on disk. Another Store on the same directory may have added
// some, so this runs under the lock before anything is decided, and it only reads
// the ones it hasn't seen.
func (s *Store) load() error {
	if err := s.loadPacks(); err != nil {
		return err
	}
	dir := filepath.Join(s.dir, refsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("checkpoint: %w", err)
	}
	have := make(map[int]Record, len(s.records))
	for _, r := range s.records {
		have[r.n] = r
	}
	records := make([]Record, 0, len(entries))
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue // a temporary file from a process that died
		}
		if r, ok := have[n]; ok {
			records = append(records, r)
			continue
		}
		r, err := s.readRecord(filepath.Join(dir, e.Name()), n)
		if err != nil {
			return err
		}
		records = append(records, r)
	}
	slices.SortFunc(records, func(a, b Record) int { return cmp.Compare(a.n, b.n) })
	s.records = records
	return nil
}

func (s *Store) readRecord(path string, n int) (Record, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Record{}, fmt.Errorf("checkpoint: %w", err)
	}
	commit, err := parseOID(strings.TrimSpace(string(raw)))
	if err != nil {
		return Record{}, err
	}
	data, err := s.get(commit, typeCommit)
	if err != nil {
		return Record{}, err
	}
	head, message, ok := strings.Cut(string(data), "\n\n")
	tree, isTree := strings.CutPrefix(head, "tree ")
	if !ok || !isTree {
		return Record{}, fmt.Errorf("checkpoint: state %d is damaged", n)
	}
	tree, _, _ = strings.Cut(tree, "\n")
	var r Record
	if err := json.Unmarshal([]byte(strings.TrimPrefix(message, recordTitle+"\n\n")), &r); err != nil {
		return Record{}, fmt.Errorf("checkpoint: state %d is damaged: %w", n, err)
	}
	if r.tree, err = parseOID(tree); err != nil {
		return Record{}, err
	}
	r.n = n
	return r, nil
}

// add writes a state. It exists once its ref does.
func (s *Store) add(r Record, snap snapshot) (Record, error) {
	next := 1
	if len(s.records) > 0 {
		next = s.records[len(s.records)-1].n + 1
	}
	r.n, r.tree, r.ID, r.Skips, r.AtMs = next, snap.tree, "cp"+strconv.Itoa(next), snap.skipped, time.Now().UnixMilli()
	r.Docs, r.DocsKnown, r.Marked, r.MarkedKnown = nil, false, nil, false
	if s.opts.Downloaded != nil && !snap.docsOver {
		r.Docs, r.DocsKnown = snap.docs, true
	}
	if s.opts.Downloaded != nil && !snap.markedOver {
		r.Marked, r.MarkedKnown = snap.marked, true
	}
	message, err := json.Marshal(r)
	if err != nil {
		return Record{}, err
	}
	commit, err := s.commit(r, message)
	if err != nil {
		return Record{}, fmt.Errorf("checkpoint: %w", err)
	}
	path := filepath.Join(s.dir, refsDir, refName(next))
	if err := writeAtomic(path, []byte(commit.String()+"\n")); err != nil {
		return Record{}, fmt.Errorf("checkpoint: %w", err)
	}
	s.records = append(s.records, r)
	return r, nil
}

// commit writes the commit a state's ref names. It has no parent, as the list of
// refs is the order, and dropping an old state then rewrites nothing newer.
func (s *Store) commit(r Record, message []byte) (oid, error) {
	stamp := strconv.FormatInt(r.AtMs/1000, 10) + " +0000"
	return s.put(typeCommit, []byte("tree "+r.tree.String()+
		"\nauthor omni <omni@localhost> "+stamp+
		"\ncommitter omni <omni@localhost> "+stamp+
		"\n\n"+recordTitle+"\n\n"+string(message)+"\n"))
}

func (s *Store) head() (Record, bool) {
	if len(s.records) == 0 {
		return Record{}, false
	}
	return s.records[len(s.records)-1], true
}

// Before is the walk before a call that may change the tree. The first one sets
// the base, and any after that notice what happened since the last call.
func (s *Store) Before(ctx context.Context, turn event.TurnID, call event.ToolCallID) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return err
	}
	snap, err := s.walk(ctx)
	if err != nil {
		return err
	}
	head, ok := s.head()
	switch {
	case !ok:
		_, err = s.add(Record{Kind: KindBase, Turn: turn, ToolCallID: call}, snap)
	case head.tree != snap.tree:
		_, err = s.add(Record{Kind: KindOutside, Turn: turn, ToolCallID: call}, snap)
	}
	return err
}

// Trashed is a file a call moved to the person's Trash: its path in the working
// tree, with / between names, and where in the Trash it went.
type Trashed struct {
	Path string     `json:"path"`
	Item trash.Kept `json:"item"`
}

// After is the walk after a call. A call that changed nothing leaves no state.
func (s *Store) After(ctx context.Context, turn event.TurnID, call event.ToolCallID) error {
	return s.AfterTrashing(ctx, turn, call, nil)
}

// AfterTrashing is After for a call that moved files to the Trash: the state it
// leaves says where they went. A file outside the working tree isn't kept.
func (s *Store) AfterTrashing(ctx context.Context, turn event.TurnID, call event.ToolCallID, moved []trash.Moved) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return err
	}
	head, ok := s.head()
	if !ok {
		return nil // Before failed, so there's nothing to compare with
	}
	snap, err := s.walk(ctx)
	if err != nil {
		return err
	}
	if head.tree != snap.tree {
		_, err = s.add(Record{Kind: KindCall, Turn: turn, ToolCallID: call, Trashed: s.inTree(moved)}, snap)
	}
	return err
}

// inTree is what of moved was in the working tree, by its path there. A path is
// compared as given and with the tree's links resolved, as a tool resolves them.
func (s *Store) inTree(moved []trash.Moved) []Trashed {
	if len(moved) == 0 {
		return nil
	}
	roots := []string{filepath.Clean(s.root)}
	if r, err := filepath.EvalSymlinks(s.root); err == nil && r != roots[0] {
		roots = append(roots, r)
	}
	var out []Trashed
	for _, m := range moved {
		for _, root := range roots {
			rel, err := filepath.Rel(root, filepath.Clean(m.Abs))
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				continue
			}
			out = append(out, Trashed{Path: filepath.ToSlash(rel), Item: m.Item.Kept()})
			break
		}
	}
	return out
}

// List returns the session's states, oldest first.
func (s *Store) List(ctx context.Context) ([]Record, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	return slices.Clone(s.records), nil
}
