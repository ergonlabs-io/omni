package event

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func readFixture(t *testing.T, name string) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines [][]byte
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, append([]byte(nil), sc.Bytes()...))
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func TestAV1LogDecodes(t *testing.T) {
	for i, line := range readFixture(t, "entries-v1.jsonl") {
		var strict Entry
		if err := json.Unmarshal(line, &strict); err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		stored, err := decodeEntry(line)
		if err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		if _, ok := stored.Item.Body.(Unknown); ok {
			t.Errorf("line %d read as Unknown", i+1)
		}
		back, err := Marshal(stored)
		if err != nil || string(back) != string(line) {
			t.Errorf("line %d doesn't round trip:\n%s\n%s (%v)", i+1, back, line, err)
		}
	}
}

func TestANewerLogDecodesFromTheLog(t *testing.T) {
	lines := readFixture(t, "entries-newer.jsonl")
	var got []Entry
	for i, line := range lines {
		e, err := decodeEntry(line)
		if err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		got = append(got, e)
	}
	if n, ok := got[0].Item.Body.(Notice); !ok || got[0].Item.Version != 2 || n.Text != "a later item" {
		t.Errorf("a later version of a known kind: %#v", got[0].Item)
	}
	if u, ok := got[1].Item.Body.(Unknown); !ok || u.Type != "acme:widget" || u.Malformed != "" {
		t.Errorf("an unknown kind: %#v", got[1].Item)
	}
	u, ok := got[2].Item.Body.(Unknown)
	if !ok || u.Type != KindNotice || u.Malformed == "" || got[2].Item.ID != "i3" || got[2].Item.Version != 2 {
		t.Fatalf("a notice that doesn't decode: %#v", got[2].Item)
	}
	// It is still written back as it was read.
	raw, err := json.Marshal(got[2].Item)
	if err != nil || string(raw) != string(u.Raw) {
		t.Errorf("written back as %s (%v)", raw, err)
	}
	// What goes into a log is an Item, and still held to the schema.
	var strict Item
	if err := json.Unmarshal(u.Raw, &strict); err == nil {
		t.Error("Item.UnmarshalJSON took a notice that doesn't decode")
	}
}

func decodeEntry(line []byte) (Entry, error) {
	var e Entry
	err := json.Unmarshal(line, &e)
	return e, err
}

func TestDecodeStoredItemNeedsAKind(t *testing.T) {
	for _, data := range []string{`null`, `[]`, `"x"`, `{}`, `{"kind":""}`, `{"kind":7}`, `{"id":"i"`} {
		if it, err := DecodeStoredItem([]byte(data)); err == nil {
			t.Errorf("%s read as %#v", data, it)
		}
	}
}

// A mark that doesn't decode still taints: the other way round fails open.
func TestAStoredTaintThatDoesNotDecodeStillTaints(t *testing.T) {
	for _, data := range []string{
		`{"id":"i","kind":"taint","v":1,"reason":7,"source":"mcp:x","by":"page"}`,
		`{"id":"i","kind":"taint","v":"one","by":"page"}`,
		`{"id":7,"kind":"taint","v":1,"by":"page"}`,
		`{"kind":"taint","by":"page"}`,
	} {
		it, err := DecodeStoredItem([]byte(data))
		if err != nil {
			t.Errorf("%s: %v", data, err)
			continue
		}
		mark, ok := it.Body.(Taint)
		if !ok || mark.By != TaintPage || mark.Reason == "" || mark.Malformed == "" {
			t.Errorf("%s read as %#v", data, it.Body)
		}
		var strict Item
		if err := json.Unmarshal([]byte(data), &strict); err == nil {
			t.Errorf("Item.UnmarshalJSON took %s", data)
		}
	}
}
