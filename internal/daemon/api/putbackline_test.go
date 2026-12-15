package api

import (
	"strings"
	"testing"

	ckpt "github.com/ergonlabs-io/omni/internal/checkpoint"
)

func TestPutBackLineIsPlain(t *testing.T) {
	one := ckpt.Outcome{Restored: []string{"Photos/img-4412.png"}}
	if got := putBackLine(one); got != "You put back 1 file: img-4412.png." {
		t.Errorf("one file: %q", got)
	}
	// A file that went back as a move is one file, named where it came back to.
	moved := ckpt.Outcome{
		Restored: []string{"a.txt", "b.txt", "c.txt", "d.txt"},
		Removed:  []string{"Old/a.txt"},
		Moved:    []ckpt.Move{{From: "Old/a.txt", To: "a.txt"}},
	}
	if got := putBackLine(moved); got != "You put back 4 files: a.txt, b.txt, c.txt and 1 more." {
		t.Errorf("moved: %q", got)
	}
	text := revertText(one, RevertParams{UndoTurn: "turn_1"})
	if !strings.HasPrefix(text, "You put back 1 file: img-4412.png.\n") || !strings.Contains(text, "Someone put back what turn turn_1") {
		t.Errorf("text: %q", text)
	}
}
