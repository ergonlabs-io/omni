package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	lockWait  = 2 * time.Second
	lockRetry = 5 * time.Millisecond
	// staleTemp is how old a leftover of a write that died has to be before a write
	// clears it away.
	staleTemp = time.Hour

	journalFile = "journal.jsonl"
	indexFile   = "MEMORY.md"
	tempPrefix  = ".tmp-"
)

// Files is a Store over files under omni's home: projects/<id>/memory/<entry>.md. A
// file is replaced whole, by a rename, so a reader sees an entry as it was or as it is,
// and a lock file orders writers, in this process and in others: the daemon writes, and
// so does the CLI, which can't count on there being a daemon.
type Files struct {
	root string
	now  func() time.Time
	mu   sync.Mutex

	// beforeRename is for a test to stop a write after its file is made.
	beforeRename func() error

	wmu       sync.Mutex
	watchers  map[int]func(Change)
	nextWatch int
}

// Change is what a watcher is told: something in a scope's notes changed. Op is
// the journal's word for it: put, forget, accept, reject, purge or expire.
type Change struct {
	Scope Scope
	ID    string
	Op    string
	State State
}

// Watch calls fn after every change this store makes, from the goroutine that made
// it and with no lock held. fn must not block. It reports only this store's changes,
// which are the daemon's own, and a change a person makes in an editor is seen at the
// next read, as everything is. The returned function stops it.
func (f *Files) Watch(fn func(Change)) (stop func()) {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	if f.watchers == nil {
		f.watchers = map[int]func(Change){}
	}
	f.nextWatch++
	id := f.nextWatch
	f.watchers[id] = fn
	return func() {
		f.wmu.Lock()
		defer f.wmu.Unlock()
		delete(f.watchers, id)
	}
}

func (f *Files) notify(c Change) {
	f.wmu.Lock()
	fns := make([]func(Change), 0, len(f.watchers))
	for _, fn := range f.watchers {
		fns = append(fns, fn)
	}
	f.wmu.Unlock()
	for _, fn := range fns {
		fn(c)
	}
}

var _ Store = (*Files)(nil)

// NewFiles returns the store under omniHome.
func NewFiles(omniHome string) *Files { return &Files{root: omniHome, now: time.Now} }

// Dir is where a scope's entries are. It is made when something is written.
func (f *Files) Dir(s Scope) (string, error) {
	if err := s.check(); err != nil {
		return "", err
	}
	return filepath.Join(f.root, "projects", s.ID, "memory"), nil
}

// Catalog is what a scope holds, as of one look.
type Catalog struct {
	Entries []Entry
	// Problems are the files left out, which a person reads and a model never does.
	Problems []string
}

// Warning says what went wrong in a few words, and is empty if nothing did.
func (c Catalog) Warning() string {
	if len(c.Problems) == 0 {
		return ""
	}
	p, more := c.Problems, ""
	if len(p) > maxProblems {
		more = fmt.Sprintf("; and %d more", len(p)-maxProblems)
		p = p[:maxProblems]
	}
	return "could not use some memory files: " + strings.Join(p, "; ") + more
}

// Load reads every entry of a scope. A file that isn't a good entry is a problem, and
// costs the others nothing.
func (f *Files) Load(_ context.Context, s Scope) (Catalog, error) {
	dir, err := f.Dir(s)
	if err != nil {
		return Catalog{}, err
	}
	return f.load(dir, s)
}

func (f *Files) load(dir string, s Scope) (Catalog, error) {
	var c Catalog
	names, err := names(dir)
	if err != nil {
		return c, err
	}
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".md")
		if !ok || name == indexFile || strings.HasPrefix(name, ".") {
			continue
		}
		if !validID.MatchString(id) {
			c.Problems = append(c.Problems, fmt.Sprintf("%q: not a name an entry can have", name))
			continue
		}
		e, err := readEntry(filepath.Join(dir, name), id, s)
		if err != nil {
			c.Problems = append(c.Problems, fmt.Sprintf("%q: %v", name, err))
			continue
		}
		c.Entries = append(c.Entries, e)
	}
	slices.SortFunc(c.Entries, func(a, b Entry) int {
		return cmp.Or(b.Updated.Compare(a.Updated), cmp.Compare(a.ID, b.ID))
	})
	return c, nil
}

