package sessionlog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestCreateWritesTheLayout(t *testing.T) {
	s, _ := newStore(t)
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1", Kind: "native", ProjectID: "prj_shop", Epoch: 9})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if lease.Epoch() != 1 {
		t.Errorf("epoch %d", lease.Epoch())
	}
	for _, p := range []string{"meta.json", "log/000001.seg", "log/000001.idx"} {
		if _, err := os.Stat(filepath.Join(s.root, "ses_1", p)); err != nil {
			t.Error(err)
		}
	}
	meta, err := readMeta(filepath.Join(s.root, "ses_1"))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Epoch != 1 || meta.ProjectID != "prj_shop" || meta.CreatedAtMs == 0 {
		t.Errorf("meta = %+v", meta)
	}
}

func TestCreateRefusesAnExistingSession(t *testing.T) {
	s, _ := newStore(t)
	create(t, s, "ses_1")
	if _, _, err := s.Create(ctx, event.SessionMeta{ID: "ses_1"}); !errors.Is(err, ErrExists) {
		t.Errorf("got %v", err)
	}
}

func TestOpenAndAcquireNeedASession(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Open(ctx, "ses_1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open: %v", err)
	}
	if _, err := s.Acquire(ctx, "ses_1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Acquire: %v", err)
	}
}

func TestSessionIDCantLeaveTheRoot(t *testing.T) {
	s, _ := newStore(t)
	for _, id := range []event.SessionID{"", ".", "..", "../evil", "a/b", `a\b`, "a\x00b"} {
		if _, _, err := s.Create(ctx, event.SessionMeta{ID: id}); err == nil {
			t.Errorf("Create(%q) succeeded", id)
		}
		if _, err := s.Open(ctx, id); err == nil {
			t.Errorf("Open(%q) succeeded", id)
		}
		if _, err := s.Acquire(ctx, id); err == nil {
			t.Errorf("Acquire(%q) succeeded", id)
		}
	}
}

func TestOnlyOneOpener(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses_1")
	if _, err := s.Open(ctx, "ses_1"); !errors.Is(err, ErrLocked) {
		t.Fatalf("second opener: %v", err)
	}
	l.Close()
	if _, err := s.Open(ctx, "ses_1"); err != nil {
		t.Errorf("after Close: %v", err)
	}
}

func TestList(t *testing.T) {
	s, _ := newStore(t)
	if got, err := s.List(ctx, event.SessionFilter{}); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %v, %v", got, err)
	}

	sessions := []event.SessionMeta{
		{ID: "ses_b", Kind: "native", ProjectID: "prj_shop", CreatedAtMs: 2},
		{ID: "ses_a", Kind: "native", ProjectID: "prj_shop", CreatedAtMs: 2},
		{ID: "ses_c", Kind: "wrapped:claude", ProjectID: "prj_other", CreatedAtMs: 1},
	}
	for _, m := range sessions {
		l, _, err := s.Create(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		l.Close()
	}
	// A create that died before writing its meta isn't a session.
	if err := os.Mkdir(filepath.Join(s.root, "ses_half"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		filter event.SessionFilter
		want   []event.SessionID
	}{
		{event.SessionFilter{}, []event.SessionID{"ses_c", "ses_a", "ses_b"}},
		{event.SessionFilter{ProjectID: "prj_shop"}, []event.SessionID{"ses_a", "ses_b"}},
		{event.SessionFilter{Kind: "wrapped:claude"}, []event.SessionID{"ses_c"}},
		{event.SessionFilter{ProjectID: "prj_shop", Kind: "wrapped:claude"}, nil},
	} {
		got, err := s.List(ctx, tc.filter)
		if err != nil {
			t.Fatal(err)
		}
		var ids []event.SessionID
		for _, m := range got {
			ids = append(ids, m.ID)
		}
		if !reflect.DeepEqual(ids, tc.want) {
			t.Errorf("%+v: got %v, want %v", tc.filter, ids, tc.want)
		}
	}
}

// A directory left by the recorder before there was a session log has a
// meta.json too, but it isn't a session's.
func TestListSkipsOldRecordings(t *testing.T) {
	s, _ := newStore(t)
	create(t, s, "ses_1")
	old := filepath.Join(s.root, "2026-08-31T09-14-02-claude")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, metaFile), []byte(`{"agent":"claude","exchanges":3}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.List(ctx, event.SessionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "ses_1" {
		t.Errorf("List = %+v", got)
	}
}

// oldRecording makes a directory a recorder left before the session log.
func oldRecording(t *testing.T, s *fileStore, name, meta string) string {
	t.Helper()
	dir := filepath.Join(s.root, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, metaFile), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnOldRecordingIsNobodysSession(t *testing.T) {
	s, _ := newStore(t)
	const id event.SessionID = "2026-08-30T08-17-02-claude"
	const orig = `{"agent":"claude","redacted":true,"start_time":"2026-08-30T08:17:02Z","exchanges":3,"summary":{"input_tokens_total":12}}`
	dir := oldRecording(t, s, string(id), orig)

	_, getErr := s.Get(ctx, id)
	_, peekErr := s.Peek(ctx, id, 0)
	_, openErr := s.Open(ctx, id)
	_, holdErr := s.Hold(ctx, id)
	_, acquireErr := s.Acquire(ctx, id)
	_, holderErr := s.Holder(ctx, id)
	for name, err := range map[string]error{"Get": getErr, "Peek": peekErr, "Open": openErr, "Hold": holdErr, "Acquire": acquireErr, "Holder": holderErr} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := s.Create(ctx, event.SessionMeta{ID: id}); !errors.Is(err, ErrExists) {
		t.Errorf("Create: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, metaFile)); string(got) != orig {
		t.Errorf("meta.json = %s", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("the recording gained files: %v", entries)
	}
}

func TestListSkipsATornMetaAndSaysSoOnce(t *testing.T) {
	var warnings []string
	s, _ := newStore(t, func(o *options) {
		o.warn = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	})
	create(t, s, "ses_1")
	const torn event.SessionID = "2026-08-30T08-17-02-claude"
	oldRecording(t, s, string(torn), `{"agent":"claude","start_ti`)
	oldRecording(t, s, "2026-08-31T08-17-02-claude", `{"id":["not","a","string"]}`)

	for range 3 {
		got, err := s.List(ctx, event.SessionFilter{})
		if err != nil {
			t.Fatalf("one torn file hid every session: %v", err)
		}
		if len(got) != 1 || got[0].ID != "ses_1" {
			t.Errorf("List = %+v", got)
		}
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], string(torn)) {
		t.Errorf("warnings = %q", warnings)
	}
	if _, err := s.Get(ctx, torn); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get: %v", err)
	}
	if _, _, err := s.Create(ctx, event.SessionMeta{ID: torn}); !errors.Is(err, ErrExists) {
		t.Errorf("Create took over a directory it can't read: %v", err)
	}
}

