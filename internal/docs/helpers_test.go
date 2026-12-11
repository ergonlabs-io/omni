package docs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// liveRecords is what helpers has written down that is still running.
func liveRecords(t *testing.T, helpers *tools.Helpers) []event.ProcessRef {
	t.Helper()
	refs, err := helpers.Recorded()
	if err != nil {
		t.Fatal(err)
	}
	var live []event.ProcessRef
	for _, ref := range refs {
		if syscall.Kill(ref.PGID, 0) == nil {
			live = append(live, ref)
		}
	}
	return live
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		// sleep: poll interval of a deadline-bounded poll; nothing announces a record
		time.Sleep(10 * time.Millisecond)
	}
}

// A document worker is written down while it runs, so that a daemon that starts
// after this one died finds it and stops it, and the record goes with the worker.
func TestADocumentWorkerIsWrittenDownWhileItRuns(t *testing.T) {
	r := newRig(t)
	doc := r.write(t, "a.docx", base("docx").zip(t))
	self, _ := os.Executable()
	helpers := tools.NewHelpers(filepath.Join(t.TempDir(), "helpers"))
	c := docs.New(docs.WithEngine(docs.Options{
		Home: r.home, OmniHome: r.omniHome, Self: self, Timeout: time.Minute, Helpers: helpers,
		Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRO}} },
	}, func(_, call string) ([]string, []string) {
		return []string{self, fakeEngineArg}, []string{"FAKE_MODE=sleep"}
	}))
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Do(ctx, docs.Request{Op: docs.OpRead, Input: doc})
		done <- err
	}()
	deadline := time.Now().Add(15 * time.Second)
	for len(liveRecords(t, helpers)) == 0 {
		select {
		case err := <-done:
			if docs.IsKind(err, docs.Unavailable) {
				t.Skipf("sandbox unavailable: %v", err)
			}
			t.Fatalf("the call ended before its worker was written down: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the running worker was never written down")
		}
		// sleep: poll interval of a deadline-bounded poll; nothing announces a record
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if refs, err := helpers.Recorded(); err != nil || len(refs) != 0 {
		t.Fatalf("after the call: %v %v", refs, err)
	}
}

// The OCR model's server is written down while it is loaded, and the record goes
// when it is unloaded.
func TestTheOCRServerIsWrittenDownWhileItRuns(t *testing.T) {
	p := ocrHome(t, "ok")
	p.Helpers = tools.NewHelpers(filepath.Join(t.TempDir(), "helpers"))
	err := docs.ProbeOCR(context.Background(), p)
	needOCRSandbox(t, err)
	if err != nil {
		t.Fatal(err)
	}
	if got := liveRecords(t, p.Helpers); len(got) != 1 {
		t.Fatalf("records of the loaded server: %+v", got)
	}
	docs.StopOCR(p)
	waitFor(t, "the unloaded server's record goes", func() bool {
		refs, err := p.Helpers.Recorded()
		return err == nil && len(refs) == 0
	})
}
