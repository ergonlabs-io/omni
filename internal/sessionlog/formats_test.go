package sessionlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// The sessions in testdata/formats, as checked in. Each test reads a copy, as opening
// a session writes beside its log.
const (
	formatV1      = "v1-s1"      // as this release writes one
	formatUnnamed = "unnamed-s2" // from before meta.json named its format
	formatExtra   = "extra-s3"   // with fields, in meta.json, the envelope and an item, this build doesn't know
	formatNewer   = "newer-s4"   // format 2, from a newer omni
)

// copyFormats copies testdata/formats to a new store root.
func copyFormats(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join("testdata", "formats")
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		dst := filepath.Join(root, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// checkFixtureEntries checks what every readable fixture holds: a message and its
// answer, an unknown kind, a notice that doesn't decode, and a good notice after it.
func checkFixtureEntries(t *testing.T, id event.SessionID, entries []event.Entry) {
	t.Helper()
	want := 5
	if id == formatExtra {
		want = 6
	}
	if len(entries) != want {
		t.Fatalf("%s: %d entries, want %d", id, len(entries), want)
	}
	for i, e := range entries {
		if e.Seq != uint64(i+1) || e.SessionID != id {
			t.Errorf("%s: entry %d is seq %d of %s", id, i, e.Seq, e.SessionID)
		}
	}
	if _, ok := entries[0].Item.Body.(event.UserMessage); !ok || entries[0].TurnID != "t1" {
		t.Errorf("%s: seq 1 is %T in turn %q", id, entries[0].Item.Body, entries[0].TurnID)
	}
	if _, ok := entries[1].Item.Body.(event.AssistantMessage); !ok {
		t.Errorf("%s: seq 2 is %T", id, entries[1].Item.Body)
	}
	if u, ok := entries[2].Item.Body.(event.Unknown); !ok || u.Type != "acme:widget" || u.Malformed != "" {
		t.Errorf("%s: seq 3 is %#v, want an unknown kind", id, entries[2].Item.Body)
	}
	if u, ok := entries[3].Item.Body.(event.Unknown); !ok || u.Type != event.KindNotice || u.Malformed == "" || entries[3].Item.ID != "i4" {
		t.Errorf("%s: seq 4 is %#v, want the bad notice kept as Unknown", id, entries[3].Item)
	}
	if n, ok := entries[4].Item.Body.(event.Notice); !ok || n.Text != "after the bad one" {
		t.Errorf("%s: seq 5 is %#v", id, entries[4].Item.Body)
	}
	if id == formatExtra {
		if n, ok := entries[5].Item.Body.(event.Notice); !ok || entries[5].Item.Version != 2 || n.Text != "from a later omni" {
			t.Errorf("%s: seq 6 is %#v", id, entries[5].Item)
		}
	}
}

func TestCheckedInSessionsAreOpenedReadAndSubscribedTo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, id := range []event.SessionID{formatV1, formatUnnamed, formatExtra} {
		t.Run(string(id), func(t *testing.T) {
			s := NewStore(copyFormats(t))
			peeked, err := s.Peek(ctx, id, 1)
			if err != nil {
				t.Fatalf("peek: %v", err)
			}
			checkFixtureEntries(t, id, peeked)

			lease, err := s.Acquire(ctx, id)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			defer lease.Release()
			log, err := s.Open(ctx, id)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer log.Close()
			read, err := log.Read(ctx, 1, 0)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			checkFixtureEntries(t, id, read)

			sub, err := log.Subscribe(ctx, 1)
			if err != nil {
				t.Fatalf("subscribe: %v", err)
			}
			var got []event.Entry
			for len(got) < len(read) {
				select {
				case e, ok := <-sub.Entries():
					if !ok {
						t.Fatalf("subscription ended after %d: %v", len(got), sub.Err())
					}
					got = append(got, e)
				case <-ctx.Done():
					t.Fatalf("subscription gave %d entries", len(got))
				}
			}
			checkFixtureEntries(t, id, got)

			// What this build appends after them reads back too.
			if _, err := log.Append(ctx, lease.Epoch(), event.Item{ID: "i9", Body: event.Notice{Level: "info", Code: "c", Text: "added"}}); err != nil {
				t.Fatalf("append: %v", err)
			}
		})
	}
}

func TestANewerSessionIsRefusedWithASentence(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var warnings []string
	s := NewStoreWarningTo(copyFormats(t), func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})

	check := func(what string, err error) {
		t.Helper()
		var newer *NewerFormatError
		if !errors.Is(err, ErrNewerFormat) || !errors.As(err, &newer) {
			t.Errorf("%s: %v, want a NewerFormatError", what, err)
			return
		}
		msg := err.Error()
		for _, want := range []string{"session newer-s4", "newer omni", "format 2", "reads format 1", "update omni"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: %q doesn't say %q", what, msg, want)
			}
		}
	}
	_, err := s.Open(ctx, formatNewer)
	check("open", err)
	_, err = s.Acquire(ctx, formatNewer)
	check("acquire", err)
	_, err = s.Hold(ctx, formatNewer)
	check("hold", err)
	_, err = s.Get(ctx, formatNewer)
	check("get", err)
	_, err = s.Peek(ctx, formatNewer, 1)
	check("peek", err)
	_, _, err = s.Scan(ctx, formatNewer, Cursor{}, func(Line) error { return nil })
	check("scan", err)
	_, _, err = s.Create(ctx, event.SessionMeta{ID: formatNewer, Kind: "native"})
	if !errors.Is(err, ErrExists) {
		t.Errorf("create over it: %v, want ErrExists", err)
	}

	sessions, err := s.List(ctx, event.SessionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 {
		t.Errorf("listed %d sessions, want the 3 this build reads", len(sessions))
	}
	for _, m := range sessions {
		if m.ID == formatNewer {
			t.Error("listed the newer session")
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "newer omni") {
		t.Errorf("warnings %q, want one about the newer session", warnings)
	}

	// Nothing was written into it.
	if _, err := os.Stat(filepath.Join(s.(*fileStore).root, string(formatNewer), leaseFile)); !os.IsNotExist(err) {
		t.Errorf("a lease file was made in the newer session: %v", err)
	}
}

func TestMetaNamesItsFormat(t *testing.T) {
	ctx := context.Background()
	root := copyFormats(t)
	s := NewStore(root)
	log, lease, err := s.Create(ctx, event.SessionMeta{ID: "made", Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	log.Close()
	lease.Release()
	formatOf := func(id string) map[string]json.RawMessage {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, id, metaFile))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	if f := formatOf("made"); string(f["format"]) != "1" {
		t.Errorf("a new session's meta.json has format %s", f["format"])
	}
	// A session from before the format was named says so once a lease has moved it,
	// and one with fields this build doesn't know keeps them.
	for _, id := range []event.SessionID{formatUnnamed, formatExtra} {
		lease, err := s.Acquire(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		lease.Release()
	}
	if f := formatOf(formatUnnamed); string(f["format"]) != "1" {
		t.Errorf("the unnamed session's format is %s after a lease", f["format"])
	}
	f := formatOf(formatExtra)
	if compact(t, f["labels"]) != `["later"]` || compact(t, f["retention"]) != `{"keepDays":30}` {
		t.Errorf("fields this build doesn't know were lost: %s %s", f["labels"], f["retention"])
	}
}

func compact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// Readers depend on the envelope's field order: lineSeq reads seq from the front, and
// splitEntry takes the rest apart in order, with the item last. It is part of the
// format, so a change to Entry that moves a field needs a new Format.
func TestTheEnvelopeKeepsItsFieldOrder(t *testing.T) {
	e := event.Entry{Seq: 7, SessionID: "s", Epoch: 2, TurnID: "t", EmittedAtMs: 9,
		Item: event.Item{ID: "i", Body: event.Notice{Level: "info", Code: "c", Text: "x"}}}
	line, err := event.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	line = append(line, '\n')
	want := `{"seq":7,"sessionId":"s","epoch":2,"turnId":"t","emittedAtMs":9,"item":{"id":"i","kind":"notice","v":1,`
	if !bytes.HasPrefix(line, []byte(want)) || !bytes.HasSuffix(line, entryEnd) {
		t.Fatalf("an entry is written as\n%s\nwhich doesn't start\n%s", line, want)
	}
	if _, ok := splitEntry(line); !ok {
		t.Error("splitEntry can't take apart what is written")
	}
	if seq, ok := lineSeq(line); !ok || seq != 7 {
		t.Errorf("lineSeq read %d, %v", seq, ok)
	}
	if ms, id, kind, ok := itemHead(line); !ok || ms != 9 || id != "i" || kind != event.KindNotice {
		t.Errorf("itemHead read %d %q %q %v", ms, id, kind, ok)
	}
	// Without the turn, the rest close up.
	e.TurnID = ""
	line, _ = event.Marshal(e)
	if !bytes.HasPrefix(line, []byte(`{"seq":7,"sessionId":"s","epoch":2,"emittedAtMs":9,"item":{`)) {
		t.Errorf("an entry with no turn is written as %s", line)
	}
}
