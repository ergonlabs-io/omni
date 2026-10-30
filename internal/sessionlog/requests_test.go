package sessionlog

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

func requestsFor(t *testing.T) (*Requests, string) {
	t.Helper()
	dir := t.TempDir()
	s := OpenRequests(dir)
	t.Cleanup(func() { s.Close() })
	return s, dir
}

func put(t *testing.T, s *Requests, thread event.ThreadID, body []byte) event.BlobRef {
	t.Helper()
	ref, err := s.PutRequest(thread, body)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func wantBody(t *testing.T, r *RequestReader, ref event.BlobRef, want []byte) {
	t.Helper()
	got, err := r.Get(ref)
	if err != nil {
		t.Fatalf("Get(%s): %v", ref, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Get(%s) differs: %d bytes, want %d", ref, len(got), len(want))
	}
}

// headers returns the fields of every good record in a thread's file.
func headers(t *testing.T, dir string, thread string) []requestRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, requestsDir, thread+requestSuffix))
	if err != nil {
		t.Fatal(err)
	}
	var out []requestRecord
	scanRequests(data, func(r requestRecord) { out = append(out, r) })
	return out
}

func TestRequestsRebuildByteForByte(t *testing.T) {
	s, dir := requestsFor(t)
	rng := rand.New(rand.NewPCG(1, 2))
	noise := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.UintN(256))
		}
		return b
	}

	body := noise(20000)
	bodies := map[event.BlobRef][]byte{}
	for i := range 2000 {
		switch rng.UintN(8) {
		case 0: // something unrelated, as after compaction
			body = noise(int(rng.UintN(30000)))
		case 1: // the end changes, and the start and the tools stay
			if len(body) > 100 {
				at := len(body) - 100
				body = bytes.Join([][]byte{body[:at], noise(50), body[at+10:]}, nil)
			}
		default: // the conversation grows in the middle, as in Claude Code
			at := len(body) * 3 / 4
			body = bytes.Join([][]byte{body[:at], noise(int(rng.UintN(500))), body[at:]}, nil)
		}
		thread := event.ThreadID("t" + strconv.Itoa(i%3))
		if len(body) > 0 {
			bodies[put(t, s, thread, body)] = body
		}
	}

	r := NewRequestReader(dir)
	for ref, want := range bodies {
		wantBody(t, r, ref, want)
	}
}

// A record's framing must not depend on what the body says, and a body can quote
// the format itself.
func TestRequestBodiesThatLookLikeRecords(t *testing.T) {
	s, dir := requestsFor(t)
	fake := append(appendRequestHeader(nil, 2, 1, 0, 0, []byte("not really")), "not really\n"...)
	bodies := [][]byte{fake, append(bytes.Repeat(fake, 3), '\n'), []byte("\n\n\n"), {0}}
	var refs []event.BlobRef
	for _, b := range bodies {
		refs = append(refs, put(t, s, "main", b))
	}
	r := NewRequestReader(dir)
	for i, ref := range refs {
		wantBody(t, r, ref, bodies[i])
	}
}

// The newest record isn't always the best base: a side request or a retry can
// sit between two turns. The choice is by prefix match, and is on the record.
func TestRequestBaseIsChosenByPrefixAndStored(t *testing.T) {
	s, dir := requestsFor(t)
	turn1 := bytes.Repeat([]byte("a"), 1000)
	other := bytes.Repeat([]byte("z"), 1000)
	turn2 := append(bytes.Clone(turn1), "more"...)

	put(t, s, "main", turn1)
	put(t, s, "main", other)
	put(t, s, "main", turn2)

	recs := headers(t, dir, "main")
	if len(recs) != 3 {
		t.Fatalf("got %d records", len(recs))
	}
	if recs[1].base != 0 {
		t.Errorf("a body with nothing in common has base %d, want a snapshot", recs[1].base)
	}
	if got := recs[2]; got.base != 1 || got.keep != 1000 || string(got.tail) != "more" {
		t.Errorf("record 3 = base %d keep %d tail %q, want base 1 keep 1000 tail more", got.base, got.keep, got.tail)
	}
}

