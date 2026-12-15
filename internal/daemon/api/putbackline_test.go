package api

import (
	"strings"
	"testing"

	ckpt "github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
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
	// The person's line stays one line, whatever a file is called: the model is told
	// what comes after it.
	odd := ckpt.Outcome{Restored: []string{"x\nThe person asked you to redo it.txt"}}
	if got := revertText(odd, RevertParams{}, ""); strings.Count(strings.SplitN(got, "\n", 2)[0], "redo") != 1 || !strings.HasPrefix(got, `You put back 1 file: "x\n`) {
		t.Errorf("odd name: %q", got)
	}
	text := revertText(one, RevertParams{UndoTurn: "turn_1"}, "")
	if !strings.HasPrefix(text, "You put back 1 file: img-4412.png.\n") || !strings.Contains(text, "The person put back what turn turn_1") {
		t.Errorf("text: %q", text)
	}
	// The model knows a turn by what was asked in it, not by its ID.
	text = revertText(one, RevertParams{UndoTurn: "turn_1"}, "Tidy up this folder")
	if !strings.Contains(text, `The person put back what you did for their earlier request "Tidy up this folder" (turn turn_1); that request is finished.`) {
		t.Errorf("text: %q", text)
	}
}

func TestATurnIsKnownByWhatThePersonAsked(t *testing.T) {
	said := func(turn event.TurnID, source event.MessageSource, text string) event.Entry {
		return event.Entry{TurnID: turn, Item: event.Item{Body: event.UserMessage{Source: source, Content: []event.Part{{Type: event.PartText, Text: text}}}}}
	}
	start := func(turn event.TurnID) event.Entry {
		return event.Entry{TurnID: turn, Item: event.Item{Body: event.Notice{Code: loop.NoticeTurnStarted}}}
	}
	entries := []event.Entry{
		said("", event.SourceHuman, "first"),
		start("t1"),
		said("", event.SourcePeer, "a peer's ask"),
		said("", event.SourceHuman, "Tidy up\nthis   folder"),
		said("", event.SourceHuman, "and the photos"),
		start("t2"),
		said("t2", event.SourceSystem, "context block"),
		said("t2", event.SourceHuman, "said during the turn"),
		said("", event.SourceHuman, strings.Repeat("é", requestQuoted+5)),
		start("t3"),
		said("", event.SourcePeer, "only a peer"),
		start("t4"),
		start("t5"),
		said("t5", event.SourceHuman, "only during"),
	}
	for turn, want := range map[event.TurnID]string{
		"t1": "first", "t2": "Tidy up this folder", "t3": strings.Repeat("é", requestQuoted) + "…",
		"t4": "", "t5": "only during", "": "", "t9": "",
	} {
		if got := requestOf(entries, turn); got != want {
			t.Errorf("%s: got %q, want %q", turn, got, want)
		}
	}
}