func TestAnEpochBumpKeepsWhatItDoesNotKnow(t *testing.T) {
	s, _ := newStore(t)
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1", Kind: "native", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	dir := filepath.Join(s.root, "ses_1")

	// As a newer build would leave it, with a number a float64 would round.
	var fields map[string]json.RawMessage
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	fields["future"] = json.RawMessage(`{"nested":[1,2,{"x":null}],"big":12345678901234567890}`)
	if data, err = json.Marshal(fields); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, metaFile), data, 0o600); err != nil {
		t.Fatal(err)
	}

	raw := func() map[string]json.RawMessage {
		t.Helper()
		var m map[string]json.RawMessage
		data, err := os.ReadFile(filepath.Join(dir, metaFile))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	check := func(when string) {
		t.Helper()
		var buf bytes.Buffer
		if err := json.Compact(&buf, raw()["future"]); err != nil {
			t.Fatal(err)
		}
		if buf.String() != `{"nested":[1,2,{"x":null}],"big":12345678901234567890}` {
			t.Errorf("%s: future = %s", when, buf.String())
		}
	}

	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	check("after Release")
	if _, ok := raw()["holder"]; ok {
		t.Error("Release left a holder")
	}

	next, err := s.Acquire(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	defer next.Release()
	check("after Acquire")
	meta, err := readMeta(dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Epoch != next.Epoch() || meta.Name != "n" || meta.Kind != "native" || meta.CreatedAtMs == 0 {
		t.Errorf("meta = %+v", meta)
	}
	if meta.Holder == nil || *meta.Holder != self() || meta.Holder.Start == 0 {
		t.Errorf("holder = %+v, want %+v", meta.Holder, self())
	}
	if holder, err := s.Holder(ctx, "ses_1"); err != nil || holder != self() {
		t.Errorf("Holder = %+v, %v", holder, err)
	}
}

// Two writes can land in the same tick of the disk's clock, with nothing in the file
// size to tell them apart either.
func TestMetaStampChangesWithinOneClockTick(t *testing.T) {
	s, _ := newStore(t)
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1", Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()

	path := filepath.Join(s.root, "ses_1", metaFile)
	tick := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(path, tick, tick); err != nil {
		t.Fatal(err)
	}
	before, err := s.MetaStamp("ses_1")
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.Acquire(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	defer next.Release()
	if err := os.Chtimes(path, tick, tick); err != nil {
		t.Fatal(err)
	}
	after, err := s.MetaStamp("ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Errorf("the stamp stayed %d across a write", after)
	}
}

// tree is every file under dir with its bytes and time.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		state[path] = info.ModTime().String() + "\n" + string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestReadingASessionWritesNothing(t *testing.T) {
	s, _ := newStore(t)
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1", Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: "a", Body: event.Notice{Level: "info", Code: "c", Text: "t"}}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(l.Close(), lease.Release()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.root, "ses_1")
	f, err := os.OpenFile(filepath.Join(dir, "log", "000001.seg"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"seq":2,"it`); err != nil { // a torn tail, which only Open repairs
		t.Fatal(err)
	}
	f.Close()
	before := tree(t, dir)

	if _, err := s.Get(ctx, "ses_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(ctx, event.SessionFilter{}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Peek(ctx, "ses_1", 0); err != nil || len(got) != 1 {
		t.Fatalf("Peek = %v, %v", got, err)
	}
	if _, err := s.Holder(ctx, "ses_1"); !errors.Is(err, ErrNoHolder) {
		t.Fatalf("Holder: %v", err)
	}
	hold, err := s.Hold(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Acquire(ctx, "ses_1"); !errors.Is(err, ErrLeaseHeld) {
		t.Errorf("Acquire past a hold: %v", err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	if after := tree(t, dir); !maps.Equal(before, after) {
		t.Errorf("a read changed the session:\n%v\n%v", before, after)
	}
	if err := hold.Release(); err != nil {
		t.Errorf("second Release: %v", err)
	}
	if _, err := hold.Lease(); err == nil {
		t.Error("a released hold became a lease")
	}
}

func TestAHoldBecomesTheLease(t *testing.T) {
	s, _ := newStore(t)
	create(t, s, "ses_0")
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1"})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
	was := lease.Epoch() + 1 // Release retired it

	hold, err := s.Hold(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	next, err := hold.Lease()
	if err != nil {
		t.Fatal(err)
	}
	if next.Epoch() != was+1 {
		t.Errorf("epoch %d, want %d", next.Epoch(), was+1)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Acquire(ctx, "ses_1"); !errors.Is(err, ErrLeaseHeld) {
		t.Errorf("releasing a spent hold dropped the lease: %v", err)
	}
	if _, err := hold.Lease(); err == nil {
		t.Error("a spent hold made a second lease")
	}
	if err := next.Release(); err != nil {
		t.Fatal(err)
	}
	if again, err := s.Acquire(ctx, "ses_1"); err != nil {
		t.Errorf("Acquire after the lease ended: %v", err)
	} else {
		again.Release()
	}
}

func TestPeekReadsWithoutTheLog(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root)
	log, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	for _, id := range []event.ItemID{"a", "b", "c"} {
		if _, err := log.Append(ctx, lease.Epoch(), event.Item{ID: id, Body: event.Notice{Level: "info", Code: "c", Text: "t"}}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Peek(ctx, "ses_1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Seq != 2 || got[1].Seq != 3 {
		t.Fatalf("peek = %+v", got)
	}
	if lease.Renew() != nil || log.Head() != 3 {
		t.Error("peeking disturbed the writer")
	}

	// A line still being written ends the read. It isn't damage.
	f, err := os.OpenFile(filepath.Join(root, "ses_1", "log", "000001.seg"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(`{"seq":4,"sessi`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Peek(ctx, "ses_1", 0); err != nil || len(got) != 3 {
		t.Errorf("peek = %d entries, %v", len(got), err)
	}
}

func TestPeekOfNoSession(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, err := s.Peek(ctx, "ses_none", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	if _, err := s.Get(ctx, "../evil"); !errors.Is(err, ErrInvalidID) {
		t.Errorf("err = %v", err)
	}
}

func TestCreateFinishesAHalfMadeSession(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root)
	if err := os.MkdirAll(filepath.Join(root, "ses_1", "log"), 0o700); err != nil {
		t.Fatal(err)
	}
	log, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	if _, _, err := s.Create(ctx, event.SessionMeta{ID: "ses_1"}); !errors.Is(err, ErrExists) {
		t.Errorf("err = %v", err)
	}
}

func TestDeleteRemovesASessionForGood(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root)
	log, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1", Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	if _, err := s.Hold(ctx, "ses_1"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("a held session can't be held: %v", err)
	}
	lease.Release()

	hold, err := s.Hold(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Delete(); err != nil {
		t.Fatal(err)
	}
	if err := hold.Release(); err != nil {
		t.Errorf("release after delete: %v", err)
	}
	if err := hold.Delete(); err == nil {
		t.Error("deleted twice")
	}
	if _, err := s.Get(ctx, "ses_1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
	if left, _ := os.ReadDir(root); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if metas, err := s.List(ctx, event.SessionFilter{}); len(metas) != 0 || err != nil {
		t.Errorf("listed: %v %v", metas, err)
	}
}