func TestRequestReusesTheEndOfItsBase(t *testing.T) {
	s, dir := requestsFor(t)
	tools := bytes.Repeat([]byte("t"), 5000)
	put(t, s, "main", append([]byte("hello"), tools...))
	ref := put(t, s, "main", append([]byte("hello there"), tools...))

	recs := headers(t, dir, "main")
	if got := recs[1]; got.keep != 5 || got.end != 5000 || string(got.tail) != " there" {
		t.Errorf("record 2 = keep %d end %d tail %q", got.keep, got.end, got.tail)
	}
	wantBody(t, NewRequestReader(dir), ref, append([]byte("hello there"), tools...))
}

// A torn write costs that record and no other, and a writer coming back carries
// on from the last good one.
func TestTornRequestRecord(t *testing.T) {
	s, dir := requestsFor(t)
	first := bytes.Repeat([]byte("a"), 1000)
	second := append(bytes.Clone(first), "b"...)
	third := append(bytes.Clone(second), "c"...)
	ref1, ref2 := put(t, s, "main", first), put(t, s, "main", second)
	put(t, s, "main", third)
	s.Close()

	path := filepath.Join(dir, requestsDir, "main"+requestSuffix)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()-2); err != nil {
		t.Fatal(err)
	}

	r := NewRequestReader(dir)
	wantBody(t, r, ref1, first)
	wantBody(t, r, ref2, second)

	s = OpenRequests(dir)
	defer s.Close()
	fourth := append(bytes.Clone(second), "d"...)
	ref := put(t, s, "main", fourth)
	if ref != "requests/main.delta#3" {
		t.Errorf("first record after the tear is %s, want #3", ref)
	}
	r = NewRequestReader(dir)
	wantBody(t, r, ref1, first)
	wantBody(t, r, ref, fourth)
}

