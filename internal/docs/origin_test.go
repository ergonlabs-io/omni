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

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// omni doc read taints the session by where the document came from, before
// any of its text is shown. A download or an email attachment, a file the session
// fetched itself and a file outside the project taint; a file the person keeps in
// the project and one the session made don't. None of these needs the engine:
// a view is omni's own parser, in the sandboxed worker.

func TestReadOfAFileThePersonKeepsInTheProjectDoesntTaint(t *testing.T) {
	sr := newServiceRig(t)
	path := put(t, sr.r.project, "report.docx", richDocx().zip(t))
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{"report.docx"}})
	if reply.Exit != 0 || !strings.Contains(reply.Stdout, "Revenue grew in 2025") || !strings.Contains(reply.Stdout, "sha256:") {
		t.Fatalf("read: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
	if marks := sr.s.sources(); len(marks) != 0 {
		t.Fatalf("%s tainted the session: %v", path, marks)
	}
}

func TestReadOfAFileOutsideTheProjectTaints(t *testing.T) {
	sr := newServiceRig(t)
	path := put(t, sr.s.outside, "elsewhere.docx", richDocx().zip(t))
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{path}})
	if reply.Exit != 0 {
		t.Fatalf("read: %d %q", reply.Exit, reply.Error)
	}
	if got := sr.s.sources(); strings.Join(got, ",") != "file:doc" {
		t.Fatalf("marks: %v", got)
	}
}

// A file a browser or a mail client saved carries the mark it left: macOS's
// quarantine attribute, or the origin freedesktop browsers record. The attribute
// is set for real and read by the system's own call.
func TestReadOfADownloadedOrEmailedFileTaints(t *testing.T) {
	sr := newServiceRig(t)
	sr.svc.Xattr = nil
	path := put(t, sr.r.project, "attachment.docx", richDocx().zip(t))
	name, value := "com.apple.quarantine", "0083;6729a1b0;Mail;"
	if runtime.GOOS == "linux" {
		name, value = "user.xdg.origin.url", "https://example.com/attachment.docx"
	}
	if err := unix.Setxattr(path, name, []byte(value), 0); err != nil {
		t.Skipf("this file system keeps no %s: %v", name, err)
	}
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{path}})
	if reply.Exit != 0 {
		t.Fatalf("read: %d %q", reply.Exit, reply.Error)
	}
	if got := sr.s.sources(); strings.Join(got, ",") != "doc:downloaded" {
		t.Fatalf("marks: %v", got)
	}
	// The same file without the mark is the person's own.
	other := put(t, sr.r.project, "own.docx", richDocx().zip(t))
	sr.s.marks = nil
	call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{other}})
	if got := sr.s.sources(); len(got) != 0 {
		t.Fatalf("an unmarked file tainted: %v", got)
	}
}

