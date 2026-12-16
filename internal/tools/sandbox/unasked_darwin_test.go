package sandbox

import "testing"

// Linux's sandbox gives a command a /dev of its own, so this is the Mac's alone.

// An unasked command can't open a terminal, where it could write over the question a
// person reads, or read what they type.
func TestUnaskedOpensNoTerminal(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	// The asked command can: what follows is the lane's doing.
	if out, code := b.sh(t, `test -e /dev/ptmx && : < /dev/ptmx`); code != 0 {
		t.Skipf("an asked command can't open /dev/ptmx here either: %s", out)
	}
	for _, dev := range []string{"/dev/tty", "/dev/ptmx", "/dev/ttys000", "/dev/ttys001"} {
		if out, code := b.laneSh(t, `: < `+dev); code == 0 {
			t.Errorf("read %s: %s", dev, out)
		}
		if out, code := b.laneSh(t, `: >> `+dev); code == 0 {
			t.Errorf("wrote %s: %s", dev, out)
		}
	}
	if out, code := b.laneSh(t, `echo ok > /dev/null`); code != 0 {
		t.Errorf("/dev/null: %s", out)
	}
}
