package peerproto

import (
	"bytes"
	"testing"
)

// The sizes the CLI reference gives for envelopes on the hybrid suite.
func TestEnvelopeSizesAreAsDocumented(t *testing.T) {
	a, b, _ := pair2(t)
	if hl != 1167 {
		t.Errorf("header is %d bytes", hl)
	}
	smallest := seal(t, a.sender, a.to(t, b), Message{Type: "x"})
	if n := len(smallest.Envelope); n != 1439 {
		t.Errorf("the smallest envelope is %d bytes", n)
	}
	three := seal(t, a.sender, a.to(t, b), Message{Type: "note", Body: bytes.Repeat([]byte("x"), 3000)})
	if n := len(three.Envelope); n < 4400 || n > 4600 {
		t.Errorf("a 3000-byte message is %d bytes", n)
	}
	if n := len(b.bundle(t).Marshal()); n < 1250 || n > 1350 {
		t.Errorf("a bundle is %d bytes", n)
	}
}
