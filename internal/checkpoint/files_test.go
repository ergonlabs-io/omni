package checkpoint

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestTurnFilesAreTheTurnsOwnEnds(t *testing.T) {
	f := newFixture(t)
	f.write("book.xlsx", "first")
	f.write("gone.docx", "old")
	f.write("notes.txt", "text")
	f.write("same.pptx", "deck")
	turn := f.turn()
	f.call(func() { f.write("book.xlsx", "second") })
	f.write("theirs.xlsx", "a person's") // not the turn's
	f.call(func() {
		f.write("book.xlsx", "third")
		f.write("new.pptx", "made")
		f.write("notes.txt", "more text")
		os.Remove(f.path("gone.docx"))
		os.Chmod(f.path("same.pptx"), 0o755)
	})
	office := func(rel string) bool { return !strings.HasSuffix(rel, ".txt") }
	files, err := f.store.TurnFiles(context.Background(), turn, office)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]TurnFile{}
	for _, x := range files {
		got[x.Path] = x
	}
	if len(got) != 3 {
		t.Fatalf("files: %+v", files)
	}
	if b := got["book.xlsx"]; string(b.Before) != "first" || string(b.After) != "third" {
		t.Errorf("book: %q to %q", b.Before, b.After)
	}
	if n := got["new.pptx"]; n.Before != nil || string(n.After) != "made" {
		t.Errorf("new: %+v", n)
	}
	if g := got["gone.docx"]; string(g.Before) != "old" || g.After != nil {
		t.Errorf("gone: %+v", g)
	}
	if none, err := f.store.TurnFiles(context.Background(), "turn_other", office); err != nil || none != nil {
		t.Errorf("a turn with no calls: %v %v", none, err)
	}
}

func TestTurnAddedIsWhatTheTurnsCallsMade(t *testing.T) {
	f := newFixture(t)
	f.write("book.xlsx", "first")
	f.write("old.txt", "there")
	turn := f.turn()
	f.call(func() {
		f.write("book.xlsx", "second")
		f.write("_v/check.csv", "scratch")
		f.write("_v/b.csv", "scratch")
		f.write("brief.tmp", "made and gone")
	})
	f.write("theirs.txt", "a person's") // not the turn's
	f.call(func() {
		f.write("answer.json", "{}")
		f.write("old.txt", "changed")
		os.Remove(f.path("brief.tmp"))
	})
	got, err := f.store.TurnAdded(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"_v/b.csv", "_v/check.csv", "answer.json"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("added: %v, want %v", got, want)
	}
	if none, err := f.store.TurnAdded(context.Background(), "turn_other"); err != nil || none != nil {
		t.Errorf("a turn with no calls: %v %v", none, err)
	}
}
