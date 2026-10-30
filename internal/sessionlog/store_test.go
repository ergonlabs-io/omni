package sessionlog

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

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
