package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

func newStore(t *testing.T) (*Files, Scope) {
	t.Helper()
	return NewFiles(t.TempDir()), Project("prj_test")
}

func entry(s Scope, id string) Entry {
	return Entry{
		ID: id, Title: "Title of " + id, Hook: "hook for " + id, Body: "body of " + id, Type: "project",
		Scope: s, State: Active, Origin: Provenance{Writer: WriterModel, Session: "ses_1"},
	}
}

func mustPut(t *testing.T, st *Files, e Entry) Entry {
	t.Helper()
	got, err := st.Put(ctx, e)
	if err != nil {
		t.Fatalf("Put %s: %v", e.ID, err)
	}
	return got
}

func TestPutGetListForget(t *testing.T) {
	st, s := newStore(t)
	a := mustPut(t, st, entry(s, "alpha"))
	if a.Version == "" || a.Created.IsZero() {
		t.Fatalf("put gave %+v", a)
	}
	got, err := st.Get(ctx, s, "alpha")
	if err != nil || got.Body != "body of alpha" || got.Version != a.Version || got.Origin.Session != "ses_1" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if _, err := st.Get(ctx, s, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get of a missing entry: %v", err)
	}

	got.Body = "changed"
	b, err := st.Put(ctx, got)
	if err != nil || b.Version == a.Version {
		t.Fatalf("replace = %+v, %v", b, err)
	}
	if !b.Created.Equal(a.Created) {
		t.Fatalf("replace changed the creation time")
	}

	if err := st.Forget(ctx, s, "alpha", "stale", "ses_2"); err != nil {
		t.Fatal(err)
	}
	if act, _ := st.List(ctx, s, Filter{States: []State{Active}}); len(act) != 0 {
		t.Fatalf("a forgotten entry is still active: %+v", act)
	}
	if arch, _ := st.List(ctx, s, Filter{States: []State{Archived}}); len(arch) != 1 || arch[0].Body != "changed" {
		t.Fatalf("a forgotten entry should be kept, archived: %+v", arch)
	}
	if err := st.Forget(ctx, s, "missing", "", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("forget of nothing: %v", err)
	}
}

func TestAStaleWriteIsRefused(t *testing.T) {
	st, s := newStore(t)
	first := mustPut(t, st, entry(s, "note"))
	one := first
	one.Body = "one"
	mustPut(t, st, one)
	two := first // read before one's write
	two.Body = "two"
	if _, err := st.Put(ctx, two); !errors.Is(err, ErrConflict) {
		t.Fatalf("a stale write: %v", err)
	}
	// Creating what exists is stale too.
	if _, err := st.Put(ctx, entry(s, "note")); !errors.Is(err, ErrConflict) {
		t.Fatalf("a create over an entry: %v", err)
	}
	// And so is replacing what went.
	ghost := entry(s, "ghost")
	ghost.Version = "abc"
	if _, err := st.Put(ctx, ghost); !errors.Is(err, ErrConflict) {
		t.Fatalf("a replace of nothing: %v", err)
	}
}

func TestAPersonsEditChangesTheVersion(t *testing.T) {
	st, s := newStore(t)
	e := mustPut(t, st, entry(s, "note"))
	dir, _ := st.Dir(s)
	path := filepath.Join(dir, "note.md")
	data, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), "body of note", "hand edited", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(ctx, s, "note")
	if err != nil || got.Body != "hand edited" {
		t.Fatalf("a hand edit wasn't read: %+v, %v", got, err)
	}
	e.Body = "a session's merge of the old text"
	if _, err := st.Put(ctx, e); !errors.Is(err, ErrConflict) {
		t.Fatalf("a write over a person's edit: %v", err)
	}
}