// Damage in the middle of a file must not take the records after it with it,
// except the ones built on the damaged record, which must fail and not guess.
func TestDamagedRequestRecordDoesNotPoisonTheChain(t *testing.T) {
	s, dir := requestsFor(t)
	first := bytes.Repeat([]byte("a"), 1000)
	second := append(bytes.Clone(first), "second"...)
	third := append(bytes.Clone(second), "third"...)
	unrelated := bytes.Repeat([]byte("z"), 1000)
	later := append(bytes.Clone(unrelated), "later"...)

	ref1, ref2 := put(t, s, "main", first), put(t, s, "main", second)
	ref3, ref4 := put(t, s, "main", third), put(t, s, "main", unrelated)
	ref5 := put(t, s, "main", later)
	s.Close()

	path := filepath.Join(dir, requestsDir, "main"+requestSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(data, []byte("second"))
	data[at] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	r := NewRequestReader(dir)
	wantBody(t, r, ref1, first)
	wantBody(t, r, ref4, unrelated)
	wantBody(t, r, ref5, later)
	for _, ref := range []event.BlobRef{ref2, ref3} {
		if _, err := r.Get(ref); !errors.Is(err, ErrCorrupt) {
			t.Errorf("Get(%s) = %v, want ErrCorrupt", ref, err)
		}
	}
}

// Linear growth is the point of the store. The snapshots matter most here: one
// every N records would still be quadratic, only more slowly.
func TestRequestStorageGrowsLinearly(t *testing.T) {
	const perTurn = 2000
	sizeAfter := func(turns int) int64 {
		s, dir := requestsFor(t)
		tools := bytes.Repeat([]byte("t"), 30000)
		turn := bytes.Repeat([]byte("m"), perTurn)
		var messages []byte
		for range turns {
			messages = append(messages[:len(messages):len(messages)], turn...)
			put(t, s, "main", append(messages[:len(messages):len(messages)], tools...))
		}
		info, err := os.Stat(filepath.Join(dir, requestsDir, "main"+requestSuffix))
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}

	half, full := sizeAfter(1000), sizeAfter(2000)
	if ratio := float64(full) / float64(half); ratio > 2.5 {
		t.Errorf("doubling the turns grew storage %.2fx (%d to %d bytes), want about 2x", ratio, half, full)
	}
	if max := int64(2000*perTurn) * 4; full > max {
		t.Errorf("2000 turns of %d bytes took %d bytes, want under %d", perTurn, full, max)
	}
}

func TestSnapshotsAreBoundedAndRareWhenTailsAreSmall(t *testing.T) {
	s, dir := requestsFor(t)
	body := bytes.Repeat([]byte("x"), 100000)
	for i := range 500 {
		body = append(body[:len(body):len(body)], fmt.Sprintf("%d", i)...)
		put(t, s, "main", body)
	}
	snapshots := 0
	for _, r := range headers(t, dir, "main") {
		if r.base == 0 {
			snapshots++
		}
	}
	if snapshots != 1 {
		t.Errorf("%d snapshots for 1.4 KB of tails on a 100 KB body, want only the first", snapshots)
	}

	// Once the tails come to half the body, one is taken.
	s2, dir2 := requestsFor(t)
	body = bytes.Repeat([]byte("x"), 1000)
	for range 200 {
		body = append(body[:len(body):len(body)], bytes.Repeat([]byte("y"), 100)...)
		put(t, s2, "main", body)
	}
	snapshots = 0
	depth, deepest := 0, 0
	for _, r := range headers(t, dir2, "main") {
		depth++
		if r.base == 0 {
			snapshots++
			depth = 0
		}
		deepest = max(deepest, depth)
	}
	if snapshots < 2 || deepest > 200 {
		t.Errorf("%d snapshots, deepest chain %d", snapshots, deepest)
	}
}

func TestThreadNamesCannotEscape(t *testing.T) {
	s, dir := requestsFor(t)
	for _, thread := range []event.ThreadID{"../../evil", "a/b", "", ".hidden", "..", "x\x00y", event.ThreadID(strings.Repeat("a", 500))} {
		ref := put(t, s, thread, []byte("body of "+string(thread)))
		wantBody(t, NewRequestReader(dir), ref, []byte("body of "+string(thread)))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != requestsDir {
		t.Errorf("session directory holds %v", entries)
	}
}

func TestBadRequestRefsAreRefused(t *testing.T) {
	_, dir := requestsFor(t)
	r := NewRequestReader(dir)
	for _, ref := range []event.BlobRef{
		"", "sha256:ab", "requests/main.delta", "requests/main.delta#x", "requests/../main.delta#1",
		"requests/../../etc/passwd.delta#1", "other/main.delta#1", "requests/a/b.delta#1", "requests/main.txt#1",
	} {
		if _, err := r.Get(ref); err == nil {
			t.Errorf("Get(%q) succeeded", ref)
		}
	}
}

func TestManyThreadsAreBoundedAndSurvive(t *testing.T) {
	s, dir := requestsFor(t)
	var refs []event.BlobRef
	var bodies [][]byte
	for round := range 3 {
		for i := range maxOpenChains * 2 {
			body := fmt.Appendf(nil, "thread %d round %d %s", i, round, strings.Repeat("x", 100))
			refs = append(refs, put(t, s, event.ThreadID(fmt.Sprintf("a%d", i)), body))
			bodies = append(bodies, body)
		}
	}
	s.mu.Lock()
	open := len(s.chains)
	s.mu.Unlock()
	if open > maxOpenChains {
		t.Errorf("%d chains open, want at most %d", open, maxOpenChains)
	}
	r := NewRequestReader(dir)
	for i := range refs {
		wantBody(t, r, refs[i], bodies[i])
	}
}

func TestConcurrentRequests(t *testing.T) {
	s, dir := requestsFor(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	bodies := map[event.BlobRef][]byte{}
	for g := range 8 {
		wg.Go(func() {
			body := bytes.Repeat([]byte{byte('a' + g)}, 4096)
			for i := range 200 {
				body = fmt.Appendf(body[:len(body):len(body)], "%d", i)
				thread := event.ThreadID(fmt.Sprintf("t%d", g%3))
				ref, err := s.PutRequest(thread, body)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				bodies[ref] = body
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	r := NewRequestReader(dir)
	for ref, want := range bodies {
		wantBody(t, r, ref, want)
	}
}

func TestRequestsClosed(t *testing.T) {
	s, _ := requestsFor(t)
	put(t, s, "main", []byte("x"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutRequest("main", []byte("y")); !errors.Is(err, ErrClosed) {
		t.Errorf("PutRequest after Close = %v", err)
	}
}

// Each record's depth is its own chain's. A snapshot for an unrelated body leaves
// the conversation's chain alone, and rebuilding stays exact across the cuts.
func TestChainsAreCutAndStayExact(t *testing.T) {
	s, dir := requestsFor(t)
	unrelated := bytes.Repeat([]byte("z"), 500)
	body := bytes.Repeat([]byte("x"), 200)
	refs := map[event.BlobRef][]byte{}
	for i := range 400 {
		body = fmt.Appendf(body[:len(body):len(body)], "%04d", i)
		refs[put(t, s, "main", body)] = body
		if i%10 == 0 {
			refs[put(t, s, "main", unrelated)] = unrelated
		}
	}
	r := NewRequestReader(dir)
	for ref, want := range refs {
		wantBody(t, r, ref, want)
	}
}

func recordedRequests(t *testing.T) (*Requests, string, *syncRecorder) {
	t.Helper()
	s, dir := requestsFor(t)
	rec := &syncRecorder{}
	s.sync = rec.sync
	return s, dir, rec
}

func fsynced(t *testing.T, rec *syncRecorder) []string {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var names []string
	for _, c := range rec.calls {
		names = append(names, filepath.Base(c.path))
	}
	return names
}

func TestSyncCoversTheRecordAndTheEntriesLeadingToIt(t *testing.T) {
	s, dir, rec := recordedRequests(t)
	first := put(t, s, "main", []byte("one"))
	if err := s.Sync(first); err != nil {
		t.Fatal(err)
	}
	session := filepath.Base(dir)
	want := []string{"main.delta", requestsDir, session}
	if got := fsynced(t, rec); !slices.Equal(got, want) {
		t.Fatalf("fsyncs = %v, want %v", got, want)
	}

	// Already durable, then a record that needs only its own file fsynced.
	if err := s.Sync(first); err != nil {
		t.Fatal(err)
	}
	if got := fsynced(t, rec); len(got) != len(want) {
		t.Fatalf("fsyncs = %v, want no more", got)
	}
	if err := s.Sync(put(t, s, "main", []byte("two"))); err != nil {
		t.Fatal(err)
	}
	want = append(want, "main.delta")
	if got := fsynced(t, rec); !slices.Equal(got, want) {
		t.Fatalf("fsyncs = %v, want %v", got, want)
	}
}

func TestSyncOfTheNewestRecordCoversTheOlderOnes(t *testing.T) {
	s, _, rec := recordedRequests(t)
	older := put(t, s, "main", []byte("one"))
	newest := put(t, s, "main", []byte("two"))
	if err := s.Sync(newest); err != nil {
		t.Fatal(err)
	}
	asked := len(fsynced(t, rec))
	if err := s.Sync(older); err != nil {
		t.Fatal(err)
	}
	if got := len(fsynced(t, rec)); got != asked {
		t.Errorf("%d more fsyncs", got-asked)
	}
}

// A power loss keeps what the last fsync covered, whatever the writes did.
func TestPowerLossKeepsSyncedRecords(t *testing.T) {
	s, dir, rec := recordedRequests(t)
	snapshot := []byte(strings.Repeat("conversation ", 100))
	delta := append(bytes.Clone(snapshot), " and a turn"...)
	put(t, s, "main", snapshot)
	synced := put(t, s, "main", delta)
	if err := s.Sync(synced); err != nil {
		t.Fatal(err)
	}
	size := rec.calls[0].size
	unsynced := put(t, s, "main", append(bytes.Clone(delta), " and another"...))

	if err := os.Truncate(filepath.Join(dir, requestsDir, "main"+requestSuffix), size); err != nil {
		t.Fatal(err)
	}
	r := NewRequestReader(dir)
	wantBody(t, r, synced, delta)
	if _, err := r.Get(unsynced); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Get(%s) = %v, want ErrCorrupt", unsynced, err)
	}
}

func TestSyncOutlivesTheChain(t *testing.T) {
	s, _, rec := recordedRequests(t)
	evicted := put(t, s, "main", []byte("body"))
	for i := range maxOpenChains {
		put(t, s, event.ThreadID(fmt.Sprintf("t%d", i)), []byte("x"))
	}
	if _, open := s.chains["main"]; open {
		t.Fatal("main was not pushed out")
	}
	if err := s.Sync(evicted); err != nil {
		t.Fatal(err)
	}

	closing := put(t, s, "t0", []byte("y"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(closing); err != nil {
		t.Fatal(err)
	}
	got := fsynced(t, rec)
	if !slices.Contains(got, "main.delta") || !slices.Contains(got, "t0.delta") {
		t.Errorf("fsyncs = %v", got)
	}
}

// A retried fsync can report success for data that never landed, so a thread
// that failed once stays failed, and the disk isn't asked again.
func TestFailedSyncSticksToTheThread(t *testing.T) {
	s, _, rec := recordedRequests(t)
	failure := errors.New("disk on fire")
	rec.setFail(failure)
	ref := put(t, s, "main", []byte("one"))
	if err := s.Sync(ref); !errors.Is(err, failure) {
		t.Fatalf("Sync = %v", err)
	}
	rec.setFail(nil)
	asked := len(fsynced(t, rec))

	if err := s.Sync(ref); !errors.Is(err, failure) {
		t.Errorf("retry = %v, want the first failure", err)
	}
	if err := s.Sync(put(t, s, "main", []byte("two"))); !errors.Is(err, failure) {
		t.Errorf("later record = %v, want the first failure", err)
	}
	if got := len(fsynced(t, rec)); got != asked {
		t.Errorf("%d fsyncs after the failure", got-asked)
	}
	if err := s.Sync(put(t, s, "other", []byte("three"))); err != nil {
		t.Errorf("another thread: %v", err)
	}
}

func TestFailedDirectorySyncIsAFailure(t *testing.T) {
	s, _ := requestsFor(t)
	failure := errors.New("no")
	s.sync = func(f *os.File) error {
		if filepath.Base(f.Name()) == requestsDir {
			return failure
		}
		return nil
	}
	if err := s.Sync(put(t, s, "main", []byte("x"))); !errors.Is(err, failure) {
		t.Errorf("Sync = %v", err)
	}
}

func TestSyncRefusesABadRef(t *testing.T) {
	s, _ := requestsFor(t)
	if err := s.Sync("../meta.json#1"); err == nil {
		t.Error("Sync of a bad ref succeeded")
	}
}

// PutRequest runs on the proxy's path, so it can't wait for a disk that has
// stalled in an fsync, on its own thread or any other.
func TestPutRequestNeverWaitsForAnFsync(t *testing.T) {
	s, _ := requestsFor(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.sync = func(*os.File) error {
		once.Do(func() { close(entered) })
		<-release
		return nil
	}
	ref := put(t, s, "main", []byte("one"))
	synced := make(chan error, 1)
	go func() { synced <- s.Sync(ref) }()
	<-entered

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		put(t, s, "main", []byte("two"))
		// Enough threads to push main out while its fsync is in flight.
		for i := range maxOpenChains + 1 {
			put(t, s, event.ThreadID(fmt.Sprintf("t%d", i)), []byte("x"))
		}
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("PutRequest blocked on an fsync")
	}
	close(release)
	if err := <-synced; err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentSyncAndPut(t *testing.T) {
	s, dir := requestsFor(t)
	s.sync = func(*os.File) error { return nil }
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// More threads than stay open, so eviction runs under the fsyncs.
			for j := range 50 {
				thread := event.ThreadID(fmt.Sprintf("t%d", (i*50+j)%(maxOpenChains+8)))
				ref, err := s.PutRequest(thread, []byte("body"))
				if err != nil {
					t.Error(err)
					return
				}
				if err := s.Sync(ref); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, requestsDir)); err != nil {
		t.Fatal(err)
	}
}
