package checkpoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A state says where each of its Office files may have come from, since the store's
// copy keeps neither a download mark nor a time: the turn diff needs both to decide
// whether showing a document brings outside content to the model.

func (f *fixture) withMarks(marked ...string) {
	f.store = f.open(Options{Downloaded: func(file *os.File) (bool, error) {
		got, err := file.Stat()
		if err != nil {
			return false, err
		}
		for _, m := range marked {
			info, err := os.Stat(f.path(m))
			if err != nil || !os.SameFile(info, got) {
				continue
			}
			if strings.HasPrefix(filepath.Base(m), "unreadable") {
				return false, errors.New("no attributes here")
			}
			return true, nil
		}
		return false, nil
	}})
}

func origins(list []DocOrigin) map[string]DocOrigin {
	m := map[string]DocOrigin{}
	for _, o := range list {
		m[o.Path] = o
	}
	return m
}

func TestATurnSaysWhereItsDocumentsCameFrom(t *testing.T) {
	f := newFixture(t)
	f.withMarks("in/attachment.xlsx", "unreadable.pptx")
	f.write("report.docx", "v1")
	f.write("in/attachment.xlsx", "v1")
	f.write("unreadable.pptx", "v1")
	f.write("scan.pdf", "v1")
	f.write("notes.txt", "v1")
	f.turn()
	f.call(func() {
		f.write("report.docx", "v2")
		f.write("in/attachment.xlsx", "v2")
		f.write("unreadable.pptx", "v2")
		f.write("scan.pdf", "v2")
		f.write("notes.txt", "v2")
	})
	r, err := f.store.TurnReview(context.Background(), f.turns[0])
	if err != nil {
		t.Fatal(err)
	}
	if !r.Known || len(r.Changes) != 5 {
		t.Fatalf("known %v, %d changes", r.Known, len(r.Changes))
	}
	for _, end := range [][]DocOrigin{r.Before, r.After} {
		got := origins(end)
		if len(got) != 4 {
			t.Fatalf("an end lists %v, want the three Office files and the PDF, and no text file", got)
		}
		if got["report.docx"].Downloaded || !got["in/attachment.xlsx"].Downloaded {
			t.Errorf("marks: %+v", got)
		}
		// A mark that can't be read counts as there.
		if !got["unreadable.pptx"].Downloaded {
			t.Errorf("an unreadable mark counted as none: %+v", got["unreadable.pptx"])
		}
		for p, o := range got {
			if o.ChangedNs <= 0 {
				t.Errorf("%s has no time", p)
			}
		}
	}
	if origins(r.After)["report.docx"].ChangedNs < origins(r.Before)["report.docx"].ChangedNs {
		t.Errorf("the turn's end is older than its start")
	}
}

// A file the walk took from its cache, unchanged since, is listed as well: a state
// lists every Office file, not only those it read again.
func TestAnUnchangedDocumentIsStillListed(t *testing.T) {
	f := newFixture(t)
	f.withMarks("kept.docx")
	f.write("kept.docx", "same")
	f.write("other.docx", "v1")
	f.turn()
	f.call(func() { f.write("other.docx", "v2") })
	f.turn()
	f.call(func() { f.write("other.docx", "v3") })
	r, err := f.store.TurnReview(context.Background(), f.turns[1])
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := origins(r.Before)["kept.docx"]; !ok || !o.Downloaded {
		t.Fatalf("the unchanged download is missing or unmarked: %+v", r.Before)
	}
}

// A store that wasn't told how to see a mark, or a state with too many documents
// to list, can't vouch for any of them.
func TestAStoreThatCantSayDoesntVouch(t *testing.T) {
	f := newFixture(t)
	f.write("report.docx", "v1")
	f.turn()
	f.call(func() { f.write("report.docx", "v2") })
	r, err := f.store.TurnReview(context.Background(), f.turns[0])
	if err != nil {
		t.Fatal(err)
	}
	if r.Known || len(r.Changes) != 1 {
		t.Fatalf("a store with no way to see marks vouched: %+v", r)
	}

	g := newFixture(t)
	g.withMarks()
	was := maxDocOrigins
	maxDocOrigins = 2
	t.Cleanup(func() { maxDocOrigins = was })
	for _, n := range []string{"a.docx", "b.docx", "c.docx"} {
		g.write(n, "v1")
	}
	g.turn()
	g.call(func() { g.write("a.docx", "v2") })
	r, err = g.store.TurnReview(context.Background(), g.turns[0])
	if err != nil {
		t.Fatal(err)
	}
	if r.Known || len(r.Before) != 0 || len(r.After) != 0 {
		t.Fatalf("a state past the limit vouched: %+v", r)
	}
}

