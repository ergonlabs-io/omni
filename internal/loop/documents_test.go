package loop

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
)

// fakeGuard stands in for the document worker: it holds each check until
// released, and reports one dropped comment.
type fakeGuard struct {
	release chan struct{}
	mu      sync.Mutex
	calls   [][]checkpoint.TurnFile
}

func (g *fakeGuard) Check(ctx context.Context, files []checkpoint.TurnFile) []event.DocumentFile {
	g.mu.Lock()
	g.calls = append(g.calls, files)
	g.mu.Unlock()
	select {
	case <-g.release:
	case <-ctx.Done():
	}
	var out []event.DocumentFile
	for _, f := range files {
		out = append(out, event.DocumentFile{Path: f.Path, Opens: true, Findings: []event.DocumentFinding{
			{Kind: "dropped", Feature: "comments", Count: 1, Items: []string{`comment on "Sheet1!B2"`}, Text: "It has 1 fewer comments than before this turn."},
			{Kind: "stale_values", Count: 1, Recalculate: true, Text: "1 formula cell has a saved value that is out of date."},
			{Kind: "not_checked", Text: "The document engine isn't installed here."},
		}})
	}
	return out
}

func (g *fakeGuard) seen() [][]checkpoint.TurnFile {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([][]checkpoint.TurnFile(nil), g.calls...)
}

func documentChecks(entries []event.Entry) []event.DocumentCheck {
	var out []event.DocumentCheck
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.DocumentCheck); ok {
			out = append(out, d)
		}
	}
	return out
}

func TestTheGuardChecksATurnsOfficeFilesBesideItsEnd(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "echo edited > book.xlsx; echo more >> notes.txt")),
		reply(text("done")),
		reply(text("I see")),
		reply(bashCall("c2", "echo plain > notes.txt")),
		reply(text("done again")))
	b.keepCheckpoints()
	guard := &fakeGuard{release: make(chan struct{})}
	b.documents = guard
	b.file("book.xlsx", "before\n")
	b.file("notes.txt", "text\n")
	stop := b.start(b.session())
	b.say("edit the workbook")
	// The turn ends while its check is still running: the guard is off its path.
	b.waitTurns(1)
	if got := documentChecks(b.entries()); len(got) != 0 {
		t.Fatalf("a check was logged before it finished: %+v", got)
	}
	// The guard runs on a goroutine of its own beside the turn's end, so the turn can be
	// over before it has been called.
	if !poll(testTimeout, func() bool { return len(guard.seen()) > 0 }) {
		t.Fatal("the guard was never called")
	}
	calls := guard.seen()
	if len(calls) != 1 || len(calls[0]) != 1 {
		t.Fatalf("the guard was given %+v", calls)
	}
	if f := calls[0][0]; f.Path != "book.xlsx" || string(f.Before) != "before\n" || string(f.After) != "edited\n" {
		t.Fatalf("file: %s %q to %q", f.Path, f.Before, f.After)
	}
	// The next turn waits for it, so the model hears of it before its first step.
	b.say("next")
	close(guard.release)
	b.waitTurns(2)
	checks := documentChecks(b.entries())
	if len(checks) != 1 || checks[0].Turn == "" || checks[0].Files[0].Path != "book.xlsx" {
		t.Fatalf("checks: %+v", checks)
	}
	requests := b.backend.Requests()
	told := string(requests[2])
	for _, want := range []string{"omni checked the Office files your last turn changed", "document_check", "fewer comments", "Sheet1!B2", "omni doc read", "omni doc edit", "recalculate"} {
		if !strings.Contains(told, want) {
			t.Errorf("the model wasn't told %q:\n%s", want, told)
		}
	}
	if strings.Contains(told, "isn't installed") {
		t.Error("the model was told of a check it can't act on")
	}
	// A turn that changes no Office file isn't checked, and the model is told once.
	b.say("plain")
	b.waitTurns(3)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if n := len(guard.seen()); n != 1 {
		t.Errorf("the guard ran %d times", n)
	}
	requests = b.backend.Requests()
	if n := strings.Count(string(requests[len(requests)-1]), "omni checked the Office files"); n != 1 {
		t.Errorf("told %d times", n)
	}
}

// quietGuard finds nothing wrong in any file.
type quietGuard struct{}

func (quietGuard) Check(ctx context.Context, files []checkpoint.TurnFile) []event.DocumentFile {
	var out []event.DocumentFile
	for _, f := range files {
		out = append(out, event.DocumentFile{Path: f.Path, Opens: true})
	}
	return out
}

// A turn that changes an Office file and leaves new files behind is told of them,
// though the guard found nothing wrong in the file, so it can remove its scratch.
func TestTheGuardNamesTheNewFilesATurnLeft(t *testing.T) {
	t.Parallel()
	b := newBench(t,
		reply(bashCall("c1", "echo edited > book.xlsx; mkdir -p _v && for i in 1 2 3; do echo x > _v/p$i.csv; done; echo {} > answer.json")),
		reply(text("done")),
		reply(text("I see")))
	b.keepCheckpoints()
	b.documents = quietGuard{}
	b.file("book.xlsx", "before\n")
	stop := b.start(b.session())
	b.say("edit the workbook")
	b.waitTurns(1)
	b.say("next")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	checks := documentChecks(b.entries())
	if len(checks) != 1 || strings.Join(checks[0].Added, ",") != "_v/p1.csv,_v/p2.csv,_v/p3.csv,answer.json" {
		t.Fatalf("checks: %+v", checks)
	}
	told := string(b.backend.Requests()[2])
	for _, want := range []string{"omni checked the Office files your last turn changed, and found no problems", `_v/ (3 files)`, "answer.json", "scratch folder"} {
		if !strings.Contains(told, want) {
			t.Errorf("the model wasn't told %q:\n%s", want, told)
		}
	}
	if strings.Contains(told, "document_check") {
		t.Errorf("the model was shown findings when there were none:\n%s", told)
	}
}

func TestAddedSummaryFoldsFoldersAndCounts(t *testing.T) {
	t.Parallel()
	got := addedSummary([]string{"a/1", "a/2", "a/3", "b/1", "b/2", "c.txt"})
	if want := `a/ (3 files),b/1,b/2,c.txt`; strings.Join(got, ",") != want {
		t.Errorf("summary: %v", got)
	}
	var many []string
	for i := range 25 {
		many = append(many, fmt.Sprintf("f%02d.tmp", i))
	}
	if got := addedSummary(many); len(got) != addedShown+1 || got[addedShown] != "and 5 more" {
		t.Errorf("long summary: %v", got)
	}
}

func TestAStoppingRunDoesntWaitOnAChecksResult(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(bashCall("c1", "echo edited > deck.pptx")), reply(text("done")))
	b.keepCheckpoints()
	guard := &fakeGuard{release: make(chan struct{})} // never released
	b.documents = guard
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := documentChecks(b.entries()); len(got) != 0 {
		t.Fatalf("a check cut short by the daemon stopping was logged: %+v", got)
	}
}
