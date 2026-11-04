package sessionlog

import (
	"bytes"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// writeDeepChain writes a thread's file as a writer from before chains were
// capped would leave a run of identical requests: one snapshot, then records
// that each keep the whole of the one before. split > 0 has each record keep
// split bytes and reuse the rest as its end instead, so rebuild follows both.
func writeDeepChain(t testing.TB, dir string, depth int, body []byte, split int) []event.BlobRef {
	t.Helper()
	var file, hdr []byte
	var refs []event.BlobRef
	for n := uint64(1); n <= uint64(depth)+1; n++ {
		var crc uint32
		if n == 1 {
			hdr, crc = appendRequestHeader(hdr[:0], n, 0, 0, 0, body)
			file = append(append(append(file, hdr...), body...), '\n')
		} else {
			keep, end := len(body), 0
			if split > 0 {
				keep, end = split, len(body)-split
			}
			hdr, crc = appendRequestHeader(hdr[:0], n, n-1, keep, end, nil)
			file = append(append(file, hdr...), '\n')
		}
		refs = append(refs, requestRef("main", n, crc))
	}
	if err := os.MkdirAll(filepath.Join(dir, requestsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, requestsDir, "main"+requestSuffix), file, 0o600); err != nil {
		t.Fatal(err)
	}
	return refs
}

// rebuildStack rebuilds ref on a goroutine of its own and returns roughly the
// stack it grew to. A goroutine's stack isn't shrunk until a GC, so what it holds
// after Get returns is its peak.
func rebuildStack(t testing.TB, r *RequestReader, ref event.BlobRef) ([]byte, uint64) {
	t.Helper()
	type result struct {
		body  []byte
		stack uint64
		err   error
	}
	done := make(chan result)
	go func() {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		body, err := r.Get(ref)
		runtime.ReadMemStats(&after)
		done <- result{body, after.StackInuse - min(after.StackInuse, before.StackInuse), err}
	}()
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.body, res.stack
}

func chainDepths(t *testing.T, dir string) (snapshots, deepest int) {
	t.Helper()
	depth := 0
	for _, r := range headers(t, dir, "main") {
		depth++
		if r.base == 0 {
			snapshots++
			depth = 0
		}
		deepest = max(deepest, depth)
	}
	return snapshots, deepest
}

// A run of identical requests adds no tail, so only the depth cap cuts it.
func TestIdenticalRequestsCapTheChain(t *testing.T) {
	s, dir := requestsFor(t)
	body := bytes.Repeat([]byte("x"), 50000)
	const n = 3000
	var refs []event.BlobRef
	for range n {
		refs = append(refs, put(t, s, "main", body))
	}
	snapshots, deepest := chainDepths(t, dir)
	if deepest != maxChainDepth {
		t.Errorf("deepest chain %d, want the cap of %d", deepest, maxChainDepth)
	}
	if want := (n + maxChainDepth) / (maxChainDepth + 1); snapshots != want {
		t.Errorf("%d snapshots for %d identical requests, want %d", snapshots, n, want)
	}
	r := NewRequestReader(dir)
	for _, ref := range refs {
		wantBody(t, r, ref, body)
	}
}

// A log written before the cap can hold a chain thousands of records deep. It
// still reads, byte for byte, and rebuilding it doesn't grow the stack.
func TestDeepChainFromAnOlderLogStillReads(t *testing.T) {
	body := []byte("the same request, sent again and again")
	for _, split := range []int{0, 9} {
		dir := t.TempDir()
		refs := writeDeepChain(t, dir, 6000, body, split)
		r := NewRequestReader(dir)
		for _, i := range []int{0, 1, 511, 512, 513, 3000, len(refs) - 1} {
			wantBody(t, r, refs[i], body)
		}
		got, stack := rebuildStack(t, r, refs[len(refs)-1])
		if !bytes.Equal(got, body) {
			t.Fatalf("split %d: wrong bytes", split)
		}
		// Recursing took about 0.7 KB of stack a record, 4 MB here.
		if stack > 256<<10 {
			t.Errorf("split %d: rebuilding a 6000-deep chain grew the stack by %d KB", split, stack>>10)
		}
	}
}

func BenchmarkRebuildDeepChain(b *testing.B) {
	body := bytes.Repeat([]byte("x"), 50000)
	for _, depth := range []int{maxChainDepth, 6000} {
		b.Run("depth-"+strconv.Itoa(depth), func(b *testing.B) {
			dir := b.TempDir()
			refs := writeDeepChain(b, dir, depth, body, 0)
			r := NewRequestReader(dir)
			// Each read checks the body against the ref, as a ref written now asks.
			last := bodyRef("main", uint64(len(refs)), crc32.Checksum(body, requestCRC))
			_, stack := rebuildStack(b, r, last)
			for b.Loop() {
				if _, err := r.Get(last); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(stack>>10), "stack-KB")
		})
	}
}
