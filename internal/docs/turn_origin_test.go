package docs_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// reviewOf is a store's turn review in the service's terms, as the daemon gives it.
func reviewOf(store *checkpoint.Store) func(context.Context, event.TurnID) (docs.TurnChanges, error) {
	ends := func(origins []checkpoint.DocOrigin) []docs.DocEnd {
		var out []docs.DocEnd
		for _, o := range origins {
			out = append(out, docs.DocEnd{Path: o.Path, Changed: time.Unix(0, o.ChangedNs), Downloaded: o.Downloaded})
		}
		return out
	}
	return func(ctx context.Context, turn event.TurnID) (docs.TurnChanges, error) {
		r, err := store.TurnReview(ctx, turn)
		return docs.TurnChanges{Changes: r.Changes, Before: ends(r.Before), After: ends(r.After), Known: r.Known,
			BeforeMarked: r.BeforeMarked, AfterMarked: r.AfterMarked, MarkedKnown: r.MarkedKnown}, err
	}
}

// omni doc diff --turn shows documents from the checkpoint store, which keeps no
// download mark and no time, so the walks' record of each says whether showing it
// taints: as reading it would, at each end of the turn it has.
func TestATurnDiffTaintsAsReadingItsDocumentsWould(t *testing.T) {
	early, late := time.Unix(1000, 0), time.Unix(2000, 0)
	own := docs.DocEnd{Path: "report.xlsx", Changed: early}
	newer := docs.DocEnd{Path: "report.xlsx", Changed: late}
	download := docs.DocEnd{Path: "report.xlsx", Changed: early, Downloaded: true}
	modify := []event.FileChange{{Path: "report.xlsx", Change: event.ChangeModify}}
	textModify := []event.FileChange{{Path: "notes.txt", Change: event.ChangeModify, Patch: "-a\n+b\n"}}
	csvModify := []event.FileChange{{Path: "statement.csv", Change: event.ChangeModify, Patch: "-a\n+b\n"}}
	for _, c := range []struct {
		name          string
		tc            docs.TurnChanges
		fetchedBefore time.Time // the session fetched something at this time; zero is never
		want          string
	}{
		{"the person's own document", docs.TurnChanges{Changes: modify, Before: []docs.DocEnd{own}, After: []docs.DocEnd{newer}, Known: true}, time.Time{}, ""},
		{"a download, before the turn", docs.TurnChanges{Changes: modify, Before: []docs.DocEnd{download}, After: []docs.DocEnd{newer}, Known: true}, time.Time{}, "doc:downloaded"},
		{"a download, after it", docs.TurnChanges{Changes: modify, Before: []docs.DocEnd{own}, After: []docs.DocEnd{{Path: "report.xlsx", Changed: late, Downloaded: true}}, Known: true}, time.Time{}, "doc:downloaded"},
		{"a deleted download", docs.TurnChanges{Changes: []event.FileChange{{Path: "report.xlsx", Change: event.ChangeDelete}}, Before: []docs.DocEnd{download}, Known: true}, time.Time{}, "doc:downloaded"},
		{"changed after the session fetched", docs.TurnChanges{Changes: modify, Before: []docs.DocEnd{own}, After: []docs.DocEnd{newer}, Known: true}, time.Unix(1500, 0), "doc:fetched"},
		{"changed before the session fetched", docs.TurnChanges{Changes: modify, Before: []docs.DocEnd{own}, After: []docs.DocEnd{newer}, Known: true}, time.Unix(3000, 0), ""},
		{"a store that can't say", docs.TurnChanges{Changes: modify}, time.Time{}, "doc:downloaded"},
		{"an end the store didn't list", docs.TurnChanges{Changes: modify, Before: []docs.DocEnd{own}, Known: true}, time.Time{}, "doc:downloaded"},
		{"a downloaded PDF, which omni doc read taints for", docs.TurnChanges{Changes: []event.FileChange{{Path: "scan.pdf", Change: event.ChangeModify, Patch: "+BT (text) Tj ET\n"}},
			Before: []docs.DocEnd{{Path: "scan.pdf", Changed: early, Downloaded: true}}, After: []docs.DocEnd{{Path: "scan.pdf", Changed: late}}, Known: true}, time.Time{}, "doc:downloaded"},
		{"a PDF the store can't vouch for", docs.TurnChanges{Changes: []event.FileChange{{Path: "scan.pdf", Change: event.ChangeModify, Patch: "+BT (text) Tj ET\n"}}}, time.Time{}, "doc:downloaded"},
		{"a text file, which reading wouldn't taint", docs.TurnChanges{Changes: textModify, MarkedKnown: true}, time.Time{}, ""},
		{"a CSV that was a download before the turn", docs.TurnChanges{Changes: csvModify, BeforeMarked: []string{"statement.csv"}, MarkedKnown: true}, time.Time{}, "file:downloaded:diff"},
		{"a CSV that is a download after it", docs.TurnChanges{Changes: csvModify, AfterMarked: []string{"statement.csv"}, MarkedKnown: true}, time.Time{}, "file:downloaded:diff"},
		{"a deleted download", docs.TurnChanges{Changes: []event.FileChange{{Path: "statement.csv", Change: event.ChangeDelete, Patch: "-a\n"}}, BeforeMarked: []string{"statement.csv"}, MarkedKnown: true}, time.Time{}, "file:downloaded:diff"},
		{"a deleted file of the person's own", docs.TurnChanges{Changes: []event.FileChange{{Path: "gone.txt", Change: event.ChangeDelete, Patch: "-a\n"}}, MarkedKnown: true}, time.Time{}, ""},
		{"a new file, with a mark only at the end it doesn't have", docs.TurnChanges{Changes: []event.FileChange{{Path: "statement.csv", Change: event.ChangeAdd, Patch: "+a\n"}}, BeforeMarked: []string{"statement.csv"}, MarkedKnown: true}, time.Time{}, ""},
		{"a deleted file, with a mark only at the end it doesn't have", docs.TurnChanges{Changes: []event.FileChange{{Path: "statement.csv", Change: event.ChangeDelete, Patch: "-a\n"}}, AfterMarked: []string{"statement.csv"}, MarkedKnown: true}, time.Time{}, ""},
		{"a text file the store can't vouch for", docs.TurnChanges{Changes: textModify}, time.Time{}, "file:downloaded:diff"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sr := newServiceRig(t)
			sr.svc.TurnDiff = func(context.Context, event.TurnID) (docs.TurnChanges, error) { return c.tc, nil }
			if !c.fetchedBefore.IsZero() {
				sr.svc.Fetched = func(_ context.Context, at time.Time) (bool, error) { return !at.Before(c.fetchedBefore), nil }
			}
			env := sr.s.env()
			env.Turn, env.Secrets = "turn_1", tools.NewSecrets(nil)
			reply := sr.svc.Handle(context.Background(), docwire.CLIRequest{Verb: "diff", Turn: "current", Cwd: sr.s.project}, env)
			if reply.Exit != docwire.ExitFound {
				t.Fatalf("diff: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
			}
			if got := strings.Join(sr.s.sources(), ","); got != c.want {
				t.Fatalf("marks %q, want %q", got, c.want)
			}
		})
	}
}