// A state lists its other files that carried a download mark too, whether the walk
// read them again or took them from its cache: a turn's diff shows their lines from
// the store, as they were, whatever the file is by then.
func TestATurnSaysWhichOfItsOtherFilesWereDownloads(t *testing.T) {
	f := newFixture(t)
	f.withMarks("bank/statement.csv", "unreadable.txt", "kept.csv", "in/attachment.xlsx")
	f.write("bank/statement.csv", "v1")
	f.write("unreadable.txt", "v1")
	f.write("notes.txt", "v1")
	f.write("kept.csv", "same")
	f.write("in/attachment.xlsx", "v1")
	f.turn()
	f.call(func() {
		f.write("bank/statement.csv", "v2")
		f.write("unreadable.txt", "v2")
		f.write("notes.txt", "v2")
		f.write("in/attachment.xlsx", "v2")
	})
	// As if the files were read long enough ago that the next walk takes the ones
	// unchanged since from its cache.
	for rel, c := range f.store.stats {
		c.at = time.Now().Add(time.Hour)
		f.store.stats[rel] = c
	}
	f.turn()
	f.call(func() { f.write("notes.txt", "v3") })
	for i, turn := range f.turns {
		r, err := f.store.TurnReview(context.Background(), turn)
		if err != nil {
			t.Fatal(err)
		}
		if !r.MarkedKnown {
			t.Fatalf("turn %d: the lists aren't whole", i)
		}
		for _, end := range [][]string{r.BeforeMarked, r.AfterMarked} {
			got := strings.Join(slices.Sorted(slices.Values(end)), ",")
			if got != "bank/statement.csv,kept.csv,unreadable.txt" {
				t.Errorf("turn %d: an end lists %q", i, got)
			}
		}
	}
}

// A store that wasn't told how to see a mark, or a state with too many marked files
// to list, can't vouch for any file.
func TestAStoreThatCantSayDoesntVouchForOtherFiles(t *testing.T) {
	f := newFixture(t)
	f.write("notes.txt", "v1")
	f.turn()
	f.call(func() { f.write("notes.txt", "v2") })
	r, err := f.store.TurnReview(context.Background(), f.turns[0])
	if err != nil {
		t.Fatal(err)
	}
	if r.MarkedKnown {
		t.Fatalf("a store with no way to see marks vouched: %+v", r)
	}

	g := newFixture(t)
	g.withMarks("a.csv", "b.csv", "c.csv")
	was := maxDocOrigins
	maxDocOrigins = 2
	t.Cleanup(func() { maxDocOrigins = was })
	for _, n := range []string{"a.csv", "b.csv", "c.csv"} {
		g.write(n, "v1")
	}
	g.turn()
	g.call(func() { g.write("a.csv", "v2") })
	r, err = g.store.TurnReview(context.Background(), g.turns[0])
	if err != nil {
		t.Fatal(err)
	}
	if r.MarkedKnown || len(r.BeforeMarked) != 0 || len(r.AfterMarked) != 0 {
		t.Fatalf("a state past the limit vouched: %+v", r)
	}
}

// What a walk read is asked about only if the name still leads to that file: one
// gone, swapped for a folder or a link, unreadable, or written since counts as
// marked, as its lines can still be shown and nothing vouches for them.
func TestAFileThatChangedUnderTheWalkCountsAsMarked(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	write := func(name, data string) statKey {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return keyOf(info)
	}
	var answer error
	marked := false
	w := &walker{s: &Store{opts: Options{Downloaded: func(*os.File) (bool, error) { return marked, answer }}}}

	clean := write("clean.txt", "a")
	if w.asked(root, "clean.txt", clean) {
		t.Fatal("a clean file, as it was read")
	}
	marked = true
	if !w.asked(root, "clean.txt", clean) {
		t.Fatal("a marked file")
	}
	marked, answer = false, errors.New("no attributes here")
	if !w.asked(root, "clean.txt", clean) {
		t.Fatal("a mark that can't be read")
	}
	answer = nil

	if !w.asked(root, "gone.txt", clean) {
		t.Fatal("a file that is gone")
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Each with the key of what it is, so that only its kind can make it count.
	keyAt := func(name string, follow bool) statKey {
		t.Helper()
		stat := os.Lstat
		if follow {
			stat = os.Stat
		}
		info, err := stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return keyOf(info)
	}
	if !w.asked(root, "folder", keyAt("folder", false)) {
		t.Fatal("a folder")
	}
	if err := os.Symlink("clean.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if !w.asked(root, "link", keyAt("link", true)) {
		t.Fatal("a link, with the key of the file it leads to")
	}
	if !w.asked(root, "link", keyAt("link", false)) {
		t.Fatal("a link, with its own key")
	}
	written := write("written.txt", "a")
	write("written.txt", "a longer file")
	if !w.asked(root, "written.txt", written) {
		t.Fatal("a file written since")
	}
	if os.Geteuid() != 0 {
		write("shut.txt", "a")
		if err := os.Chmod(filepath.Join(dir, "shut.txt"), 0); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(dir, "shut.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !w.asked(root, "shut.txt", keyOf(info)) {
			t.Fatal("a file that can't be opened")
		}
	}
}
