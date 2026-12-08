package sessionlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestDecodeEntryMatchesTheJSONDecoder(t *testing.T) {
	item := func(id string) event.Item {
		return event.Item{ID: event.ItemID(id), Version: event.Version, Body: event.Notice{Level: "info", Code: "c", Text: `a "quoted" }} line`}}
	}
	for name, e := range map[string]event.Entry{
		"plain":   {Seq: 1, SessionID: "s", Epoch: 2, EmittedAtMs: 3, Item: item("i")},
		"turn":    {Seq: 12345, SessionID: "s", Epoch: 2, TurnID: "turn_1", EmittedAtMs: 3, Item: item("i")},
		"escaped": {Seq: 1, SessionID: `s"x`, Epoch: 2, EmittedAtMs: 3, Item: item(`i"d`)},
	} {
		t.Run(name, func(t *testing.T) {
			line, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			line = append(line, '\n')
			var want event.Entry
			if err := json.Unmarshal(line, &want); err != nil {
				t.Fatal(err)
			}
			got, err := decodeEntry(line)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestDecodeEntryRefusesWhatHasNoItemToKeep(t *testing.T) {
	good := `{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1,"item":{"id":"i","kind":"notice","v":1,"level":"info","code":"c","text":"t"}}`
	for name, line := range map[string]string{
		"no item":       `{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1}`,
		"item not JSON": strings.Replace(good, `"level":"info"`, `"level":`, 1),
		"no kind":       strings.Replace(good, `"kind":"notice",`, "", 1),
		"no epoch":      strings.Replace(good, `"epoch":1,`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeEntry([]byte(line + "\n")); err == nil {
				t.Errorf("accepted %s", line)
			}
		})
	}
	if _, err := decodeEntry([]byte(good + "\n")); err != nil {
		t.Errorf("refused the good line: %v", err)
	}
}

// A known item that doesn't decode is kept as Unknown, with the reason, on both the
// quick road and the slow one, so one bad item doesn't hide a session.
func TestDecodeEntryKeepsABadKnownItemAsUnknown(t *testing.T) {
	good := `{"seq":1,"sessionId":"s","epoch":1,"emittedAtMs":1,"item":{"id":"i","kind":"notice","v":1,"level":"info","code":"c","text":"t"}}`
	// The envelope's fields out of order, which only the slow road reads.
	slow := func(line string) string {
		return strings.Replace(line, `{"seq":1,"sessionId":"s",`, `{"sessionId":"s","seq":1,`, 1)
	}
	for name, line := range map[string]string{
		"no id":         strings.Replace(good, `"id":"i",`, "", 1),
		"no version":    strings.Replace(good, `"v":1,`, "", 1),
		"missing field": strings.Replace(good, `"code":"c",`, "", 1),
		"wrong type":    strings.Replace(good, `"text":"t"`, `"text":7`, 1),
		"bad head":      strings.Replace(good, `"v":1`, `"v":"one"`, 1),
	} {
		for road, line := range map[string]string{"quick": line, "slow": slow(line)} {
			t.Run(name+"/"+road, func(t *testing.T) {
				e, err := decodeEntry([]byte(line + "\n"))
				if err != nil {
					t.Fatalf("refused %s: %v", line, err)
				}
				u, ok := e.Item.Body.(event.Unknown)
				if !ok || u.Type != event.KindNotice || u.Malformed == "" {
					t.Fatalf("body is %#v, want an Unknown notice that says why", e.Item.Body)
				}
				if e.Seq != 1 || e.SessionID != "s" {
					t.Errorf("envelope is %+v", e)
				}
				item := line[strings.Index(line, `"item":`)+len(`"item":`) : len(line)-1]
				if string(u.Raw) != item {
					t.Errorf("raw is %s, want %s", u.Raw, item)
				}
			})
		}
	}
}

func TestWholeLine(t *testing.T) {
	good := `{"seq":7,"sessionId":"s","item":{"id":"i"}}` + "\n"
	if seq, ok := wholeLine([]byte(good)); !ok || seq != 7 {
		t.Errorf("good line: %d, %v", seq, ok)
	}
	for name, line := range map[string]string{
		"cut short":     good[:len(good)-5],
		"no newline":    good[:len(good)-1],
		"zeros inside":  strings.Replace(good, `"sessionId"`, "\x00\x00\x00\x00\x00", 1),
		"all zeros":     "\x00\x00\x00\n",
		"seq zero":      strings.Replace(good, `"seq":7`, `"seq":0`, 1),
		"seq not there": strings.Replace(good, `"seq":7`, `"seq":x`, 1),
		"seq overflows": strings.Replace(good, `"seq":7`, `"seq":99999999999999999999999`, 1),
		"another shape": strings.Replace(good, `{"seq":7,`, `{"sessionId":"t",`, 1),
	} {
		if _, ok := wholeLine([]byte(line)); ok {
			t.Errorf("%s: accepted %q", name, line)
		}
	}
}

func bigItem(i int, size int) event.Item {
	return event.Item{ID: event.ItemID(fmt.Sprintf("itm_%d", i)), Body: event.Notice{Level: "info", Code: "c", Text: strings.Repeat("x", size)}}
}

// Lines longer than a read buffer are the case nextLine has to get right, on
// each path that uses it.
func TestLinesLongerThanTheBuffer(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses")
	sizes := []int{10, 1 << 18, 10, 1 << 19, 10}
	for i := range 3 * indexEvery {
		if _, err := l.Append(ctx, 1, bigItem(i, sizes[i%len(sizes)])); err != nil {
			t.Fatal(err)
		}
	}
	for _, seq := range []uint64{1, 2, 4, 255, 256, 257, 3 * indexEvery} {
		got, err := l.Read(ctx, seq, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Seq != seq {
			t.Fatalf("read %d: %+v", seq, got)
		}
		if want := sizes[(seq-1)%uint64(len(sizes))]; len(got[0].Item.Body.(event.Notice).Text) != want {
			t.Errorf("seq %d lost its text", seq)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if head := reopen(t, s, "ses").Head(); head != 3*indexEvery {
		t.Errorf("head after a rescan = %d", head)
	}
}

func scanAll(t *testing.T, s *fileStore, id event.SessionID, from Cursor) (Cursor, []uint64) {
	t.Helper()
	var seqs []uint64
	pos, _, err := s.Scan(ctx, id, from, func(l Line) error {
		seqs = append(seqs, l.Seq)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return pos, seqs
}

func TestScanResumesWhereItStopped(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 1024 })
	l := create(t, s, "ses")
	appendN(t, l, 40)
	pos, seqs := scanAll(t, s, "ses", Cursor{})
	if len(seqs) != 40 || pos.Seq != 40 {
		t.Fatalf("first scan: %v, %+v", seqs, pos)
	}
	if pos.Segment < 2 {
		t.Fatalf("the test needs several segments, got %+v", pos)
	}
	if _, more := scanAll(t, s, "ses", pos); len(more) != 0 {
		t.Errorf("nothing new, found %v", more)
	}
	for i := range 40 {
		if _, err := l.Append(ctx, 1, toolIntent(100+i)); err != nil {
			t.Fatal(err)
		}
	}
	pos, seqs = scanAll(t, s, "ses", pos)
	if len(seqs) != 40 || seqs[0] != 41 || pos.Seq != 80 {
		t.Errorf("second scan: %v, %+v", seqs, pos)
	}
}

func TestScanGivesKindAndIDWithoutDecoding(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses")
	if _, err := l.Append(ctx, 1, toolIntent(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, 1, event.Item{ID: ClientItemPrefix + "abc", Body: event.Notice{Level: "info", Code: "c", Text: "t"}}); err != nil {
		t.Fatal(err)
	}
	var lines []Line
	if _, _, err := s.Scan(ctx, "ses", Cursor{}, func(l Line) error {
		l.raw = append([]byte(nil), l.raw...)
		lines = append(lines, l)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if lines[0].ID != "itm_1" || lines[0].Kind != event.KindToolCall || ClientItem(lines[0].ID) {
		t.Errorf("first = %+v", lines[0])
	}
	if lines[1].Kind != event.KindNotice || !ClientItem(lines[1].ID) {
		t.Errorf("second = %+v", lines[1])
	}
	e, err := lines[1].Entry()
	if err != nil || e.Item.Body.(event.Notice).Text != "t" {
		t.Errorf("entry = %+v, %v", e, err)
	}
}

func TestScanStopsAtATornTailAndPicksUpWhenItsDone(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses")
	appendN(t, l, 3)
	path := segmentPath(logDir(s, "ses"), 1)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dropWatermark(t, logDir(s, "ses")) // nothing was fsynced, so this is only a tear
	cut := int64(len(data) - 10)
	if err := os.Truncate(path, cut); err != nil {
		t.Fatal(err)
	}
	pos, seqs := scanAll(t, s, "ses", Cursor{})
	if len(seqs) != 2 || pos.Seq != 2 {
		t.Fatalf("torn: %v, %+v", seqs, pos)
	}
	if changed, err := s.Changed("ses", pos); err != nil || !changed {
		t.Errorf("a partial line must be looked at again: %v, %v", changed, err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	pos, seqs = scanAll(t, s, "ses", pos)
	if len(seqs) != 1 || seqs[0] != 3 {
		t.Errorf("finished: %v, %+v", seqs, pos)
	}
}

func TestScanFromACursorThatNoLongerFits(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses")
	appendN(t, l, 3)
	pos, _ := scanAll(t, s, "ses", Cursor{})
	for name, bad := range map[string]Cursor{
		"mid line":     {Segment: pos.Segment, Offset: pos.Offset - 5, Seq: pos.Seq},
		"seq mismatch": {Segment: pos.Segment, Offset: 0, Seq: 40},
		"no segment":   {Segment: pos.Segment + 5, Offset: 0, Seq: 40},
	} {
		if _, _, err := s.Scan(ctx, "ses", bad, func(Line) error { return nil }); !errors.Is(err, ErrStaleCursor) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestChanged(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 1024 })
	l := create(t, s, "ses")
	if changed, err := s.Changed("ses", Cursor{}); err != nil || changed {
		t.Errorf("an empty log: %v, %v", changed, err)
	}
	appendN(t, l, 1)
	if changed, err := s.Changed("ses", Cursor{}); err != nil || !changed {
		t.Errorf("nothing read yet: %v, %v", changed, err)
	}
	pos, _ := scanAll(t, s, "ses", Cursor{})
	if changed, err := s.Changed("ses", pos); err != nil || changed {
		t.Errorf("nothing new: %v, %v", changed, err)
	}
	appendN(t, l, 1)
	if changed, err := s.Changed("ses", pos); err != nil || !changed {
		t.Errorf("an append: %v, %v", changed, err)
	}
	// A segment that ended exactly where the position did, with the next begun.
	pos, _ = scanAll(t, s, "ses", pos)
	for first := pos.Segment; pos.Segment == first; {
		appendN(t, l, 1)
		pos, _ = scanAll(t, s, "ses", pos)
	}
	sealed := Cursor{Segment: pos.Segment - 1}
	info, err := os.Stat(segmentPath(logDir(s, "ses"), sealed.Segment))
	if err != nil {
		t.Fatal(err)
	}
	sealed.Offset = info.Size()
	if changed, err := s.Changed("ses", sealed); err != nil || !changed {
		t.Errorf("a new segment: %v, %v", changed, err)
	}
}

func TestIDsAndForeign(t *testing.T) {
	s, _ := newStore(t)
	create(t, s, "ses")
	old := filepath.Join(s.root, "recording")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, metaFile), []byte(`{"id":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.root, "stray"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ids, err := s.IDs(ctx)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ids = %v, %v", ids, err)
	}
	if s.Foreign("ses") || !s.Foreign("recording") {
		t.Error("told a session from a recording wrongly")
	}
}

func walkFrom(t *testing.T, s *fileStore, id event.SessionID, from uint64) []uint64 {
	t.Helper()
	var seqs []uint64
	if err := s.Walk(ctx, id, from, func(l Line) error {
		seqs = append(seqs, l.Seq)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return seqs
}

func TestWalkStartsAtAnySeq(t *testing.T) {
	s, _ := newStore(t, func(o *options) { o.segmentBytes = 64 << 10 })
	l := create(t, s, "ses")
	const entries = 3*indexEvery + 7
	appendN(t, l, entries)
	if pos, _ := scanAll(t, s, "ses", Cursor{}); pos.Segment < 2 {
		t.Fatalf("the test needs several segments, got %+v", pos)
	}
	for _, from := range []uint64{0, 1, 2, indexEvery - 1, indexEvery, indexEvery + 1, 2 * indexEvery, entries} {
		got := walkFrom(t, s, "ses", from)
		first := max(from, 1)
		if len(got) != int(entries-first+1) || got[0] != first {
			t.Errorf("from %d: %d entries starting at %d", from, len(got), got[0])
		}
	}
	if got := walkFrom(t, s, "ses", entries+1); len(got) != 0 {
		t.Errorf("past the end: %v", got)
	}
}

func TestWalkSkipsWhatItDoesNotNeed(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses")
	appendN(t, l, 3*indexEvery)
	pos, err := s.near("ses", 2*indexEvery+1)
	if err != nil {
		t.Fatal(err)
	}
	if pos.Seq != 2*indexEvery-1 || pos.Offset == 0 {
		t.Errorf("position %+v should come from the index", pos)
	}
}

func TestWalkOutlivesABadIndex(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses")
	appendN(t, l, 3*indexEvery)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(s.root, "ses", "log", "000001.idx")
	data, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 2*indexRecordBytes {
		t.Fatalf("the test needs an index, got %d bytes", len(data))
	}
	data[indexRecordBytes+15]++ // the second record's offset, into the middle of a line
	if err := os.WriteFile(idx, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := walkFrom(t, s, "ses", 2*indexEvery); len(got) != indexEvery+1 || got[0] != 2*indexEvery {
		t.Errorf("got %d entries starting at %d", len(got), got[0])
	}
}

// Only an fsynced line gets away with the quick check. Past that, damage that
// leaves a line looking whole is still a tear.
func TestWhatTheWatermarkDoesNotCoverHasToParse(t *testing.T) {
	s, _ := newStore(t)
	l := create(t, s, "ses")
	appendN(t, l, 4)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	dir := logDir(s, "ses")
	path := segmentPath(dir, 1)
	offsets := lineOffsets(t, path)
	overwrite(t, path, offsets[3]+len(`{"seq":4,"sessionId":"ses","epoch":1,`), "!")

	if got, err := s.Peek(ctx, "ses", 0); !errors.Is(err, ErrCorrupt) {
		t.Errorf("under the watermark: %d entries, %v", len(got), err)
	}
	setWatermark(t, dir, watermark{1, 3, int64(offsets[3])})
	got, err := s.Peek(ctx, "ses", 0)
	if err != nil {
		t.Fatal(err)
	}
	checkSeqs(t, got, 1, 3)
	if l := reopen(t, s, "ses"); l.Head() != 3 {
		t.Errorf("head after a reopen = %d", l.Head())
	}
}
