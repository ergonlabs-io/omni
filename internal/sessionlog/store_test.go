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
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1", Kind: "native", Project: "shop", Epoch: 9})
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
	if meta.Epoch != 1 || meta.Project != "shop" || meta.CreatedAtMs == 0 {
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

func TestAcquireBumpsAndPersistsTheEpoch(t *testing.T) {
	s, _ := newStore(t)
	create(t, s, "ses_1")
	for want := uint64(2); want < 5; want++ {
		lease, err := s.Acquire(ctx, "ses_1")
		if err != nil {
			t.Fatal(err)
		}
		if lease.Epoch() != want {
			t.Errorf("epoch %d, want %d", lease.Epoch(), want)
		}
		if err := lease.Release(); err != nil {
			t.Error(err)
		}
	}
	meta, err := readMeta(filepath.Join(s.root, "ses_1"))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Epoch != 4 {
		t.Errorf("stored epoch %d", meta.Epoch)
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
		{ID: "ses_b", Kind: "native", Project: "shop", CreatedAtMs: 2},
		{ID: "ses_a", Kind: "native", Project: "shop", CreatedAtMs: 2},
		{ID: "ses_c", Kind: "wrapped:claude", Project: "other", CreatedAtMs: 1},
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
		{event.SessionFilter{Project: "shop"}, []event.SessionID{"ses_a", "ses_b"}},
		{event.SessionFilter{Kind: "wrapped:claude"}, []event.SessionID{"ses_c"}},
		{event.SessionFilter{Project: "shop", Kind: "wrapped:claude"}, nil},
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
