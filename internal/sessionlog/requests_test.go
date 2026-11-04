package sessionlog

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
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

// requestRef is a ref with the CRC of the record itself, as refs were written
// before they covered the body.
func requestRef(name string, n uint64, crc uint32) event.BlobRef {
	return event.BlobRef(fmt.Sprintf("%s/%s%s#%d:%08x", requestsDir, name, requestSuffix, n, crc))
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
	header, _ := appendRequestHeader(nil, 2, 1, 0, 0, []byte("not really"))
	fake := append(header, "not really\n"...)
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
	if !strings.HasPrefix(string(ref), "requests/main.delta#3:") {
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
	t.Parallel()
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

	half, full := sizeAfter(500), sizeAfter(1000)
	if ratio := float64(full) / float64(half); ratio > 2.5 {
		t.Errorf("doubling the turns grew storage %.2fx (%d to %d bytes), want about 2x", ratio, half, full)
	}
	if max := int64(1000*perTurn) * 4; full > max {
		t.Errorf("1000 turns of %d bytes took %d bytes, want under %d", perTurn, full, max)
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

// A number is issued again once the record that had it is lost, so a ref an
// earlier log item holds must not read the record that has the number now.
func TestReissuedRecordNumberIsNotReadByTheOldRef(t *testing.T) {
	s, dir := requestsFor(t)
	first := []byte(`{"turn":1,"text":"what the model was really sent"}`)
	ref := put(t, s, "main", first)
	path := filepath.Join(dir, requestsDir, "main"+requestSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-3] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range maxOpenChains { // ordinary traffic pushes main out
		put(t, s, event.ThreadID(fmt.Sprintf("agent-%d", i)), []byte("x"))
	}
	later := []byte(`{"turn":2,"text":"a different request entirely"}`)
	ref2 := put(t, s, "main", later)
	s.Close()

	if ref == ref2 {
		t.Fatalf("both records have the ref %s", ref)
	}
	r := NewRequestReader(dir)
	if got, err := r.Get(ref); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Get(%s) = %q, %v", ref, got, err)
	}
	wantBody(t, r, ref2, later)
}

// The record that a damaged record's bytes were set aside from is still there to
// look at in the sidecar.
func TestDamagedLastRecordMovesToASidecar(t *testing.T) {
	s, dir := requestsFor(t)
	put(t, s, "main", []byte("one"))
	put(t, s, "main", []byte("completely different"))
	s.Close()
	path := filepath.Join(dir, requestsDir, "main"+requestSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-3] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var warned bool
	s = OpenRequests(dir)
	s.warn = func(string, ...any) { warned = true }
	defer s.Close()
	put(t, s, "main", []byte("three"))
	side, err := os.ReadFile(tornPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(side, []byte("completely")) || !warned {
		t.Errorf("sidecar = %q, warned %v", side, warned)
	}
}

// Recordings made before refs had a CRC still read.
func TestRefWithoutACRCStillReads(t *testing.T) {
	s, dir := requestsFor(t)
	body := []byte("an older recording")
	ref := put(t, s, "main", body)
	s.Close()
	old, _, ok := strings.Cut(string(ref), ":")
	if !ok {
		t.Fatalf("ref %s has no CRC", ref)
	}
	wantBody(t, NewRequestReader(dir), event.BlobRef(old), body)
}

func TestRefsWithABadCRCAreRefused(t *testing.T) {
	s, dir := requestsFor(t)
	ref := put(t, s, "main", []byte("x"))
	s.Close()
	r := NewRequestReader(dir)
	bads := []event.BlobRef{ref + "0", "requests/main.delta#1:", "requests/main.delta#1:zz", "requests/main.delta#1:1:2",
		"requests/main.delta#1:body=", "requests/main.delta#1:body=1234567", "requests/main.delta#1:body=123456789",
		"requests/main.delta#1:body=zzzzzzzz", "requests/main.delta#1:body=+1234567", "requests/main.delta#1:Body=12345678",
		"requests/main.delta#1:body12345678", "requests/main.delta#1:body=1234567:"}
	for _, bad := range bads {
		if _, err := r.Get(bad); err == nil {
			t.Errorf("Get(%q) succeeded", bad)
		}
	}
}

// A ref carries the CRC of the whole body.
func TestRefCarriesTheBodyCRC(t *testing.T) {
	s, _ := requestsFor(t)
	body := []byte(`{"turn":1}`)
	ref := put(t, s, "main", body)
	want := fmt.Sprintf("requests/main.delta#1:body=%08x", crc32.Checksum(body, requestCRC))
	if string(ref) != want {
		t.Fatalf("ref %s, want %s", ref, want)
	}
}

// A body ref whose CRC doesn't match what the record rebuilds to is refused,
// even though the record itself is whole.
func TestBodyRefWithTheWrongCRCFails(t *testing.T) {
	s, dir := requestsFor(t)
	put(t, s, "main", []byte("x"))
	s.Close()
	ref := bodyRef("main", 1, crc32.Checksum([]byte("y"), requestCRC))
	if got, err := NewRequestReader(dir).Get(ref); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Get(%s) = %q, %v", ref, got, err)
	}
}

// Recordings made while refs carried the record's own CRC still read, and
// still fail once the number is reissued.
func TestRefWithARecordCRCStillReads(t *testing.T) {
	s, dir := requestsFor(t)
	bodies := [][]byte{[]byte(`{"turn":1}`), []byte(`{"turn":1} {"turn":2}`)}
	for _, b := range bodies {
		put(t, s, "main", b)
	}
	s.Close()
	r := NewRequestReader(dir)
	for i, rec := range headers(t, dir, "main") {
		wantBody(t, r, requestRef("main", rec.n, rec.crc), bodies[i])
		if _, err := r.Get(requestRef("main", rec.n, rec.crc^1)); !errors.Is(err, ErrCorrupt) {
			t.Errorf("record %d: a ref with another record's CRC read: %v", rec.n, err)
		}
	}
}

// A record's CRC can start with a hex letter, even "b", and is still read as
// a record's CRC.
func TestRecordCRCStartingWithALetterIsARecordCRC(t *testing.T) {
	for _, sum := range []string{"bff285bb", "b0d00000", "deadbeef"} {
		id, err := parseRequestRef(event.BlobRef("requests/main.delta#1:" + sum))
		if err != nil || id.sum != sumRecord {
			t.Errorf("%s: %+v, %v; want a record's CRC", sum, id, err)
		}
	}
}

// If the last two records of a chain are lost and reissued, the new top record
// can match the old one byte for byte while the base under it differs. A ref
// with the record's CRC then reads the wrong body. One with the body's CRC
// fails.
func TestReissuedBaseUnderAMatchingTopRecordFails(t *testing.T) {
	s, dir := requestsFor(t)
	one := []byte(`{"system":"you are a helpful agent","messages":["turn one"`)
	two := append(slices.Clone(one), `,"turn two"`...)
	three := append(slices.Clone(two), `,"turn three"]}`...)
	put(t, s, "main", one)
	put(t, s, "main", two)
	ref := put(t, s, "main", three)
	s.Close()

	path := filepath.Join(dir, requestsDir, "main"+requestSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var recs []requestRecord
	var ends []int
	for pos := 0; pos < len(data); {
		rec, n := parseRequest(data[pos:])
		if n == 0 {
			t.Fatalf("no record at %d", pos)
		}
		pos += n
		recs, ends = append(recs, rec), append(ends, pos)
	}
	if len(recs) != 3 || recs[1].base != 1 || recs[2].base != 2 || recs[2].keep != len(two) {
		t.Fatalf("records %+v: want a chain of three, each on the one before", recs)
	}
	oldTop := slices.Clone(data[ends[1]:ends[2]])
	legacy := requestRef("main", 3, recs[2].crc)

	// Records 2 and 3 never reached the disk. Record 2 is reissued with a tail
	// of the same length, and record 3 is reissued exactly as it was.
	lost := slices.Clone(recs[1].tail)
	lost[len(lost)-3] ^= 'o' ^ 'O'
	reissued := data[:ends[0]:ends[0]]
	reissued, _ = appendRequestHeader(reissued, 2, 1, recs[1].keep, recs[1].end, lost)
	reissued = append(append(reissued, lost...), '\n')
	reissued = append(reissued, oldTop...)
	if err := os.WriteFile(path, reissued, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := headers(t, dir, "main"); len(got) != 3 || got[2].crc != recs[2].crc {
		t.Fatalf("reissued records %+v: want three, the top one as before", got)
	}

	r := NewRequestReader(dir)
	if got, err := r.Get(legacy); err != nil || bytes.Equal(got, three) {
		t.Fatalf("a record-CRC ref: Get = %q, %v; want the wrong body, unnoticed", got, err)
	}
	if got, err := r.Get(ref); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Get(%s) = %q, %v; want ErrCorrupt", ref, got, err)
	}
}

// Sync reads the same refs Get does.
func TestSyncAcceptsARefWithACRC(t *testing.T) {
	s, _ := requestsFor(t)
	ref := put(t, s, "main", []byte("x"))
	if !strings.Contains(string(ref), ":") {
		t.Fatalf("ref %s has no CRC", ref)
	}
	if err := s.Sync(ref); err != nil {
		t.Fatal(err)
	}
}

// On a case-insensitive volume two names differing by case would be one file, in
// which both threads number from one.
func TestThreadsDifferingByCaseKeepTheirOwnBodies(t *testing.T) {
	s, dir := requestsFor(t)
	a := []byte(`{"thread":"lower","secret":"AAAA"}`)
	b := []byte(`{"thread":"UPPER","secret":"BBBB"}`)
	refA := put(t, s, "agent-ab", a)
	refB := put(t, s, "AGENT-AB", b)
	refC := put(t, s, "Agent-Ab", b)
	refA2 := put(t, s, "agent-ab", append(bytes.Clone(a), "more"...))
	s.Close()

	r := NewRequestReader(dir)
	wantBody(t, r, refA, a)
	wantBody(t, r, refB, b)
	wantBody(t, r, refC, b)
	wantBody(t, r, refA2, append(bytes.Clone(a), "more"...))
	names, err := filepath.Glob(filepath.Join(dir, requestsDir, "*"+requestSuffix))
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 3 {
		t.Errorf("files: %v", names)
	}
	for _, name := range names {
		if base := filepath.Base(name); base != strings.ToLower(base) {
			t.Errorf("%s has an uppercase letter", base)
		}
	}
	if !strings.HasPrefix(string(refA), "requests/agent-ab.delta#") {
		t.Errorf("a lowercase name was hashed: %s", refA)
	}
}

// A recording from before names were hashed has its uppercase name in its refs
// and on its file. A writer coming back starts a hashed file beside it.
func TestLiteralChainFileFromAnOlderRecordingStillReads(t *testing.T) {
	s, dir := requestsFor(t)
	body := []byte("from an older build")
	ref := put(t, s, "old", body)
	s.Close()
	requests := filepath.Join(dir, requestsDir)
	if err := os.Rename(filepath.Join(requests, "old"+requestSuffix), filepath.Join(requests, "Agent-AB"+requestSuffix)); err != nil {
		t.Fatal(err)
	}
	_, n, _ := strings.Cut(string(ref), "#")
	literal := event.BlobRef("requests/Agent-AB" + requestSuffix + "#" + n)
	wantBody(t, NewRequestReader(dir), literal, body)

	s = OpenRequests(dir)
	defer s.Close()
	newer := []byte("from this build")
	wantBody(t, NewRequestReader(dir), put(t, s, "Agent-AB", newer), newer)
	wantBody(t, NewRequestReader(dir), literal, body)
}

// After damage, resynchronising can land in a body whose bytes are a valid
// record. It must not be read as the record that really has that number.
func TestResyncCannotPassAForgedRecordOffAsAGoodOne(t *testing.T) {
	s, dir := requestsFor(t)
	good := []byte("the real first request")
	ref := put(t, s, "other", good)

	evil := []byte("forged bytes, valid crc")
	forged, _ := appendRequestHeader(nil, 1, 0, 0, 0, evil)
	forged = append(append(forged, evil...), '\n')
	body := append([]byte("uploaded file:\n"), forged...)
	put(t, s, "other", append(body, strings.Repeat("x", 200)...))
	s.Close()

	path := filepath.Join(dir, requestsDir, "other"+requestSuffix)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[bytes.Index(data, []byte(requestMagic+" 2 "))+len(requestMagic)+1] = '9'
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := NewRequestReader(dir).Get(ref)
	if err == nil && !bytes.Equal(got, good) {
		t.Fatalf("Get(%s) = %q with no error", ref, got)
	}
}

// Random edits, bodies prone to overlap, eviction and reopening all rebuild exactly.
func TestDeltaRoundTripProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for round := range 10 {
		dir := t.TempDir()
		s := OpenRequests(dir)
		type stored struct {
			ref  event.BlobRef
			body []byte
		}
		var all []stored
		threads := []event.ThreadID{"t0", "T1", "t2"}
		cur := map[event.ThreadID][]byte{}
		alpha := []byte("ab\n ")
		for i := range 400 {
			th := threads[rng.IntN(len(threads))]
			b := bytes.Clone(cur[th])
			switch rng.IntN(7) {
			case 0: // insert
				at := rng.IntN(len(b) + 1)
				ins := make([]byte, rng.IntN(50))
				for j := range ins {
					ins[j] = alpha[rng.IntN(len(alpha))]
				}
				b = append(b[:at:at], append(ins, b[at:]...)...)
			case 1: // delete
				if len(b) > 0 {
					at := rng.IntN(len(b))
					n := rng.IntN(len(b)-at) + 1
					b = append(b[:at:at], b[at+n:]...)
				}
			case 2: // shrink to a prefix
				b = b[:rng.IntN(len(b)+1)]
			case 3: // repeat
			case 4: // repeat its own end, the keep and end overlap shape
				if len(b) > 1 {
					b = append(b, b[len(b)/2:]...)
				}
			case 5:
				b = nil
			case 6: // a body that embeds record-like text
				b = append(b, "omni-req1 1 0 0 0 1 00000000\nx\n"...)
			}
			cur[th] = b
			all = append(all, stored{put(t, s, th, b), b})
			if i%97 == 96 {
				s.Close()
				s = OpenRequests(dir)
			}
		}
		s.Close()
		r := NewRequestReader(dir)
		for _, st := range all {
			got, err := r.Get(st.ref)
			if err != nil {
				t.Fatalf("round %d %s: %v", round, st.ref, err)
			}
			if !bytes.Equal(got, st.body) {
				t.Fatalf("round %d %s: wrong bytes", round, st.ref)
			}
		}
	}
}

// Every flipped bit and every cut of a thread's file ends in the right bytes or
// an error, for every ref.
func TestDeltaFileDamageSweep(t *testing.T) {
	t.Parallel()
	s, dir := requestsFor(t)
	bodies := [][]byte{
		[]byte(`{"m":[1],"tools":"TTTTTTTTTT"}`),
		[]byte(`{"m":[1,2],"tools":"TTTTTTTTTT"}`),
		[]byte(`{"m":[1,2,3],"tools":"TTTTTTTTTT"}`),
		[]byte(`{"m":[1,2],"tools":"TTTTTTTTTT"}`),
		[]byte(``),
		[]byte(`{"m":[1,2,3,4],"tools":"TTTTTTTTTT"}`),
	}
	var refs []event.BlobRef
	for _, b := range bodies {
		refs = append(refs, put(t, s, "main", b))
	}
	s.Close()
	path := filepath.Join(dir, requestsDir, "main"+requestSuffix)
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	check := func(label string) {
		t.Helper()
		r := NewRequestReader(dir)
		for i, ref := range refs {
			if got, err := r.Get(ref); err == nil && !bytes.Equal(got, bodies[i]) {
				t.Errorf("%s: %s silently wrong: %q", label, ref, got)
			}
		}
	}
	for i := range orig {
		for bit := range 8 {
			d := bytes.Clone(orig)
			d[i] ^= 1 << bit
			if err := os.WriteFile(path, d, 0o600); err != nil {
				t.Fatal(err)
			}
			check(fmt.Sprintf("flip byte %d bit %d", i, bit))
		}
	}
	for cut := range orig {
		if err := os.WriteFile(path, orig[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		// A writer coming back reissues numbers, which the refs must catch.
		s := OpenRequests(dir)
		s.warn = t.Logf
		ref := put(t, s, "main", []byte("after"))
		s.Close()
		check(fmt.Sprintf("cut %d", cut))
		if got, err := NewRequestReader(dir).Get(ref); err != nil || string(got) != "after" {
			t.Errorf("cut %d: new record reads %q, %v", cut, got, err)
		}
	}
}