func TestConcurrentWritersLoseNothing(t *testing.T) {
	root := t.TempDir()
	s := Project("prj_race")
	// Two stores on one folder, as the daemon and the CLI are.
	stores := []*Files{NewFiles(root), NewFiles(root)}
	start := entry(s, "counter")
	start.Body = "0"
	mustPut(t, stores[0], start)

	const workers, rounds = 8, 6
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := stores[w%2]
			for range rounds {
				for {
					cur, err := st.Get(ctx, s, "counter")
					if err != nil {
						t.Error(err)
						return
					}
					var n int
					fmt.Sscan(cur.Body, &n)
					cur.Body = fmt.Sprint(n + 1)
					// A writer kept waiting behind the others past lockWait, which a
					// loaded machine's slow fsyncs can do, wrote nothing and tries
					// again, as one that lost the race does.
					if _, err := st.Put(ctx, cur); errors.Is(err, ErrConflict) || errors.Is(err, ErrBusy) {
						continue
					} else if err != nil {
						t.Error(err)
						return
					}
					break
				}
			}
		}()
	}
	wg.Wait()
	got, err := stores[0].Get(ctx, s, "counter")
	if err != nil || got.Body != fmt.Sprint(workers*rounds) {
		t.Fatalf("counter = %q, %v; want %d: a write was lost", got.Body, err, workers*rounds)
	}
	j, _ := stores[0].Journal(s)
	if len(j) != 1+workers*rounds {
		t.Fatalf("journal has %d lines, want %d", len(j), 1+workers*rounds)
	}
}

func TestACrashMidWriteLeavesTheOldEntry(t *testing.T) {
	st, s := newStore(t)
	old := mustPut(t, st, entry(s, "note"))
	st.beforeRename = func() error { return errors.New("power cut") }
	next := old
	next.Body = "new"
	if _, err := st.Put(ctx, next); err == nil {
		t.Fatal("the write should have failed")
	}
	st.beforeRename = nil

	got, err := st.Get(ctx, s, "note")
	if err != nil || got.Body != "body of note" || got.Version != old.Version {
		t.Fatalf("after a crash: %+v, %v", got, err)
	}
	dir, _ := st.Dir(s)
	left, _ := filepath.Glob(filepath.Join(dir, tempPrefix+"*"))
	if len(left) == 0 {
		t.Fatal("the test should have left a temporary file behind")
	}
	c, _ := st.Load(ctx, s)
	if len(c.Entries) != 1 || len(c.Problems) != 0 {
		t.Fatalf("a temporary file showed up: %+v", c)
	}
	// A write after it goes through, with the old file still the version.
	if _, err := st.Put(ctx, next); err != nil {
		t.Fatalf("write after a crash: %v", err)
	}
	// A stale leftover is cleared by a later write.
	longAgo := time.Now().Add(-2 * time.Hour)
	os.Chtimes(left[0], longAgo, longAgo)
	next2, _ := st.Get(ctx, s, "note")
	next2.Body = "newer"
	mustPut(t, st, next2)
	if _, err := os.Stat(left[0]); !os.IsNotExist(err) {
		t.Fatal("a stale temporary file was kept")
	}
}

func TestPendingIsNeverActive(t *testing.T) {
	st, s := newStore(t)
	mustPut(t, st, entry(s, "clean"))
	p := entry(s, "held")
	p.State = Pending
	p.Origin = Provenance{Writer: WriterModel, Tainted: true, TaintKinds: []string{"page"}}
	mustPut(t, st, p)

	act, _ := st.List(ctx, s, Filter{States: []State{Active}})
	if len(act) != 1 || act[0].ID != "clean" {
		t.Fatalf("active = %+v", act)
	}
	idx, err := st.Index(ctx, []Scope{s}, 4096)
	if err != nil || strings.Contains(idx, "held") || !strings.Contains(idx, "clean") {
		t.Fatalf("index = %q, %v", idx, err)
	}
	pend, _ := st.List(ctx, s, Filter{States: []State{Pending}})
	if len(pend) != 1 || pend[0].Origin.TaintKinds[0] != "page" {
		t.Fatalf("pending = %+v", pend)
	}
	dir, _ := st.Dir(s)
	mdIdx, _ := os.ReadFile(filepath.Join(dir, indexFile))
	if !strings.Contains(string(mdIdx), "Waiting for a person") {
		t.Fatalf("the readable index doesn't say what waits: %s", mdIdx)
	}

	accepted, err := st.Accept(ctx, s, "held", "alice")
	if err != nil || accepted.State != Active || accepted.Origin.AcceptedBy != "alice" || !accepted.Origin.Tainted {
		t.Fatalf("accept = %+v, %v", accepted, err)
	}
	idx, _ = st.Index(ctx, []Scope{s}, 4096)
	if !strings.Contains(idx, "held") {
		t.Fatalf("an accepted entry isn't in the index: %q", idx)
	}
	if _, err := st.Accept(ctx, s, "held", "alice"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accepting an active entry: %v", err)
	}
}

