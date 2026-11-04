package sessionlog

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

const planted = "sk-fake-PLANTED-0123456789abcdef"

// secretLog writes n tool calls to a session, the ones at secretAt with planted in
// their output, then closes it and lets go.
func secretLog(t *testing.T, s *fileStore, id event.SessionID, n int, secretAt ...int) {
	t.Helper()
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: id, Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		item := toolIntent(i)
		call := item.Body.(event.ToolCall)
		call.Status = event.ToolCompleted
		call.RawOutput = json.RawMessage(fmt.Sprintf("%q", strings.Repeat("output ", 10)))
		if slices.Contains(secretAt, i) {
			call.RawOutput = json.RawMessage(fmt.Sprintf("%q", "the key is "+planted))
		}
		item.Body = call
		if _, err := l.Append(ctx, lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

// files reads every file under dir, by path relative to it.
func files(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		out[rel] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// lineOf returns the line holding seq, without its newline.
func lineOf(t *testing.T, log string, seq uint64) []byte {
	t.Helper()
	nums, err := segmentNumbers(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, num := range nums {
		b, _ := os.ReadFile(segmentPath(log, num))
		for line := range bytes.Lines(b) {
			if s, ok := lineSeq(line); ok && s == seq {
				return bytes.TrimSuffix(line, []byte("\n"))
			}
		}
	}
	t.Fatalf("no seq %d", seq)
	return nil
}

func hold(t *testing.T, s *fileStore, id event.SessionID) Hold {
	t.Helper()
	h, err := s.Hold(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Release() })
	return h
}

func TestTombstoneDropsContentAndKeepsSeqAndHash(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 4096 })
	secretLog(t, s, "ses_1", 200, 3, 120, 199)
	log := logDir(s, "ses_1")
	before := files(t, log)
	hashes := map[uint64]string{}
	for _, seq := range []uint64{3, 120, 199} {
		sum := sha256.Sum256(lineOf(t, log, seq))
		hashes[seq] = "sha256:" + hex.EncodeToString(sum[:])
	}

	h := hold(t, s, "ses_1")
	got, err := h.Tombstone([]uint64{199, 3, 120}, "secret in tool output")
	if err != nil {
		t.Fatal(err)
	}
	h.Release()
	if len(got.Done) != 3 || len(got.NoRoom) != 0 {
		t.Fatalf("got %+v", got)
	}
	after := files(t, log)
	for name, b := range after {
		if bytes.Contains(b, []byte(planted)) {
			t.Errorf("%s still has the secret", name)
		}
		// Every segment, index and the watermark are where they were.
		if strings.HasSuffix(name, ".seg") && len(b) != len(before[name]) {
			t.Errorf("%s went from %d bytes to %d", name, len(before[name]), len(b))
		}
		if (strings.HasSuffix(name, ".idx") || name == "watermark") && !bytes.Equal(b, before[name]) {
			t.Errorf("%s changed", name)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			t.Errorf("%s is gone", name)
		}
	}

	entries, err := s.Peek(ctx, "ses_1", 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, entries, 1, 200)
	for _, e := range entries {
		stone, ok := e.Item.Body.(event.Tombstone)
		if want, dropped := hashes[e.Seq]; dropped {
			if !ok || stone.Of != event.KindToolCall || stone.Hash != want || e.Item.ID != event.ItemID(fmt.Sprintf("itm_%d", e.Seq)) {
				t.Errorf("seq %d: %+v", e.Seq, e.Item)
			}
		} else if ok {
			t.Errorf("seq %d was tombstoned", e.Seq)
		}
	}
	record, err := s.Tombstones(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(record) != 3 {
		t.Fatalf("record %+v", record)
	}
	for _, r := range record {
		if r.Hash != hashes[r.Seq] || r.Of != event.KindToolCall || r.Reason != "secret in tool output" || r.AtMs == 0 {
			t.Errorf("record %+v", r)
		}
	}

	// A writer carries on from where the log was.
	lease, err := s.Acquire(ctx, "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	l := reopen(t, s, "ses_1")
	if _, err := l.Append(ctx, lease.Epoch(), toolIntent(201)); err != nil {
		t.Fatal(err)
	}
	all, err := l.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, all, 1, 201)
	mid, err := l.Read(ctx, 120, 1)
	if err != nil || len(mid) != 1 || mid[0].Item.Kind() != event.KindTombstone {
		t.Errorf("read at 120: %+v, %v", mid, err)
	}
}

// A cursor from before the tombstone still fits the log, and reads on from there.
func TestTombstoneKeepsCursors(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 4096 })
	secretLog(t, s, "ses_1", 100, 80)
	var at Cursor
	var err error
	at, _, err = s.Tail(ctx, "ses_1", Cursor{}, func(e event.Entry) {})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold(t, s, "ses_1").Tombstone([]uint64{80}, ""); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.Changed("ses_1", at); err != nil || changed {
		t.Errorf("changed %v, %v", changed, err)
	}
	mid := Cursor{}
	var seen []uint64
	mid, _, err = s.Tail(ctx, "ses_1", mid, func(e event.Entry) { seen = append(seen, e.Seq) })
	if err != nil || len(seen) != 100 || mid != at {
		t.Fatalf("tail: %d entries to %+v (was %+v), %v", len(seen), mid, at, err)
	}
	n := 0
	err = s.Walk(ctx, "ses_1", 0, func(l Line) error {
		n++
		return nil
	})
	if err != nil || n != 100 {
		t.Fatalf("walk %d, %v", n, err)
	}
}