// names lists a memory folder. A folder that isn't there is empty, and one that is a
// link is refused: nothing outside the store is followed.
func names(dir string) ([]string, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Name()
	}
	return out, nil
}

// readEntry reads one file, and never follows a link to it. Whoever can write to the
// folder may leave a link or a FIFO there.
func readEntry(path, id string, s Scope) (Entry, error) {
	data, err := readFile(path)
	if err != nil {
		return Entry{}, err
	}
	return unmarshal(data, id, s)
}

func readFile(path string) ([]byte, error) {
	fd, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errors.New("a link, which isn't followed")
		}
		return nil, err
	}
	defer fd.Close()
	info, err := fd.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxFileBytes {
		return nil, fmt.Errorf("over %d bytes", maxFileBytes)
	}
	return io.ReadAll(io.LimitReader(fd, maxFileBytes+1))
}

// List implements Store.
func (f *Files) List(ctx context.Context, s Scope, flt Filter) ([]Entry, error) {
	c, err := f.Load(ctx, s)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range c.Entries {
		if flt.holds(e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// Get implements Store.
func (f *Files) Get(_ context.Context, s Scope, id string) (Entry, error) {
	dir, err := f.Dir(s)
	if err != nil {
		return Entry{}, err
	}
	if !validID.MatchString(id) {
		return Entry{}, fmt.Errorf("%w: %q is not an id", ErrInvalid, id)
	}
	e, err := readEntry(filepath.Join(dir, id+".md"), id, s)
	if errors.Is(err, fs.ErrNotExist) {
		return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return e, err
}

// Put implements Store. e.Created and e.Updated are set here.
func (f *Files) Put(_ context.Context, e Entry) (Entry, error) {
	if err := e.Scope.check(); err != nil {
		return Entry{}, err
	}
	if err := e.check(); err != nil {
		return Entry{}, err
	}
	var out Entry
	err := f.write(e.Scope, func(dir string) (string, string, error) {
		path := filepath.Join(dir, e.ID+".md")
		old, err := readEntry(path, e.ID, e.Scope)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if e.Version != "" {
				return "", "", fmt.Errorf("%w: %s is gone", ErrConflict, e.ID)
			}
			c, err := f.load(dir, e.Scope)
			if err != nil {
				return "", "", err
			}
			if len(c.Entries) >= MaxEntries {
				return "", "", ErrFull
			}
			e.Created = f.now().UTC().Truncate(time.Second)
		case err != nil:
			// A file that can't be read is not for a write to cover over.
			return "", "", fmt.Errorf("%s can't be replaced: %w", e.ID, err)
		case e.Version != old.Version:
			return "", "", fmt.Errorf("%w: %s", ErrConflict, e.ID)
		default:
			e.Created = old.Created
		}
		e.Updated = f.now().UTC().Truncate(time.Second)
		data := marshal(e)
		e.Version = versionOf(data)
		out = e
		return path, string(data), nil
	}, func(by string) journalEntry {
		return journalEntry{Op: "put", ID: e.ID, State: e.State, By: e.Origin.Writer, Session: e.Origin.Session, Tainted: e.Origin.Tainted}
	})
	return out, err
}

// Forget implements Store: it archives.
func (f *Files) Forget(ctx context.Context, s Scope, id, why, by string) error {
	_, err := f.transition(ctx, s, id, "forget", why, by, func(e *Entry) error {
		e.State = Archived
		return nil
	})
	return err
}

// Accept makes a pending entry active, for a person who has read it. It is the only
// way an entry from a tainted session becomes active.
func (f *Files) Accept(ctx context.Context, s Scope, id, by string) (Entry, error) {
	if by == "" {
		return Entry{}, fmt.Errorf("%w: accepting is somebody's", ErrInvalid)
	}
	return f.transition(ctx, s, id, "accept", "", by, func(e *Entry) error {
		if e.State != Pending {
			return fmt.Errorf("%w: %s is %s, not pending", ErrInvalid, e.ID, e.State)
		}
		e.State = Active
		if e.Origin.Tainted {
			e.Origin.AcceptedBy = by
		}
		return nil
	})
}

// Reject archives a pending entry a person has read and doesn't want.
func (f *Files) Reject(ctx context.Context, s Scope, id, by string) error {
	_, err := f.transition(ctx, s, id, "reject", "", by, func(e *Entry) error {
		if e.State != Pending {
			return fmt.Errorf("%w: %s is %s, not pending", ErrInvalid, e.ID, e.State)
		}
		e.State = Archived
		return nil
	})
	return err
}

// Purge deletes an entry for good. A person's action only: nothing a session can call
// reaches it.
func (f *Files) Purge(_ context.Context, s Scope, id, by string) error {
	if !validID.MatchString(id) {
		return fmt.Errorf("%w: %q is not an id", ErrInvalid, id)
	}
	return f.write(s, func(dir string) (string, string, error) {
		path := filepath.Join(dir, id+".md")
		if _, err := os.Lstat(path); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", "", fmt.Errorf("%w: %s", ErrNotFound, id)
			}
			return "", "", err
		}
		if err := os.Remove(path); err != nil {
			return "", "", err
		}
		return "", "", nil
	}, func(string) journalEntry { return journalEntry{Op: "purge", ID: id, By: by} })
}

// Sweep archives the pending entries nobody acted on in PendingTTL, and says which.
func (f *Files) Sweep(ctx context.Context, s Scope) ([]string, error) {
	c, err := f.Load(ctx, s)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, e := range c.Entries {
		if !e.Expired(f.now()) {
			continue
		}
		_, err := f.transition(ctx, s, e.ID, "expire", "nobody accepted it in time", "omni", func(e *Entry) error {
			if !e.Expired(f.now()) {
				return fmt.Errorf("%w: changed", ErrConflict)
			}
			e.State = Archived
			return nil
		})
		if err == nil {
			gone = append(gone, e.ID)
		}
	}
	return gone, nil
}

// transition changes an entry that is on disk, without touching its words.
func (f *Files) transition(_ context.Context, s Scope, id, op, why, by string, change func(*Entry) error) (Entry, error) {
	if err := s.check(); err != nil {
		return Entry{}, err
	}
	if !validID.MatchString(id) {
		return Entry{}, fmt.Errorf("%w: %q is not an id", ErrInvalid, id)
	}
	var out Entry
	err := f.write(s, func(dir string) (string, string, error) {
		path := filepath.Join(dir, id+".md")
		e, err := readEntry(path, id, s)
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		if err != nil {
			return "", "", fmt.Errorf("%s can't be changed: %w", id, err)
		}
		if err := change(&e); err != nil {
			return "", "", err
		}
		e.Updated = f.now().UTC().Truncate(time.Second)
		data := marshal(e)
		e.Version = versionOf(data)
		out = e
		return path, string(data), nil
	}, func(string) journalEntry {
		return journalEntry{Op: op, ID: id, State: out.State, By: by, Why: why}
	})
	return out, err
}

// Index implements Store.
func (f *Files) Index(ctx context.Context, scopes []Scope, maxBytes int) (string, error) {
	b, err := f.Block(ctx, scopes, maxBytes)
	return b.Text, err
}

// Block is Index with what the loop reports: how much it holds, and which files were
// left out. Only active entries are in it, whatever else is on disk.
func (f *Files) Block(ctx context.Context, scopes []Scope, maxBytes int) (Block, error) {
	var entries []Entry
	var problems []string
	for _, s := range scopes {
		c, err := f.Load(ctx, s)
		if err != nil {
			return Block{}, err
		}
		for _, e := range c.Entries {
			if e.State == Active {
				entries = append(entries, e)
			}
		}
		problems = append(problems, c.Problems...)
	}
	slices.SortStableFunc(entries, func(a, b Entry) int { return b.Updated.Compare(a.Updated) })
	out := renderBlock(entries, maxBytes)
	out.Warning = Catalog{Problems: problems}.Warning()
	return out, nil
}

// journalEntry is a line of the journal: the audit trail of the store's changes.
type journalEntry struct {
	AtMs    int64  `json:"atMs"`
	Op      string `json:"op"` // put, forget, accept, reject, purge, expire
	ID      string `json:"id"`
	State   State  `json:"state,omitempty"`
	By      string `json:"by,omitempty"`
	Session string `json:"session,omitempty"`
	Tainted bool   `json:"tainted,omitempty"`
	Why     string `json:"why,omitempty"`
}

// write runs one change under the lock. change returns the file to replace and what to
// put in it, or nothing for no file. The journal line is written before the change is
// made visible, so the audit trail can only be ahead of the files, never behind them.
func (f *Files) write(s Scope, change func(dir string) (path, data string, err error), line func(by string) journalEntry) error {
	dir, err := f.Dir(s)
	if err != nil {
		return err
	}
	var done *Change
	defer func() {
		if done != nil {
			f.notify(*done)
		}
	}()
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	unlock, err := lock(filepath.Join(dir, ".lock"))
	if err != nil {
		return err
	}
	defer unlock()

	path, data, err := change(dir)
	if err != nil {
		return err
	}
	j := line("")
	j.AtMs = f.now().UnixMilli()
	if err := appendJournal(dir, j); err != nil {
		return err
	}
	if path != "" {
		if err := f.replace(dir, path, data); err != nil {
			return err
		}
	}
	f.sweepTemps(dir)
	f.regenerate(dir, s)
	done = &Change{Scope: s, ID: j.ID, Op: j.Op, State: j.State}
	return nil
}

// replace writes a file whole: to a temporary one, which is flushed, and then renamed
// over it. A crash leaves the old file or the new one, and at most a temporary file,
// which nothing reads.
func (f *Files) replace(dir, path, data string) error {
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.WriteString(data); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if f.beforeRename != nil {
		if err := f.beforeRename(); err != nil {
			return err // left behind, as a crash would
		}
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func appendJournal(dir string, j journalEntry) error {
	line, err := json.Marshal(j)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, journalFile)
	fd, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer fd.Close()
	if _, err := fd.Write(append(line, '\n')); err != nil {
		return err
	}
	return fd.Sync()
}

// Journal is the journal's lines, oldest first.
func (f *Files) Journal(s Scope) ([]string, error) {
	dir, err := f.Dir(s)
	if err != nil {
		return nil, err
	}
	data, err := readFileLimit(filepath.Join(dir, journalFile), 8<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n"), nil
}

func readFileLimit(path string, limit int64) ([]byte, error) {
	fd, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	return io.ReadAll(io.LimitReader(fd, limit))
}

// sweepTemps removes what a write that died left.
func (f *Files) sweepTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), tempPrefix) {
			continue
		}
		if info, err := e.Info(); err == nil && f.now().Sub(info.ModTime()) > staleTemp {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// regenerate writes MEMORY.md, the index a person can read. Nothing reads it back:
// it is made from the entries, and so can't be a way in. A failure to write it costs
// nobody anything.
func (f *Files) regenerate(dir string, s Scope) {
	c, err := f.load(dir, s)
	if err != nil {
		return
	}
	var active, pending []Entry
	for _, e := range c.Entries {
		switch e.State {
		case Active:
			active = append(active, e)
		case Pending:
			pending = append(pending, e)
		}
	}
	var b strings.Builder
	b.WriteString("# Memory\n\nMade by omni from the files here. Edit the entries, not this.\n\n")
	for _, e := range active {
		fmt.Fprintf(&b, "- [%s](%s.md): %s\n", e.Title, e.ID, e.Hook)
	}
	if len(pending) > 0 {
		b.WriteString("\nWaiting for a person to accept:\n\n")
		for _, e := range pending {
			fmt.Fprintf(&b, "- [%s](%s.md)\n", e.Title, e.ID)
		}
	}
	_ = f.replace(dir, filepath.Join(dir, indexFile), b.String())
}

// lock takes the lock file, and waits a little for another writer to let go.
func lock(path string) (func(), error) {
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	deadline := time.Now().Add(lockWait)
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { syscall.Close(fd) }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			syscall.Close(fd)
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, errors.New("memory: another writer holds the store")
			}
			return nil, err
		}
		time.Sleep(lockRetry)
	}
}