// A taint that can't be recorded shows nothing, and one that isn't needed doesn't
// stop the diff.
func TestATurnDiffThatMustTaintShowsNothingIfItCant(t *testing.T) {
	sr := newServiceRig(t)
	sr.s.failMarks = true
	env := sr.s.env()
	env.Turn, env.Secrets = "turn_1", tools.NewSecrets(nil)
	req := docwire.CLIRequest{Verb: "diff", Turn: "current", Cwd: sr.s.project}
	sr.svc.TurnDiff = func(context.Context, event.TurnID) (docs.TurnChanges, error) {
		return docs.TurnChanges{Changes: []event.FileChange{{Path: "report.xlsx", Change: event.ChangeModify, Patch: "~ Sheet1!B2 1 -> 2\n"}}}, nil
	}
	if reply := sr.svc.Handle(context.Background(), req, env); reply.Stdout != "" || reply.Exit != docwire.ExitFailed {
		t.Fatalf("shown after a failed taint: %+v", reply)
	}
	sr.svc.TurnDiff = func(context.Context, event.TurnID) (docs.TurnChanges, error) {
		return docs.TurnChanges{Changes: []event.FileChange{{Path: "report.xlsx", Change: event.ChangeModify, Patch: "~ Sheet1!B2 1 -> 2\n"}},
			Before: []docs.DocEnd{{Path: "report.xlsx"}}, After: []docs.DocEnd{{Path: "report.xlsx"}}, Known: true}, nil
	}
	if reply := sr.svc.Handle(context.Background(), req, env); reply.Exit != docwire.ExitFound || !strings.Contains(reply.Stdout, "Sheet1!B2") {
		t.Fatalf("a clean diff: %+v", reply)
	}
}