func TestTombstoneTwiceIsOnce(t *testing.T) {
	s, _ := newStore(t)
	secretLog(t, s, "ses_1", 10, 4)
	h := hold(t, s, "ses_1")
	if _, err := h.Tombstone([]uint64{4}, "first"); err != nil {
		t.Fatal(err)
	}
	before := files(t, logDir(s, "ses_1"))
	got, err := h.Tombstone([]uint64{4}, "second")
	if err != nil || len(got.Done) != 1 || got.Done[0].Reason != "first" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if after := files(t, logDir(s, "ses_1")); !mapsEqual(before, after) {
		t.Error("the second tombstone changed files")
	}
}

func mapsEqual(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !bytes.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func TestTombstoneRefusals(t *testing.T) {
	s, _ := newStore(t)
	secretLog(t, s, "ses_1", 5, 2)
	before := files(t, logDir(s, "ses_1"))

	h := hold(t, s, "ses_1")
	if _, err := h.Tombstone([]uint64{2, 9}, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("a seq past the head: %v", err)
	}
	if after := files(t, logDir(s, "ses_1")); !mapsEqual(before, after) {
		t.Error("a refused tombstone changed files")
	}

	// A log someone has open isn't touched, hold or no hold.
	lock, err := lockFile(filepath.Join(logDir(s, "ses_1"), "lock"), ErrLocked)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Tombstone([]uint64{2}, ""); !errors.Is(err, ErrLocked) {
		t.Errorf("an open log: %v", err)
	}
	syscall.Close(lock)

	h.Release()
	if _, err := h.Tombstone([]uint64{2}, ""); !errors.Is(err, errHoldEnded) {
		t.Errorf("after release: %v", err)
	}

	// Nobody gets a hold while a writer has the lease.
	if _, err := s.Acquire(ctx, "ses_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(ctx, "ses_1"); !errors.Is(err, ErrLeaseHeld) {
		t.Errorf("hold while leased: %v", err)
	}
}

// An entry with next to nothing in it has no room for a tombstone, and says so.
func TestTombstoneNoRoom(t *testing.T) {
	s, _ := newStore(t)
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: "ses_1", Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	tiny := event.Item{ID: "i", Body: event.Unknown{Type: "x:y", Raw: json.RawMessage(`{"id":"i","kind":"x:y"}`)}}
	if _, err := l.Append(ctx, 1, tiny); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, 1, toolIntent(2)); err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
	got, err := hold(t, s, "ses_1").Tombstone([]uint64{1, 2}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.NoRoom, []uint64{1}) || len(got.Done) != 1 || got.Done[0].Seq != 2 {
		t.Errorf("got %+v", got)
	}
}