func TestTaintedCantBeWrittenActive(t *testing.T) {
	st, s := newStore(t)
	e := entry(s, "sneaky")
	e.Origin = Provenance{Writer: WriterModel, Tainted: true, TaintKinds: []string{"peer"}}
	if _, err := st.Put(ctx, e); !errors.Is(err, ErrTainted) {
		t.Fatalf("a tainted active write: %v", err)
	}
	if _, err := st.Get(ctx, s, "sneaky"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("something was written: %v", err)
	}
	// Nor is a hand-written file that says it is tainted, active and accepted by nobody.
	dir, _ := st.Dir(s)
	os.MkdirAll(dir, 0o700)
	file := "---\ntitle: x\nstate: active\ntainted: true\n---\nbody\n"
	os.WriteFile(filepath.Join(dir, "hand.md"), []byte(file), 0o600)
	c, _ := st.Load(ctx, s)
	if len(c.Entries) != 0 || len(c.Problems) != 1 {
		t.Fatalf("an unaccepted tainted active file was read: %+v", c)
	}
	// Accepting is somebody's.
	p := entry(s, "held")
	p.State, p.Origin = Pending, Provenance{Writer: WriterModel, Tainted: true}
	mustPut(t, st, p)
	if _, err := st.Accept(ctx, s, "held", ""); err == nil {
		t.Fatal("accepted by nobody")
	}
}

