package sessionlog

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fuzzSeeds are lines as a log holds them, and the ways one goes wrong.
func fuzzSeeds(f *testing.F) [][]byte {
	f.Helper()
	var seeds [][]byte
	for _, name := range []string{formatV1, formatExtra, formatNewer} {
		data, err := os.ReadFile(filepath.Join("testdata", "formats", name, "log", "000001.seg"))
		if err != nil {
			f.Fatal(err)
		}
		seeds = append(seeds, data)
		seeds = append(seeds, bytes.SplitAfter(data, []byte("\n"))...)
	}
	return append(seeds,
		[]byte("\x00\x00\x00\n"),
		[]byte(`{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1,"item":{"id":"i","kind":"notice","v":1}}`+"\n"),
		[]byte(`{"seq":18446744073709551615,"sessionId":"s","epoch":1,"emittedAtMs":1,"item":{}}`+"\n"),
		[]byte(`{"seq":1,"sessionId":"s\"","epoch":1,"emittedAtMs":1,"item":{"kind":"x:y"}}`+"\n"),
	)
}

func FuzzDecodeEntry(f *testing.F) {
	for _, s := range fuzzSeeds(f) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		e, err := decodeEntry(line)
		if err != nil {
			return
		}
		if e.Item.Body == nil {
			t.Fatalf("decoded %q with no body", line)
		}
		if split, ok := splitEntry(line); ok && split.entry.Seq != e.Seq {
			t.Fatalf("seq %d, but the line starts with %d", e.Seq, split.entry.Seq)
		}
	})
}

func FuzzScanSegment(f *testing.F) {
	for _, s := range fuzzSeeds(f) {
		f.Add(s, uint64(0), int64(0))
		f.Add(s, uint64(1), int64(len(s)/2))
	}
	f.Fuzz(func(t *testing.T, data []byte, first uint64, claimed int64) {
		path := filepath.Join(t.TempDir(), "000001.seg")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if claimed < 0 || claimed > int64(len(data)) {
			claimed = 0
		}
		s, err := scanSegment(path, first, claimed)
		if err != nil {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("scanSegment: %v", err)
			}
			return
		}
		if s.good > s.size || s.size > int64(len(data)) {
			t.Fatalf("good %d, size %d, of %d bytes", s.good, s.size, len(data))
		}
		if s.first > s.last || (s.first == 0) != (s.good == 0) {
			t.Fatalf("first %d, last %d, good %d", s.first, s.last, s.good)
		}
		if first != 0 && s.first != 0 && s.first != first {
			t.Fatalf("started at %d, want %d", s.first, first)
		}
		for i, r := range s.index {
			if r.offset < 0 || r.offset >= s.good || r.seq%indexEvery != 0 || (i > 0 && r.seq <= s.index[i-1].seq) {
				t.Fatalf("index %+v", s.index)
			}
		}
	})
}

func FuzzScanTail(f *testing.F) {
	for _, s := range fuzzSeeds(f) {
		f.Add(s, uint64(0))
		f.Add(s, uint64(3))
	}
	f.Fuzz(func(t *testing.T, data []byte, last uint64) {
		s := segmentScan{last: last, good: 10, size: 10}
		err := scanTail(bufio.NewReader(bytes.NewReader(data)), "seg", &s)
		if err != nil {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("scanTail: %v", err)
			}
			return
		}
		if s.size != 10+int64(len(data)) || s.good != 10 || s.last != last {
			t.Fatalf("scan is %+v after %d bytes", s, len(data))
		}
	})
}
