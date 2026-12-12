//go:build darwin || linux

package edit

import (
	"errors"
	"os"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
)

// An edit to a file a browser saved can show its lines to the model, so it taints as
// reading it does, wherever it is. The file keeps its mark, so a later read of it still
// taints: an edit doesn't make a download the project's own.
func TestEditingADownloadTaintsAndKeepsItsMark(t *testing.T) {
	b := newBench(t)
	b.file("budget.csv", "date,amount\n2026-12-01,-42.00\n")
	wantApplied(t, b.replace("budget.csv", "-42.00", "-43.00"))
	if got := b.sink.taintMarks(); len(got) != 0 {
		t.Fatalf("an edit of the person's own file tainted: %v", got)
	}
	if marktest.Marked(t, b.path("budget.csv")) {
		t.Fatal("an edit marked the person's own file")
	}

	b.file("statement.csv", "date,amount\n2026-12-01,-42.00\n")
	marktest.Mark(t, b.path("statement.csv"))
	// A refusal quotes the closest line.
	if o := b.replace("statement.csv", "-42.01", "0"); o.Status != StatusRejected {
		t.Fatalf("%+v", o)
	}
	if got := b.sink.taintMarks(); len(got) != 1 || got[0] != "file:downloaded:edit" {
		t.Fatalf("%v", got)
	}
	wantApplied(t, b.replace("statement.csv", "-42.00", "-43.00"))
	if !marktest.Marked(t, b.path("statement.csv")) {
		t.Fatal("the edit took the download mark off")
	}
	wantApplied(t, b.patch("*** Begin Patch\n*** Update File: statement.csv\n*** Move to: moved.csv\n-2026-12-01,-43.00\n+2026-12-01,-44.00\n*** End Patch"))
	if !marktest.Marked(t, b.path("moved.csv")) {
		t.Fatal("a move took the download mark off")
	}
}

// A call over several files taints for a download among them, whichever it is.
func TestAnEditWhoseSecondFileIsADownloadTaints(t *testing.T) {
	b := newBench(t)
	b.file("a", "1\n")
	b.file("b", "2\n")
	marktest.Mark(t, b.path("b"))
	wantApplied(t, b.patch(twoFilePatch))
	if got := b.sink.taintMarks(); len(got) != 1 || got[0] != "file:downloaded:edit" {
		t.Fatalf("%v", got)
	}
	if marktest.Marked(t, b.path("a")) || !marktest.Marked(t, b.path("b")) {
		t.Fatal("marks moved")
	}
}

// An edit that fails part way puts back what it had published, mark and all.
func TestARolledBackEditKeepsTheMark(t *testing.T) {
	b := newBench(t)
	b.file("a", "1\n")
	b.file("b", "2\n")
	marktest.Mark(t, b.path("a"))
	renames := 0
	b.tool.ops.rename = func(dir *os.Root, from, to string) error {
		renames++
		if renames == 2 { // a is in place, b fails, a goes back
			return errors.New("no")
		}
		return dir.Rename(from, to)
	}
	wantCode(t, b.patch(twoFilePatch), CodeWriteFailed)
	b.wantContent("a", "1\n")
	if !marktest.Marked(t, b.path("a")) {
		t.Fatal("the rollback took the mark off")
	}
}

// A file whose mark can't be read isn't edited: the edit could show its lines.
func TestAnEditWhoseMarkCantBeReadIsRefused(t *testing.T) {
	b := newBench(t)
	b.file("a", "1\n")
	marktest.Failing(t)
	wantCode(t, b.replace("a", "1", "2"), CodeBadPath)
	b.wantContent("a", "1\n")
}
