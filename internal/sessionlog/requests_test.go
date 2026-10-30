package sessionlog

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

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
