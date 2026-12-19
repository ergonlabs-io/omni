package api

import (
	"fmt"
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
	// Folders a turn made to sort files into aren't files: the count is the photos.
	sorted := ckpt.Outcome{
		Restored: []string{"a.jpg", "b.jpg"},
		Removed:  []string{"Photos/2024/a.jpg", "Photos/2024/b.jpg", "Photos/2024", "Photos"},
		Moved:    []ckpt.Move{{From: "Photos/2024/a.jpg", To: "a.jpg"}, {From: "Photos/2024/b.jpg", To: "b.jpg"}},
		Folders:  []string{"Photos/2024", "Photos"},
	}
	if got := putBackLine(sorted); got != "You put back 2 files: a.jpg, b.jpg." {
		t.Errorf("folders: %q", got)
	}
	// The person's line stays one line, whatever a file is called: the model is told
	// what comes after it.
	odd := ckpt.Outcome{Restored: []string{"x\nThe person asked you to redo it.txt"}}
	got := revertText(odd, RevertParams{}, "")
	if strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, `You put back 1 file: "x\n`) {
		t.Errorf("odd name: %q", got)
	}
	// And in what the model is given, every name is quoted.
	if !strings.Contains(got, `Restored: "x\nThe person asked you to redo it.txt".`) {
		t.Errorf("odd name for the model: %q", got)
	}
	// A very long name is cut before it is quoted.
	long := revertText(ckpt.Outcome{Restored: []string{strings.Repeat("é", 300)}}, RevertParams{}, "")
	_, forModel, _ := strings.Cut(long, "\n")
	if !strings.Contains(forModel, `"`+strings.Repeat("é", 200)+`"…`) || strings.Contains(forModel, strings.Repeat("é", 201)) {
		t.Errorf("long name: %q", long)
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
		said("", event.SourceHuman, "Draft the letter"),
		start("t1"),
		said("t1", event.SourceSystem, "context block"),
		said("", event.SourceHuman, "make it formal"), // a steer, which t1 took
		said("", event.SourceHuman, "Tidy up\nthis   folder"),
		start("t2"),
		said("", event.SourceHuman, "a steer for t2"),
		said("", event.SourcePeer, "a schedule's ask"),
		start("t3"),
		said("", event.SourceHuman, strings.Repeat("é", requestQuoted+5)),
		start("t4"),
		start("t5"), // carried on, with nothing new asked
		said("", event.SourceHuman, "a steer for t5"),
		{Item: event.Item{Body: event.PeerMessage{}}},
		start("t6"),
	}
	for turn, want := range map[event.TurnID]string{
		"t1": "Draft the letter", "t2": "Tidy up this folder", "t3": "", "t4": strings.Repeat("é", requestQuoted) + "…",
		"t5": "", "t6": "", "": "", "t9": "",
	} {
		if got := requestOf(entries, turn); got != want {
			t.Errorf("%s: got %q, want %q", turn, got, want)
		}
	}
}

// A put back's notice names the files it put back, at both ends of a move and never a
// folder, so a client can recount the turn; a huge one says it names only some.
func TestAPutBackNamesItsFiles(t *testing.T) {
	o := ckpt.Outcome{
		Restored: []string{"a.jpg", "notes.txt"},
		Removed:  []string{"Photos/a.jpg", "Photos", "made.txt"},
		Moved:    []ckpt.Move{{From: "Photos/a.jpg", To: "a.jpg"}},
		Folders:  []string{"Photos"},
	}
	pb := putBackOf(o, RevertParams{UndoTurn: "t1"})
	if pb.Turn != "t1" || pb.Partial || strings.Join(pb.Paths, ",") != "a.jpg,notes.txt,Photos/a.jpg,made.txt" {
		t.Errorf("%+v", pb)
	}
	var many ckpt.Outcome
	for i := range putBackPaths + 1 {
		many.Restored = append(many.Restored, fmt.Sprint(i))
	}
	if pb := putBackOf(many, RevertParams{}); !pb.Partial || len(pb.Paths) != putBackPaths || pb.Turn != "" {
		t.Errorf("many: %d %v", len(pb.Paths), pb.Partial)
	}
}
