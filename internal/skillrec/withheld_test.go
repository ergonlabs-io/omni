package skillrec

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// A typed value is withheld unless it is known not to be a secret: whatever the
// browser said of the field, a secret, a card number, a code or a person's password
// leaves no capture, no HMAC and no keyframe anywhere in the recording, and a secret
// <select> is marked secret. Plain text, dates and numbers are still kept.
func TestTypedValuesAreWithheldUnlessKnownSafe(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	field := map[string]any{"role": "textbox", "name": "Field", "matches": 1}
	hmac := strings.Repeat("a", 64)
	withheld := []struct {
		name   string
		value  string
		secret bool
	}{
		{"a field the browser called secret", "correct horse", true},
		{"a card number", "4111 1111 1111 1111", false},
		{"a six-digit code", "493817", false},
		{"a person's password in a field the browser missed", "Tr0ub4dor&3", false},
		{"a short mixed password", "hunter2", false},
	}
	seq := 0
	for _, c := range withheld {
		seq++
		pane.push(step(seq, KindType, "/x", map[string]any{"class": "type", "target": field, "under": true, "secret": c.secret, "value": c.value, "value_hmac": hmac}))
		pane.frames[seq] = frame(t, 20, 20, Rect{X: 2, Y: 2, W: 10, H: 10})
	}
	// A value the browser held back, from a field it didn't call secret, as on a
	// sign-in page: no keyframe either.
	seq++
	heldSeq := seq
	pane.push(step(seq, KindType, "/x", map[string]any{"class": "type", "target": field, "under": true, "value": nil}))
	pane.frames[seq] = frame(t, 20, 20, Rect{X: 2, Y: 2, W: 10, H: 10})
	seq++
	selectSeq := seq
	pane.push(step(seq, KindSelect, "/x", map[string]any{"class": "type", "target": map[string]any{"role": "combobox", "name": "Expiry month", "matches": 1}, "under": true, "secret": true, "option": "07 - July"}))
	pane.frames[seq] = frame(t, 20, 20, Rect{X: 2, Y: 2, W: 10, H: 10})
	kept := []string{"hello there", "London", "O'Brien", "2026-11-14", "$250", "pat-the-user"}
	firstKept := seq + 1
	for _, v := range kept {
		seq++
		pane.push(step(seq, KindType, "/x", map[string]any{"class": "type", "target": field, "under": true, "value": v, "value_hmac": hmac}))
		pane.frames[seq] = frame(t, 20, 20, Rect{X: 2, Y: 2, W: 10, H: 10})
	}
	drain(t, rec)
	tr, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Events) != seq {
		t.Fatalf("%s", dump(t, tr))
	}
	for i, c := range withheld {
		e := tr.Events[i]
		if e.ValueRef != "" || e.ValueHMAC != "" || e.FrameRef != "" || (!e.Secret && !e.ValueWithheld) || e.Secret != c.secret {
			t.Errorf("%s kept something: %+v", c.name, e)
		}
	}
	if e := tr.Events[heldSeq-1]; e.ValueRef != "" || e.FrameRef != "" {
		t.Errorf("a value the browser held back: %+v", e)
	}
	if e := tr.Events[selectSeq-1]; !e.Secret || e.OptionRef != "" || e.FrameRef != "" {
		t.Errorf("a secret <select>: %+v", e)
	}
	for i, v := range kept {
		e := tr.Events[firstKept-1+i]
		if e.ValueWithheld || e.Secret || e.ValueRef == "" || e.ValueHMAC != hmac || e.FrameRef == "" {
			t.Errorf("plain %q wasn't kept: %+v", v, e)
		}
	}
	fs, err := s.Frames("prj_a", rec.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != len(kept) {
		t.Errorf("frames: got %d, want only the %d plain steps'", len(fs), len(kept))
	}
	for path, data := range files(t, rec.r.dir) {
		// The capture key is random hex, which can hold a short digit string by chance.
		if filepath.Base(path) == "key" && filepath.Base(filepath.Dir(path)) == "captures" {
			continue
		}
		for _, c := range withheld {
			if strings.Contains(data, c.value) {
				t.Errorf("%s holds %q", path, c.value)
			}
		}
		if strings.Contains(data, "07 - July") {
			t.Errorf("%s holds the secret option", path)
		}
	}
}

func TestPlainValue(t *testing.T) {
	kept := []string{
		"hello there", "London", "Saint-Denis", "St.", "O'Brien", "2026-11-14", "11/14/2026", "AAPL", "New York, NY",
		"$1,200.50", "€ 30", "15%", "12 kg", "250 USD", "Meet me at noon.", "pat-the-user",
	}
	withheld := []string{
		"", "  ", "hunter2", "Tr0ub4dor&3", "P@ssw0rd", "abc_def",
		"493817", "4111 1111 1111 1111", "pat@example.com", "sk-abcdef0123456789abcdef0123456789",
		// Two words or more, each of which has to be plain on its own.
		"hunter2 hunter2", "Tr0ub4dor &3", "p@ss word", "a1b2 c3d4", "code 493817", "user: admin pass: hunter2", "12 / 27",
		// Digits with letters stuck on, which a unit only follows after a space.
		"12345qwe", "1234abc", "7up",
		// Bare numbers, and codes split by a separator.
		"123", "12", "123.456", "123,456", "250", "3 apples",
		// Letters that don't make a word.
		"qWxZpLmNoKjIhUgYfTdRsEaW", "deadbeefcafe", "abcd-efgh-ijkl-mnop", "eyJhbGciOi.eyJzdWIi.sig",
		"xkcdq", "ABCDEFGH", "aaaaaaaaaaaaaaaaaaaaaaaaa", "-abc", "abc-", "a--b",
	}
	for _, v := range kept {
		if !plainValue(v) {
			t.Errorf("plainValue(%q) withheld it", v)
		}
	}
	for _, v := range withheld {
		if plainValue(v) {
			t.Errorf("plainValue(%q) kept it", v)
		}
	}
}