// An edit doesn't wash a download: saved over the document or to another name, the
// file still carries the mark, and a later session that reads it is tainted.
func TestAnEditedDownloadIsStillADownload(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	svc.Xattr = nil
	path := put(t, r.project, "attachment.docx", richDocx().zip(t))
	name, value := "com.apple.quarantine", "0083;6729a1b0;Mail;"
	if runtime.GOOS == "linux" {
		name, value = "user.xdg.origin.url", "https://example.com/attachment.docx"
	}
	if err := unix.Setxattr(path, name, []byte(value), 0); err != nil {
		t.Skipf("this file system keeps no %s: %v", name, err)
	}
	own := put(t, r.project, "own.docx", richDocx().zip(t))
	edit := func(file, out string) {
		t.Helper()
		var v docs.View
		read := call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{file}, JSON: true})
		if err := docwire.DecodeJSON(read.Stdout, &v); err != nil {
			t.Fatalf("read %s: %v %q", file, err, read.Error)
		}
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{file}, Hash: v.Hash, Out: out,
			Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"2026"}`)})
		if reply.Exit != 0 {
			t.Fatalf("edit %s: %d %q", file, reply.Exit, reply.Error)
		}
	}
	// A later session, which has read nothing yet.
	marksOf := func(file string) string {
		t.Helper()
		s.marks = nil
		if reply := call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{file}}); reply.Exit != 0 {
			t.Fatalf("read %s: %d %q", file, reply.Exit, reply.Error)
		}
		return strings.Join(s.sources(), ",")
	}
	edit(path, "copy.docx")
	if got := marksOf("copy.docx"); got != "doc:downloaded" {
		t.Errorf("a download saved to --out reads as %q", got)
	}
	edit(path, "")
	if got := marksOf(path); got != "doc:downloaded" {
		t.Errorf("a download edited in place reads as %q", got)
	}
	// The person's own document gains no mark on the way.
	edit(own, "own-copy.docx")
	if got := marksOf("own-copy.docx"); got != "" {
		t.Errorf("the person's own document, saved to --out, reads as %q", got)
	}
}

// A file the session changed after it had brought something in from the network
// may be what it fetched; one from before is the person's. A download that kept
// the server's older date still counts from when it came.
func TestReadOfAFileTheSessionFetchedTaints(t *testing.T) {
	sr := newServiceRig(t)
	old := put(t, sr.r.project, "before.docx", richDocx().zip(t))
	// A file's ctime is the file system's own clock and can't be set, so the fetch is
	// dated by that clock too: by a file made once it reads later than the old one.
	fetchedAt := fileClockAfter(t, old)
	sr.svc.Fetched = func(_ context.Context, mod time.Time) (bool, error) { return !mod.Before(fetchedAt), nil }

	call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{old}})
	if got := sr.s.sources(); len(got) != 0 {
		t.Fatalf("a file from before the fetch tainted: %v", got)
	}
	for _, name := range []string{"fetched.docx", "dated.docx"} {
		sr.s.marks = nil
		fetched := put(t, sr.r.project, name, richDocx().zip(t))
		if name == "dated.docx" {
			past := time.Now().Add(-24 * time.Hour)
			if err := os.Chtimes(fetched, past, past); err != nil {
				t.Fatal(err)
			}
		}
		reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{fetched}})
		if reply.Exit != 0 {
			t.Fatalf("read: %d %q", reply.Exit, reply.Error)
		}
		if got := sr.s.sources(); strings.Join(got, ",") != "doc:fetched" {
			t.Fatalf("%s: marks %v", name, got)
		}
	}
}

// fileClockAfter is a time on the file system's clock later than the file's own.
// It makes scratch files beside it until one reads later, which on a coarse clock
// takes as long as the grain.
func fileClockAfter(t *testing.T, path string) time.Time {
	t.Helper()
	ref, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	probe := path + ".probe"
	defer os.Remove(probe)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if err := os.WriteFile(probe, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(probe)
		if err != nil {
			t.Fatal(err)
		}
		if info.ModTime().After(ref.ModTime()) {
			return info.ModTime()
		}
	}
	t.Fatal("the file system's clock never moved on")
	return time.Time{}
}

// A file the session made, in a session that has fetched nothing, is clean.
func TestReadOfAFileTheSessionMadeDoesntTaint(t *testing.T) {
	sr := newServiceRig(t)
	sr.svc.Fetched = func(context.Context, time.Time) (bool, error) { return false, nil }
	made := put(t, sr.r.project, "draft.pptx", richPptx().zip(t))
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{made}})
	if reply.Exit != 0 || !strings.Contains(reply.Stdout, "Budget 2025") {
		t.Fatalf("read: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
	if got := sr.s.sources(); len(got) != 0 {
		t.Fatalf("marks: %v", got)
	}
}

// The mark comes before the text: a session whose taint can't be recorded is shown
// nothing of the document.
func TestReadShowsNothingWhenTheTaintCantBeMarked(t *testing.T) {
	sr := newServiceRig(t)
	sr.s.failMarks = true
	path := put(t, sr.s.outside, "elsewhere.xlsx", richXlsx().zip(t))
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{path}})
	if reply.Exit == 0 || reply.Stdout != "" || strings.Contains(reply.Error, "North") || !strings.Contains(reply.Error, "taint") {
		t.Fatalf("read: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
}

// diff, render and check show a document too, so they taint the same way.
func TestEveryVerbThatShowsADocumentTaintsByItsOrigin(t *testing.T) {
	sr := newServiceRig(t)
	in := put(t, sr.r.project, "a.docx", richDocx().zip(t))
	out := put(t, sr.s.outside, "b.docx", richDocx().zip(t))
	for _, req := range []docwire.CLIRequest{
		{Verb: "diff", Files: []string{in, out}},
		{Verb: "check", Files: []string{out}},
		{Verb: "render", Files: []string{out}},
	} {
		sr.s.marks = nil
		call(t, sr.svc, sr.s, req)
		if got := sr.s.sources(); strings.Join(got, ",") != "file:doc" {
			t.Errorf("%s: marks %v", req.Verb, got)
		}
	}
}

// omni doc reaches only what the session can: nothing it can't read, and no
// write where it can't write.
func TestOmniDocKeepsToTheSessionsFiles(t *testing.T) {
	sr := newServiceRig(t)
	secret := filepath.Join(sr.r.home, "secret.docx")
	if err := os.WriteFile(secret, richDocx().zip(t), 0o600); err != nil {
		t.Fatal(err)
	}
	reply := call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{secret}})
	if reply.Exit == 0 || strings.Contains(reply.Stdout+reply.Error, "Revenue") {
		t.Fatalf("read a file outside the session: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
	reply = call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "read", Files: []string{"../../secret.docx"}})
	if reply.Exit == 0 {
		t.Fatalf("read by a relative path out of the project: %q", reply.Stdout)
	}
	out := put(t, sr.s.outside, "b.docx", richDocx().zip(t))
	reply = call(t, sr.svc, sr.s, docwire.CLIRequest{Verb: "edit", Files: []string{out}, Hash: "sha256:" + strings.Repeat("0", 64), Edits: rawEdits(`{"op":"replace","at":"p3","find":"2025","with":"x"}`)})
	if reply.Exit == 0 || !strings.Contains(reply.Error, "can write") {
		t.Fatalf("edited a file it can only read: %d %q", reply.Exit, reply.Error)
	}
	if len(sr.s.sources()) != 0 {
		t.Fatalf("a refusal tainted: %v", sr.s.sources())
	}
}