// The case the store's copies alone can't answer: a downloaded document that a
// command replaced during the turn with a new file, which has no mark. The walk
// before the turn saw the mark, so the diff still taints. The attribute is set for
// real and read by the system's own call.
func TestATurnDiffRemembersADownloadItsCommandReplaced(t *testing.T) {
	sr := newServiceRig(t)
	sr.svc.Xattr = nil
	store, err := checkpoint.Open(checkpoint.Options{Dir: filepath.Join(sr.r.omniHome, "checkpoints"), Root: sr.r.project, Downloaded: docs.DownloadedFile})
	if err != nil {
		t.Fatal(err)
	}
	path := put(t, sr.r.project, "attachment.xlsx", []byte("v1"))
	name, value := "com.apple.quarantine", "0083;6729a1b0;Mail;"
	if runtime.GOOS == "linux" {
		name, value = "user.xdg.origin.url", "https://example.com/attachment.xlsx"
	}
	if err := unix.Setxattr(path, name, []byte(value), 0); err != nil {
		t.Skipf("this file system keeps no %s: %v", name, err)
	}
	turn := event.TurnID("turn_1")
	ctx := context.Background()
	if err := store.Before(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	// As a save through a temporary file and a rename does: a new file, no mark.
	tmp := put(t, sr.r.project, ".attachment.tmp", []byte("v2"))
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(path); err != nil {
		t.Fatal(err)
	} else if has, _ := docs.DownloadedFile(f); f.Close() == nil && has {
		t.Fatal("the replacement kept the mark, so this tests nothing")
	}
	if err := store.After(ctx, turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	sr.svc.TurnDiff = reviewOf(store)
	env := sr.s.env()
	env.Turn, env.Secrets = turn, tools.NewSecrets(nil)
	reply := sr.svc.Handle(ctx, docwire.CLIRequest{Verb: "diff", Turn: "current", Cwd: sr.s.project}, env)
	if reply.Exit != docwire.ExitFound {
		t.Fatalf("diff: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
	if got := strings.Join(sr.s.sources(), ","); got != "doc:downloaded" {
		t.Fatalf("marks %q", got)
	}
}

// The cases the file as it is now can't answer, with the marks set for real and
// read by the system's own call: a download a command replaced, moved over or
// deleted during the turn is shown by the diff as it was, so the diff taints. A file
// of the person's own, deleted, doesn't. A mark that can't be read counts as one.
func TestATurnDiffRemembersADownloadedFileAsItWas(t *testing.T) {
	for _, c := range []struct {
		name string
		turn func(t *testing.T, project string)
		fail bool // the walks can't read marks
		want string
	}{
		{"a clean file moved over a download", func(t *testing.T, project string) {
			if err := os.Rename(filepath.Join(project, "clean.csv"), filepath.Join(project, "statements", "december.csv")); err != nil {
				t.Fatal(err)
			}
		}, false, "file:downloaded:diff"},
		{"a download deleted and made again", func(t *testing.T, project string) {
			path := filepath.Join(project, "statements", "december.csv")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			put(t, project, "statements/december.csv", []byte("mine\n"))
		}, false, "file:downloaded:diff"},
		{"a download deleted", func(t *testing.T, project string) {
			if err := os.Remove(filepath.Join(project, "statements", "december.csv")); err != nil {
				t.Fatal(err)
			}
		}, false, "file:downloaded:diff"},
		{"a file of the person's own deleted", func(t *testing.T, project string) {
			if err := os.Remove(filepath.Join(project, "clean.csv")); err != nil {
				t.Fatal(err)
			}
		}, false, ""},
		{"a file of the person's own changed, when marks can't be read", func(t *testing.T, project string) {
			put(t, project, "clean.csv", []byte("changed\n"))
		}, true, "file:downloaded:diff"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sr := newServiceRig(t)
			store, err := checkpoint.Open(checkpoint.Options{Dir: filepath.Join(sr.r.omniHome, "checkpoints"), Root: sr.r.project, Downloaded: docs.DownloadedFile})
			if err != nil {
				t.Fatal(err)
			}
			put(t, sr.r.project, "clean.csv", []byte("mine\n"))
			if err := os.Mkdir(filepath.Join(sr.r.project, "statements"), 0o755); err != nil {
				t.Fatal(err)
			}
			marktest.Mark(t, put(t, sr.r.project, "statements/december.csv", []byte("from the bank\n")))
			if c.fail {
				marktest.Failing(t)
			}
			turn := event.TurnID("turn_1")
			ctx := context.Background()
			if err := store.Before(ctx, turn, "call_1"); err != nil {
				t.Fatal(err)
			}
			c.turn(t, sr.r.project)
			if err := store.After(ctx, turn, "call_1"); err != nil {
				t.Fatal(err)
			}
			sr.svc.TurnDiff = reviewOf(store)
			env := sr.s.env()
			env.Turn, env.Secrets = turn, tools.NewSecrets(nil)
			reply := sr.svc.Handle(ctx, docwire.CLIRequest{Verb: "diff", Turn: "current", Cwd: sr.s.project}, env)
			if reply.Exit != docwire.ExitFound {
				t.Fatalf("diff: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
			}
			if got := strings.Join(sr.s.sources(), ","); got != c.want {
				t.Fatalf("marks %q, want %q; diff %q", got, c.want, reply.Stdout)
			}
		})
	}
}