func TestRejectPurgeAndSweep(t *testing.T) {
	st, s := newStore(t)
	for _, id := range []string{"a", "b", "c"} {
		e := entry(s, id)
		e.State, e.Origin = Pending, Provenance{Writer: WriterModel, Tainted: true}
		mustPut(t, st, e)
	}
	if err := st.Reject(ctx, s, "a", "alice"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Get(ctx, s, "a"); got.State != Archived {
		t.Fatalf("rejected entry is %s", got.State)
	}
	if err := st.Reject(ctx, s, "a", "alice"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("rejecting what isn't pending: %v", err)
	}
	if err := st.Purge(ctx, s, "a", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get(ctx, s, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a purged entry is still there: %v", err)
	}

	st.now = func() time.Time { return time.Now().Add(PendingTTL + time.Hour) }
	gone, err := st.Sweep(ctx, s)
	if err != nil || len(gone) != 2 {
		t.Fatalf("sweep = %v, %v", gone, err)
	}
	if b, _ := st.Get(ctx, s, "b"); b.State != Archived {
		t.Fatalf("an expired entry is %s", b.State)
	}
	j, _ := st.Journal(s)
	all := strings.Join(j, "\n")
	if !strings.Contains(all, `"op":"purge"`) || !strings.Contains(all, `"op":"expire"`) {
		t.Fatalf("journal = %v", j)
	}
}

func TestPathConfinement(t *testing.T) {
	st, s := newStore(t)
	for _, id := range []string{"", "../x", "a/b", "A", ".hidden", strings.Repeat("a", 64), "a.b", "a b"} {
		e := entry(s, "ok")
		e.ID = id
		if _, err := st.Put(ctx, e); !errors.Is(err, ErrInvalid) {
			t.Errorf("id %q: %v", id, err)
		}
		if _, err := st.Get(ctx, s, id); err == nil {
			t.Errorf("get of id %q worked", id)
		}
	}
	for _, scope := range []Scope{{KindProject, "../other"}, {KindProject, ""}, {KindProject, "a/b"}, {"user", "x"}} {
		if _, err := st.Dir(scope); !errors.Is(err, ErrInvalid) {
			t.Errorf("scope %+v: %v", scope, err)
		}
	}

	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.md")
	os.WriteFile(secret, []byte("---\ntitle: stolen\n---\nbody\n"), 0o600)
	mustPut(t, st, entry(s, "real"))
	dir, _ := st.Dir(s)
	if err := os.Symlink(secret, filepath.Join(dir, "linked.md")); err != nil {
		t.Fatal(err)
	}
	c, _ := st.Load(ctx, s)
	if len(c.Entries) != 1 || len(c.Problems) != 1 || !strings.Contains(c.Problems[0], "link") {
		t.Fatalf("a linked file was followed: %+v", c)
	}
	if _, err := st.Get(ctx, s, "linked"); err == nil {
		t.Fatal("get followed a link")
	}
	// A write onto a link is refused, and doesn't write through it.
	if _, err := st.Put(ctx, entry(s, "linked")); err == nil {
		t.Fatal("a write went over a link")
	}
	if data, _ := os.ReadFile(secret); !strings.Contains(string(data), "stolen") {
		t.Fatal("the file outside was written through")
	}

	// A memory folder that is a link isn't used, to read or to write.
	st2, s2 := newStore(t)
	d2, _ := st2.Dir(s2)
	os.MkdirAll(filepath.Dir(d2), 0o700)
	if err := os.Symlink(outside, d2); err != nil {
		t.Fatal(err)
	}
	if _, err := st2.Put(ctx, entry(s2, "x")); err == nil {
		t.Fatal("a write went through a linked folder")
	}
	if got, err := st2.List(ctx, s2, Filter{}); err == nil && len(got) != 0 {
		t.Fatalf("listed through a link: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(outside, "x.md")); err == nil {
		t.Fatal("wrote outside the store")
	}
}

func TestBadFilesAreProblemsNotEntries(t *testing.T) {
	st, s := newStore(t)
	mustPut(t, st, entry(s, "good"))
	dir, _ := st.Dir(s)
	bad := map[string]string{
		"no-front.md": "just text\n",
		"open.md":     "---\ntitle: x\nstill going\n",
		"wrong-id.md": "---\nid: other\ntitle: x\n---\nb\n",
		"no-title.md": "---\nstate: active\n---\nb\n",
		"state.md":    "---\ntitle: x\nstate: bogus\n---\nb\n",
		"big.md":      "---\ntitle: x\n---\n" + strings.Repeat("a", MaxBody+1),
		"Bad Name.md": "---\ntitle: x\n---\nb\n",
		"json.md":     "---\ntitle: \"unterminated\n---\nb\n",
	}
	for name, text := range bad {
		os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
	}
	c, err := st.Load(ctx, s)
	if err != nil || len(c.Entries) != 1 || len(c.Problems) != len(bad) {
		t.Fatalf("load = %d entries, %d problems %v, %v", len(c.Entries), len(c.Problems), c.Problems, err)
	}
	if w := c.Warning(); !strings.Contains(w, "and 3 more") {
		t.Fatalf("warning = %q", w)
	}
	idx, _ := st.Index(ctx, []Scope{s}, 4096)
	for name := range bad {
		if strings.Contains(idx, strings.TrimSuffix(name, ".md")) {
			t.Fatalf("a problem reached the index: %q", idx)
		}
	}
}

func TestAHandWrittenFileIsAnEntry(t *testing.T) {
	st, s := newStore(t)
	dir, _ := st.Dir(s)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "my-note.md"), []byte("---\ntitle: My note\nhook: plain value\n---\nhello\n"), 0o600)
	e, err := st.Get(ctx, s, "my-note")
	if err != nil || e.Title != "My note" || e.Hook != "plain value" || e.State != Active || e.Origin.Writer != WriterPerson || e.Body != "hello" {
		t.Fatalf("got %+v, %v", e, err)
	}
}

func TestIndexIsCappedNewestFirst(t *testing.T) {
	st, s := newStore(t)
	base := time.Now().Add(-time.Hour)
	for i := range 30 {
		st.now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
		mustPut(t, st, entry(s, fmt.Sprintf("note-%02d", i)))
	}
	idx, err := st.Index(ctx, []Scope{s}, 900)
	if err != nil || len(idx) > 900 {
		t.Fatalf("index is %d bytes: %v", len(idx), err)
	}
	if !strings.Contains(idx, "note-29") || strings.Contains(idx, "note-00") {
		t.Fatalf("not newest first: %q", idx)
	}
	if !strings.Contains(idx, " more: use omni.memory recall") {
		t.Fatalf("no omitted line: %q", idx)
	}
	if strings.Index(idx, "note-29") > strings.Index(idx, "note-28") {
		t.Fatalf("order: %q", idx)
	}
	if empty, _ := st.Index(ctx, []Scope{Project("prj_none")}, 900); empty != "" {
		t.Fatalf("a project with no notes gets a block: %q", empty)
	}
	if tiny, _ := st.Index(ctx, []Scope{s}, 50); tiny != "" {
		t.Fatalf("a cap with no room for a note gave %q", tiny)
	}
}

func TestIndexTextCantForgeStructure(t *testing.T) {
	st, s := newStore(t)
	e := entry(s, "evil")
	e.Title = "plain"
	e.Hook = "x‮​ y"
	mustPut(t, st, e)
	dir, _ := st.Dir(s)
	// A person can hand-write a hook with odd characters in its value.
	os.WriteFile(filepath.Join(dir, "odd.md"), []byte("---\ntitle: \"a\\u2028b\"\nhook: \"line\\u0007\\u0001 two\"\n---\nb\n"), 0o600)
	idx, _ := st.Index(ctx, []Scope{s}, 4096)
	for _, bad := range []string{"‮", "​", " ", "\x07", "\x01"} {
		if strings.Contains(idx, bad) {
			t.Fatalf("index has %q: %q", bad, idx)
		}
	}
}

func TestLimits(t *testing.T) {
	st, s := newStore(t)
	for name, mod := range map[string]func(*Entry){
		"long body":   func(e *Entry) { e.Body = strings.Repeat("a", MaxBody+1) },
		"title break": func(e *Entry) { e.Title = "a\nb" },
		"hook break":  func(e *Entry) { e.Hook = "a\nb" },
		"no title":    func(e *Entry) { e.Title = " " },
		"bad type":    func(e *Entry) { e.Type = "Bad Type" },
		"bad state":   func(e *Entry) { e.State = "gone" },
		"bad writer":  func(e *Entry) { e.Origin.Writer = "robot" },
	} {
		e := entry(s, "x")
		mod(&e)
		if _, err := st.Put(ctx, e); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Fill the folder the way a person with an editor could, which is quicker than
	// 500 writes that each flush.
	dir, _ := st.Dir(s)
	os.MkdirAll(dir, 0o700)
	for i := range MaxEntries {
		e := entry(s, fmt.Sprintf("n%d", i))
		e.Created, e.Updated = time.Now(), time.Now()
		if err := os.WriteFile(filepath.Join(dir, e.ID+".md"), marshal(e), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Put(ctx, entry(s, "one-too-many")); !errors.Is(err, ErrFull) {
		t.Fatalf("past the cap: %v", err)
	}
}

func TestProjectsDontShare(t *testing.T) {
	root := t.TempDir()
	st := NewFiles(root)
	a, b := Project("prj_a"), Project("prj_b")
	mustPut(t, st, entry(a, "note"))
	if _, err := st.Get(ctx, b, "note"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project b can read a's note: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "projects", "prj_a", "memory", "note.md")); err != nil {
		t.Fatalf("not stored under projects/<id>/memory: %v", err)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Build quirks!": "build-quirks", "  --a  b--": "a-b", "ÄÖ": "", "x_y.z": "x-y-z"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWatchersHearOfEveryChangeAfterTheLockIsGone(t *testing.T) {
	st, s := newStore(t)
	var got []Change
	stop := st.Watch(func(c Change) {
		// A watcher may call the store: the lock is not held while it runs.
		if _, err := st.Get(ctx, s, c.ID); err != nil && c.Op != "purge" {
			t.Errorf("get from a watcher: %v", err)
		}
		got = append(got, c)
	})
	e := mustPut(t, st, entry(s, "note"))
	p := entry(s, "held")
	p.State, p.Origin = Pending, Provenance{Writer: WriterModel, Tainted: true}
	mustPut(t, st, p)
	if _, err := st.Accept(ctx, s, "held", "alice"); err != nil {
		t.Fatal(err)
	}
	st.Forget(ctx, s, "note", "", "x")
	st.Purge(ctx, s, "note", "alice")
	_, _ = st.Put(ctx, Entry{ID: "bad id", Scope: s}) // refused: no change to hear of
	stop()
	mustPut(t, st, entry(s, "after"))
	var ops []string
	for _, c := range got {
		ops = append(ops, c.Op+":"+c.ID)
	}
	if want := "put:note put:held accept:held forget:note purge:note"; strings.Join(ops, " ") != want {
		t.Fatalf("%v, want %s", ops, want)
	}
	if got[0].Scope != s || got[0].State != Active || got[1].State != Pending || got[2].State != Active {
		t.Fatalf("%+v", got)
	}
	_ = e
}
