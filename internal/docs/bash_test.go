package docs_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/pdfium/pdftest"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// The whole way: the session's bash tool runs a command in the real sandbox, the
// command runs omni doc (this test binary, as docClient), and the session's
// Service answers over the descriptor the bash tool gave it. What the model gets
// is the command's output.
func TestOmniDocWorksFromACommandInTheSandbox(t *testing.T) {
	r := newRig(t)
	svc, s := newService(t, r, false)
	sb, err := sandbox.New(sandbox.Options{
		Policy: func() (sandbox.Policy, error) {
			folders := []event.Folder{{Path: r.project, Access: event.AccessRW}}
			return sandbox.Policy{Folders: folders, Project: folders}, nil
		},
		Home: r.home, OmniHome: r.omniHome,
	})
	if err != nil {
		t.Skipf("sandbox unavailable: %v", err)
	}
	defer sb.Close()
	put(t, r.project, "report.docx", richDocx().zip(t))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Run a copy from the project: Linux's sandbox gives a command its own /tmp,
	// where the test binary Go built isn't, though omni's own install path is seen.
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(r.project, ".omni-doc-test")
	if err := os.WriteFile(self, data, 0o755); err != nil {
		t.Fatal(err)
	}
	b := &tools.Bash{Processes: &tools.Processes{Grace: 200 * time.Millisecond}}
	defer b.Processes.Shutdown(context.Background())
	run := func(command string, docs tools.Documents) string {
		t.Helper()
		in, _ := json.Marshal(map[string]any{"command": command})
		env := tools.Env{Workspace: r.project, Sandbox: sb, Sink: s, Documents: docs}
		res, err := b.Run(context.Background(), tools.Call{ID: "c1", Name: "bash", Input: in}, env)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Output   string `json:"output"`
			ExitCode int    `json:"exitCode"`
		}
		json.Unmarshal(res.Output, &out)
		return out.Output
	}
	q := "'" + self + "' " + docClientArg
	// Two at once, in a pipeline, from a script: each gets its own answer.
	out := run(q+" read report.docx & "+q+" read report.docx | grep -c 'Revenue grew'; wait", svc)
	if !strings.Contains(out, "Revenue grew in 2025") || !strings.Contains(out, "1\n") {
		t.Fatalf("read in a command: %q", out)
	}
	if len(s.sources()) != 0 {
		t.Fatalf("a project file tainted: %v", s.sources())
	}
	// A command whose session serves no documents is told it needs one.
	out = run(q+" read report.docx", nil)
	if !strings.Contains(out, "no answer: no session") {
		t.Fatalf("with no documents: %q", out)
	}
}

// omni doc look in a command the bash tool runs: the pictures the person allowed
// go with that command's result, which is how they reach the model, and not with
// any other call's.
func TestOmniDocLookShowsPagesWithTheCommandsResult(t *testing.T) {
	r := newRig(t)
	sb, err := sandbox.New(sandbox.Options{
		Policy: func() (sandbox.Policy, error) {
			folders := []event.Folder{{Path: r.project, Access: event.AccessRW}}
			return sandbox.Policy{Folders: folders, Project: folders}, nil
		},
		Home: r.home, OmniHome: r.omniHome,
	})
	if err != nil {
		t.Skipf("sandbox unavailable: %v", err)
	}
	defer sb.Close()
	opts := docs.Options{Home: r.home, OmniHome: r.omniHome, Folders: func() []event.Folder {
		return []event.Folder{{Path: r.project, Access: event.AccessRW}}
	}}
	if raceBuild {
		opts.Timeout = 10 * time.Minute
	}
	c := docs.New(opts)
	t.Cleanup(func() { c.Close() })
	svc := &docs.Service{
		Client: c, Renders: filepath.Join(r.project, ".renders"), Xattr: func(string, string) (bool, error) { return false, nil },
		Sending: func() docs.Sending { return docs.Sending{Model: "test-model"} },
	}
	put(t, r.project, "scan.pdf", pdftest.Scan("Cover", ""))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(r.project, ".omni-doc-test")
	if err := os.WriteFile(self, data, 0o755); err != nil {
		t.Fatal(err)
	}
	b := &tools.Bash{Processes: &tools.Processes{Grace: 200 * time.Millisecond}}
	defer b.Processes.Shutdown(context.Background())
	log := &lookLog{answer: event.AllowOnce}
	run := func(command string, images *tools.ImageStore) (tools.Result, string) {
		t.Helper()
		in, _ := json.Marshal(map[string]any{"command": command, "timeout_ms": 600_000})
		env := tools.Env{Turn: "turn-1", Workspace: r.project, Sandbox: sb, Sink: log, Gate: log, Documents: svc, Images: images}
		res, err := b.Run(context.Background(), tools.Call{ID: "c1", Name: "bash", Input: in}, env)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Output string `json:"output"`
		}
		json.Unmarshal(res.Output, &out)
		return res, out.Output
	}
	q := "'" + self + "' " + docClientArg
	store := &tools.ImageStore{Root: t.TempDir(), Session: "ses_look"}
	res, out := run(q+" look scan.pdf", store)
	if len(res.Images) != 1 || !strings.Contains(out, "page 2 has no text omni can trust, so it is shown below as a picture. The person allowed it to be sent to test-model.") {
		t.Fatalf("images %+v output %q", res.Images, out)
	}
	if _, ok := tools.LoadImage(store.Root, res.Images[0]); !ok {
		t.Fatal("the picture isn't in the session's store")
	}
	if len(log.asked) != 1 {
		t.Fatalf("asked %d times", len(log.asked))
	}
	// A model that takes no pictures has no store, and the command is told so.
	res, out = run(q+" look scan.pdf", nil)
	if len(res.Images) != 0 || !strings.Contains(out, "can't be shown pictures") || len(log.asked) != 1 {
		t.Fatalf("with no store: %+v %q", res.Images, out)
	}
}
