package peer

import "testing"

// A process names itself, so the command in stat can look like more fields.
func TestParseStatAllowsAnyCommandName(t *testing.T) {
	rest := " S 10 20 30 34816 40 0 0 0 0 0 0 0 0 0 0 0 0 0 555 0 0"
	p, err := parseStat(9, "9 (a) b) 1 2 3 "+")"+rest)
	if err != nil {
		t.Fatal(err)
	}
	if p != (Process{PID: 9, PPID: 10, PGID: 20, TTY: 34816, TPGID: 40, Start: "555"}) {
		t.Fatalf("%+v", p)
	}
	if _, err := parseStat(9, "9 (a) Z 10 20 30 0 40 0 0 0 0 0 0 0 0 0 0 0 0 0 555"); err == nil {
		t.Fatal("a zombie parsed")
	}
	if _, err := parseStat(9, "9 (a) S 10"); err == nil {
		t.Fatal("a short line parsed")
	}
}
