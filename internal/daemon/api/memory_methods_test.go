package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/peer"
)

// memoryPerson is a harness where the person's client is at a terminal, with a project
// that holds one pending note a tainted session wrote and one active note.
type memoryPerson struct {
	h       *harness
	f       *fakePeers
	store   *memory.Files
	project event.ProjectID
	c       *Client
}

func newMemoryPerson(t *testing.T) memoryPerson {
	t.Helper()
	h, f := terminalHarness(t)
	store := memory.NewFiles(h.home)
	h.srv.cfg.Memory = store
	stop := store.Watch(h.srv.memoryChanged)
	t.Cleanup(stop)
	c := h.client("person")
	s := h.session(c, "s")
	m := memoryPerson{h: h, f: f, store: store, project: s.ProjectID, c: c}
	scope := memory.Project(string(s.ProjectID))
	put := func(e memory.Entry) {
		t.Helper()
		e.Scope = scope
		if _, err := store.Put(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	put(memory.Entry{ID: "kept", Title: "Kept note", Hook: "a hook", Body: "kept body", Type: "project", State: memory.Active,
		Origin: memory.Provenance{Writer: memory.WriterModel, Session: "ses_clean"}})
	put(memory.Entry{ID: "held", Title: "Held note", Hook: "from a page", Body: "held body", Type: "feedback", State: memory.Pending,
		Origin: memory.Provenance{Writer: memory.WriterModel, Session: "ses_tainted", Tainted: true, TaintKinds: []string{"page"}}})
	return m
}

func (m memoryPerson) ref() MemoryRef { return MemoryRef{ProjectID: m.project} }

func (m memoryPerson) state(t *testing.T, id string) memory.State {
	t.Helper()
	e, err := m.store.Get(context.Background(), memory.Project(string(m.project)), id)
	if err != nil {
		return "gone"
	}
	return e.State
}

func TestMemoryListShowsWhoWroteWhatAndWhatTaintedIt(t *testing.T) {
	m := newMemoryPerson(t)
	got := rpc[ListMemoryResult](t, m.c, "memory.list", ListMemoryParams{MemoryRef: m.ref()})
	if got.ProjectID != m.project || len(got.Notes) != 2 || got.Problems == nil {
		t.Fatalf("%+v", got)
	}
	byID := map[string]MemoryNote{}
	for _, n := range got.Notes {
		byID[n.ID] = n
	}
	held := byID["held"]
	if held.State != "pending" || !held.Tainted || len(held.TaintKinds) != 1 || held.TaintKinds[0] != "page" || held.Session != "ses_tainted" ||
		held.Writer != "model" || held.ExpiresAtMs <= held.UpdatedAtMs || held.Body != "held body" || held.Version == "" {
		t.Fatalf("%+v", held)
	}
	if kept := byID["kept"]; kept.State != "active" || kept.Tainted || kept.ExpiresAtMs != 0 {
		t.Fatalf("%+v", kept)
	}

	pending := rpc[ListMemoryResult](t, m.c, "memory.list", ListMemoryParams{MemoryRef: m.ref(), States: []string{"pending"}})
	if len(pending.Notes) != 1 || pending.Notes[0].ID != "held" {
		t.Fatalf("%+v", pending)
	}
	if typed := rpc[ListMemoryResult](t, m.c, "memory.list", ListMemoryParams{MemoryRef: m.ref(), Type: "project"}); len(typed.Notes) != 1 {
		t.Fatalf("%+v", typed)
	}
	one := rpc[MemoryResult](t, m.c, "memory.get", GetMemoryParams{MemoryRef: m.ref(), ID: "held"})
	if one.Note.ID != "held" {
		t.Fatalf("%+v", one)
	}
	refused(t, m.c, "memory.get", GetMemoryParams{MemoryRef: m.ref(), ID: "nope"}, CodeNotFound)
	refused(t, m.c, "memory.list", ListMemoryParams{MemoryRef: MemoryRef{ProjectID: "prj_other"}}, CodeNotFound)
	refused(t, m.c, "memory.list", ListMemoryParams{}, CodeInvalidParams)

	// By a path the project holds.
	byPath := rpc[ListMemoryResult](t, m.c, "memory.list", ListMemoryParams{MemoryRef: MemoryRef{Path: m.h.home + "/work/s"}})
	if byPath.ProjectID != m.project || len(byPath.Notes) != 2 {
		t.Fatalf("%+v", byPath)
	}
}

func TestAPersonAtATerminalAcceptsAPendingNote(t *testing.T) {
	m := newMemoryPerson(t)
	decide := DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryAccept}

	// Without a token nobody accepts, and nothing changes.
	refused(t, m.c, "memory.decide", decide, CodeNotPermitted)
	if m.state(t, "held") != memory.Pending {
		t.Fatal("a note was accepted with no token")
	}

	decide.Token = tokenOf(t, m.c)
	got := rpc[MemoryResult](t, m.c, "memory.decide", decide)
	if got.Note.State != "active" || got.Note.AcceptedBy == "" || !got.Note.Tainted || got.Note.ExpiresAtMs != 0 {
		t.Fatalf("%+v", got)
	}
	block, _ := m.store.Block(context.Background(), []memory.Scope{memory.Project(string(m.project))}, 4096)
	if !strings.Contains(block.Text, "held") {
		t.Fatalf("an accepted note isn't in the index: %s", block.Text)
	}
	// Accepting it again is not a thing.
	refused(t, m.c, "memory.decide", decide, CodeInvalidParams)
}

func TestRejectingAndPurging(t *testing.T) {
	m := newMemoryPerson(t)
	token := tokenOf(t, m.c)
	got := rpc[MemoryResult](t, m.c, "memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryReject, Token: token})
	if got.Note.State != "archived" {
		t.Fatalf("%+v", got)
	}
	purged := rpc[MemoryResult](t, m.c, "memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryPurge, Token: token})
	if purged.Note.ID != "held" || m.state(t, "held") != "gone" {
		t.Fatalf("%+v, %s", purged, m.state(t, "held"))
	}
	refused(t, m.c, "memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryPurge, Token: token}, CodeNotFound)
	refused(t, m.c, "memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "kept", Action: "wipe", Token: token}, CodeInvalidParams)
}

func TestAPersonEditsForgetsAndWritesNotes(t *testing.T) {
	m := newMemoryPerson(t)
	token := tokenOf(t, m.c)
	cur := rpc[MemoryResult](t, m.c, "memory.get", GetMemoryParams{MemoryRef: m.ref(), ID: "kept"}).Note

	edited := rpc[MemoryResult](t, m.c, "memory.update", UpdateMemoryParams{MemoryRef: m.ref(), ID: "kept", Title: "Kept note", Hook: "new hook", Body: "edited by a person", Version: cur.Version, Token: token})
	if edited.Note.Writer != "person" || edited.Note.Body != "edited by a person" || edited.Note.State != "active" || edited.Note.Version == cur.Version {
		t.Fatalf("%+v", edited)
	}
	// A stale version is refused, and the note is as it was.
	refused(t, m.c, "memory.update", UpdateMemoryParams{MemoryRef: m.ref(), ID: "kept", Title: "x", Body: "stale", Version: cur.Version, Token: token}, CodeInvalidParams)
	// No token, no change.
	refused(t, m.c, "memory.update", UpdateMemoryParams{MemoryRef: m.ref(), ID: "kept", Title: "x", Body: "no token", Version: edited.Note.Version}, CodeNotPermitted)
	if n := rpc[MemoryResult](t, m.c, "memory.get", GetMemoryParams{MemoryRef: m.ref(), ID: "kept"}).Note; n.Body != "edited by a person" {
		t.Fatalf("%+v", n)
	}

	fresh := rpc[MemoryResult](t, m.c, "memory.update", UpdateMemoryParams{MemoryRef: m.ref(), Title: "A new note", Body: "from a person", Token: token})
	if fresh.Note.ID != "a-new-note" || fresh.Note.Writer != "person" || fresh.Note.State != "active" || fresh.Note.Tainted {
		t.Fatalf("%+v", fresh)
	}
	refused(t, m.c, "memory.update", UpdateMemoryParams{MemoryRef: m.ref(), Title: "Bad", Body: strings.Repeat("a", memory.MaxBody+1), Token: token}, CodeInvalidParams)

	// Editing a pending note leaves it pending, with what tainted it.
	held := rpc[MemoryResult](t, m.c, "memory.get", GetMemoryParams{MemoryRef: m.ref(), ID: "held"}).Note
	editedHeld := rpc[MemoryResult](t, m.c, "memory.update", UpdateMemoryParams{MemoryRef: m.ref(), ID: "held", Title: "Held note", Body: "tidied", Version: held.Version, Token: token})
	if editedHeld.Note.State != "pending" || !editedHeld.Note.Tainted || len(editedHeld.Note.TaintKinds) != 1 {
		t.Fatalf("%+v", editedHeld)
	}

	forgot := rpc[MemoryResult](t, m.c, "memory.forget", ForgetMemoryParams{MemoryRef: m.ref(), ID: "kept", Why: "stale", Token: token})
	if forgot.Note.State != "archived" {
		t.Fatalf("%+v", forgot)
	}
	refused(t, m.c, "memory.forget", ForgetMemoryParams{MemoryRef: m.ref(), ID: "a-new-note"}, CodeNotPermitted)
	if m.state(t, "a-new-note") != memory.Active {
		t.Fatal("a forget with no token went through")
	}
}

// A process a session started has no terminal of its own, so it has no token and can
// change nothing about what sessions believe: not accept what a session wrote, not edit
// a note, not forget one, not purge one. It can read.
func TestAProcessInsideASessionCantAcceptOrChangeNotes(t *testing.T) {
	m := newMemoryPerson(t)
	holder := os.Getpid() // the harness's wrapped sessions are held by this process
	m.h.wrap("wrapped")
	m.f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: holder, TTY: theirTTY}, theirShell)
	m.f.put(peer.Process{PID: 200, PPID: holder, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	m.f.put(peer.Process{PID: 300, PPID: 200, PGID: 200, TPGID: 200, TTY: sessionTTY}, 200)
	inside := m.h.clientAs(m.f, 300, "inside")

	refused(t, inside, "approval.authenticate", Empty{}, CodeNotPermitted)
	for name, call := range map[string]struct {
		method string
		params any
	}{
		"accept": {"memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryAccept}},
		"reject": {"memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryReject}},
		"purge":  {"memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryPurge}},
		"edit":   {"memory.update", UpdateMemoryParams{MemoryRef: m.ref(), ID: "kept", Title: "x", Body: "poisoned", Version: "x"}},
		"new":    {"memory.update", UpdateMemoryParams{MemoryRef: m.ref(), Title: "x", Body: "poisoned"}},
		"forget": {"memory.forget", ForgetMemoryParams{MemoryRef: m.ref(), ID: "kept"}},
	} {
		if e := refused(t, inside, call.method, call.params, CodeNotPermitted); !strings.Contains(e.Message, "terminal") {
			t.Errorf("%s: %q", name, e.Message)
		}
	}
	// Nor can it use a token that the person's client was given.
	m.f.connectAs(theirClient)
	token := tokenOf(t, m.h.client("theirs"))
	m.f.connectAs(300)
	stolen := m.h.client("inside2")
	refused(t, stolen, "memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryAccept, Token: token}, CodeNotPermitted)

	if m.state(t, "held") != memory.Pending || m.state(t, "kept") != memory.Active {
		t.Fatalf("something changed: held %s, kept %s", m.state(t, "held"), m.state(t, "kept"))
	}
	if e, _ := m.store.Get(context.Background(), memory.Project(string(m.project)), "kept"); e.Body != "kept body" {
		t.Fatalf("%+v", e)
	}
	// Reading is not a change.
	if got := rpc[ListMemoryResult](t, inside, "memory.list", ListMemoryParams{MemoryRef: m.ref()}); len(got.Notes) != 2 {
		t.Fatalf("%+v", got)
	}
}

func TestMemoryChangedReachesWatchers(t *testing.T) {
	m := newMemoryPerson(t)
	watcher := m.h.client("watcher")
	rpc[Empty](t, watcher, "memory.watch", WatchMemoryParams{})
	// A watcher of another project hears nothing of this one.
	elsewhere := m.h.session(m.c, "elsewhere")
	other := m.h.client("other-project-watcher")
	rpc[Empty](t, other, "memory.watch", WatchMemoryParams{MemoryRef: MemoryRef{ProjectID: elsewhere.ProjectID}})

	token := tokenOf(t, m.c)
	rpc[MemoryResult](t, m.c, "memory.decide", DecideMemoryParams{MemoryRef: m.ref(), ID: "held", Action: MemoryAccept, Token: token})

	n := nextNote(t, watcher)
	var got MemoryChangedParams
	if n.Method != NotifyMemoryChanged || json.Unmarshal(n.Params, &got) != nil {
		t.Fatalf("%s %s", n.Method, n.Params)
	}
	if got.ProjectID != m.project || got.ID != "held" || got.Change != "accept" || got.State != "active" {
		t.Fatalf("%+v", got)
	}
	quiet(t, other)

	rpc[Empty](t, watcher, "memory.unwatch", Empty{})
	rpc[MemoryResult](t, m.c, "memory.forget", ForgetMemoryParams{MemoryRef: m.ref(), ID: "kept", Token: token})
	quiet(t, watcher)
}