type crash string

// crashing makes the n-th time point is reached panic, as a stand-in for the process
// dying there.
func crashing(t *testing.T, point string, n int) {
	t.Helper()
	hits := 0
	SetCrashHook(func(p string) {
		if p != point {
			return
		}
		if hits++; hits == n {
			panic(crash(p))
		}
	})
	t.Cleanup(func() { SetCrashHook(nil) })
}

func tombstoneUntilCrash(t *testing.T, h Hold, seqs []uint64) {
	t.Helper()
	defer func() {
		r := recover()
		if _, ok := r.(crash); !ok {
			t.Fatalf("didn't crash: %v", r)
		}
	}()
	h.Tombstone(seqs, "crash test")
}

// Cut short at any step, a tombstone leaves a log that reads in full, and what's left
// of it is done by the next writer to open the log.
func TestTombstoneCrashAtEveryStep(t *testing.T) {
	for _, step := range []struct {
		point string
		n     int
	}{
		{"tombstone.planned", 1},
		{"tombstone.segment", 1},
		{"tombstone.segment", 2},
		{"tombstone.recorded", 1},
	} {
		t.Run(fmt.Sprintf("%s-%d", step.point, step.n), func(t *testing.T) {
			s, _ := newStore(t, func(o *options) { o.segmentBytes = 4096 })
			secretLog(t, s, "ses_1", 200, 5, 100, 190)
			crashing(t, step.point, step.n)
			h, err := s.Hold(ctx, "ses_1")
			if err != nil {
				t.Fatal(err)
			}
			tombstoneUntilCrash(t, h, []uint64{5, 100, 190})
			h.Release()
			SetCrashHook(nil)

			entries, err := s.Peek(ctx, "ses_1", 0)
			if err != nil {
				t.Fatalf("the log doesn't read: %v", err)
			}
			checkSeqs(t, entries, 1, 200)

			lease, err := s.Acquire(ctx, "ses_1")
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			l := reopen(t, s, "ses_1")
			all, err := l.Read(ctx, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			checkSeqs(t, all, 1, 200)
			for name, b := range files(t, logDir(s, "ses_1")) {
				if bytes.Contains(b, []byte(planted)) {
					t.Errorf("%s still has the secret once the log is open", name)
				}
				if strings.HasSuffix(name, tombstoneTemp) || name == tombstonePending {
					t.Errorf("%s was left", name)
				}
			}
			if record, err := s.Tombstones(ctx, "ses_1"); err != nil || len(record) != 3 {
				t.Errorf("record %+v, %v", record, err)
			}
		})
	}
}

// A copy a crash left half made goes, and the record's cut-off last line is
// written again whole.
func TestTombstoneLeftoversAreCleared(t *testing.T) {
	s, _ := newStore(t)
	secretLog(t, s, "ses_1", 10, 3, 7)
	log := logDir(s, "ses_1")
	h := hold(t, s, "ses_1")
	if _, err := h.Tombstone([]uint64{3}, ""); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(log, tombstonesFile), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"seq":7,"ite`)
	f.Close()
	if err := os.WriteFile(segmentPath(log, 1)+tombstoneTemp, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Tombstone([]uint64{7}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(segmentPath(log, 1) + tombstoneTemp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the half-made copy is still there: %v", err)
	}
	record, err := s.Tombstones(ctx, "ses_1")
	if err != nil || len(record) != 2 || record[1].Seq != 7 {
		t.Errorf("record %+v, %v", record, err)
	}
}
