package sandbox

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestSocketFamiliesLinux(t *testing.T) {
	b := newBox(t)
	for _, family := range []string{"2", "10", "40"} {
		if out, code := b.helper(t, tools.EscalateNone, "socket", family); code == 0 {
			t.Errorf("family %s opened: %s", family, out)
		}
	}
	if out, code := b.helper(t, tools.EscalateNone, "socket", "1"); code != 0 {
		t.Errorf("Unix sockets should open: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "2"); code != 0 {
		t.Errorf("AF_INET with network: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "1"); code == 0 {
		t.Errorf("AF_UNIX with network: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "40"); code == 0 {
		t.Errorf("AF_VSOCK with network: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateFull, "io_uring", "x"); code == 0 {
		t.Errorf("io_uring opened: %s", out)
	}
}

// An abstract socket has a name and no path, so no mount can hide it. It belongs
// to a network namespace, and a network grant keeps the host's.
func TestAbstractSocketsLinux(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	b := newBox(t)
	stream := "@" + filepath.Base(b.omniHome) + "-stream"
	gram := "@" + filepath.Base(b.omniHome) + "-gram"
	seq := "@" + filepath.Base(b.omniHome) + "-seq"

	l, err := net.Listen("unix", stream)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	g, err := net.ListenPacket("unixgram", gram)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	s, err := net.Listen("unixpacket", seq)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	shut := func(name string, esc tools.Escalation) {
		t.Helper()
		for _, c := range [][2]string{
			{"unix", stream}, {"unixgram", gram},
			{"pair-stream", stream}, {"pair-dgram", gram}, {"pair-seqpacket", seq},
		} {
			if out, code := b.helper(t, esc, c[0], c[1]); code == 0 {
				t.Errorf("%s: %s reached %s: %s", name, c[0], c[1], out)
			}
		}
	}
	shut("no grant", tools.EscalateNone)
	shut("network escalation", tools.EscalateNetwork)
	if out, code := b.helper(t, tools.EscalateFull, "unix", stream); code != 0 {
		t.Errorf("full escalation is said to reach these: %s", out)
	}
	b.set(func(p *Policy) { p.Network = true })
	shut("network grant", tools.EscalateNone)
}

// The box leaves linked PATH entries out so that everything else here can test
// full. This puts them back: the rest of the machine is normal.
func TestFullEscalationWithALinkedPathEntry(t *testing.T) {
	b := newBoxOver(t, func(*box) { t.Setenv("PATH", "/usr/bin:/bin") })
	if info, err := os.Lstat("/bin"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		unmet(t, "/bin isn't a link here")
	}
	out, code := b.shEsc(t, tools.EscalateFull, "echo ran")
	knownGap(t, "C1-42", code != 0 && strings.Contains(out, "symlink destination"),
		"escalate: full starts on a system where /bin is a link")
}
