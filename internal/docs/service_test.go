package docs_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// session is what a Service sees of a session: its project, which it can read
// and write, a folder beside it that it can only read, and the taint marks it
// makes, in order.
type session struct {
	project, outside string
	mu               sync.Mutex
	marks            []event.Taint
	failMarks        bool
}

func (s *session) Emit(it event.Item) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failMarks {
		return errors.New("the log is full")
	}
	if t, ok := it.Body.(event.Taint); ok {
		s.marks = append(s.marks, t)
	}
	return nil
}

func (s *session) EmitDelta(event.Delta) {}

func (s *session) sources() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range s.marks {
		out = append(out, m.Source)
	}
	return out
}

func within(dir, path string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// The session's sandbox, as the Service asks it.
func (s *session) Confine(cmd tools.Command) (tools.Command, error) { return cmd, nil }
func (s *session) Explain(string) string                            { return "" }
func (s *session) CheckRead(p string) error {
	if within(s.project, p) || within(s.outside, p) {
		return nil
	}
	return errors.New("not readable")
}
func (s *session) CheckWrite(p string) error {
	if within(s.project, p) {
		return nil
	}
	return errors.New("not writable")
}
func (s *session) Outside(p string) (bool, error)  { return !within(s.project, p), nil }
func (s *session) Dependency(string) (bool, error) { return false, nil }

func (s *session) env() tools.Env {
	return tools.Env{Workspace: s.project, Sandbox: s, Sink: s}
}

// newService is a Service for the rig's project, with the real engine when one is
// built and none otherwise.
func newService(t *testing.T, r *rig, engine bool) (*docs.Service, *session) {
	t.Helper()
	outside := filepath.Join(filepath.Dir(r.project), "downloads")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	var c *docs.Client
	if engine {
		c = realClient(t, r)
	} else {
		c = docs.New(docs.Options{Home: r.home, OmniHome: r.omniHome, Folders: func() []event.Folder {
			return []event.Folder{{Path: r.project, Access: event.AccessRW}, {Path: outside, Access: event.AccessRO}}
		}})
		t.Cleanup(func() { c.Close() })
	}
	s := &session{project: r.project, outside: outside}
	svc := &docs.Service{Client: c, Renders: filepath.Join(r.project, ".renders"), Xattr: func(string, string) (bool, error) { return false, nil }}
	return svc, s
}

// call is one `omni doc` command, as the Service answers it.
func call(t *testing.T, svc *docs.Service, s *session, req docwire.CLIRequest) docwire.CLIReply {
	t.Helper()
	if req.Cwd == "" {
		req.Cwd = s.project
	}
	reply := svc.Handle(context.Background(), req, s.env())
	if strings.Contains(reply.Error, "sandbox") && reply.Exit == docwire.ExitUnavailable {
		t.Skipf("sandbox unavailable: %s", reply.Error)
	}
	return reply
}

func put(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// view reads a document's whole view through the Service.
func view(t *testing.T, svc *docs.Service, s *session, path string) docs.View {
	t.Helper()
	var all docs.View
	for offset := 0; ; {
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{path}, Offset: offset, JSON: true})
		if reply.Exit != 0 {
			t.Fatalf("read %s: %d %s", path, reply.Exit, reply.Error)
		}
		var v docs.View
		if err := json.Unmarshal([]byte(reply.Stdout), &v); err != nil {
			t.Fatal(err)
		}
		all.Hash, all.Total = v.Hash, v.Total
		all.Items = append(all.Items, v.Items...)
		if v.Next == 0 {
			return all
		}
		offset = v.Next
	}
}

// texts are a view's items as the model reads them, by anchor.
func texts(v docs.View) map[string]string {
	out := map[string]string{}
	for _, it := range v.Items {
		var b strings.Builder
		for _, s := range it.Spans {
			b.WriteString(s.Text)
		}
		out[it.Anchor] += b.String()
	}
	return out
}

func parts(t *testing.T, path string) map[string][]byte {
	t.Helper()
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	out := map[string][]byte{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		out[f.Name] = b
	}
	return out
}

// onlyChanged fails unless every part of before is in after, byte for byte,
// but those named, and after adds none but those named (a name ending in / is
// a folder).
func onlyChanged(t *testing.T, before, after map[string][]byte, allowed ...string) {
	t.Helper()
	ok := func(name string) bool {
		for _, a := range allowed {
			if name == a || strings.HasSuffix(a, "/") && strings.HasPrefix(name, a) {
				return true
			}
		}
		return false
	}
	for name, b := range before {
		a, there := after[name]
		switch {
		case !there && !ok(name):
			t.Errorf("%s was dropped", name)
		case there && !bytes.Equal(a, b) && !ok(name):
			t.Errorf("%s changed, and the edit had no business there", name)
		}
	}
	for name := range after {
		if _, there := before[name]; !there && !ok(name) {
			t.Errorf("%s was added", name)
		}
	}
}

// sameItems fails unless the two views have the same items but those named.
func sameItems(t *testing.T, before, after map[string]string, changed ...string) {
	t.Helper()
	skip := map[string]bool{}
	for _, c := range changed {
		skip[c] = true
	}
	for anchor, text := range before {
		if skip[anchor] {
			continue
		}
		if after[anchor] != text {
			t.Errorf("%s changed from %q to %q", anchor, text, after[anchor])
		}
	}
	for anchor := range after {
		if _, ok := before[anchor]; !ok && !skip[anchor] {
			t.Errorf("%s was added: %q", anchor, after[anchor])
		}
	}
}

// serviceRig is a Service with no engine, for what needs none: views, diffs,
// origins and scope.
type serviceRig struct {
	r   *rig
	svc *docs.Service
	s   *session
}

func newServiceRig(t *testing.T) *serviceRig {
	t.Helper()
	r := newRig(t)
	svc, s := newService(t, r, false)
	return &serviceRig{r: r, svc: svc, s: s}
}

func rawEdits(edits ...string) []json.RawMessage {
	var out []json.RawMessage
	for _, e := range edits {
		out = append(out, json.RawMessage(e))
	}
	return out
}

// An edit saved to --out never writes over a file already there unless asked to,
// on the direct path as on the previewed one.
func TestAnEditToAnExistingOutNeedsReplace(t *testing.T) {
	sr := newServiceRig(t)
	put(t, sr.r.project, "report.docx", []byte("not opened: the check comes first"))
	kept := put(t, sr.r.project, "kept.docx", []byte("the person's other document"))
	edit := docwire.CLIRequest{Verb: "edit", Files: []string{"report.docx"}, Hash: "sha256:" + strings.Repeat("0", 64),
		Edits: rawEdits(`{"op":"replace","at":"p1","find":"a","with":"b"}`), Out: "kept.docx"}
	reply := call(t, sr.svc, sr.s, edit)
	if reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, "--replace") {
		t.Fatalf("an edit to an existing --out got %d %q", reply.Exit, reply.Error)
	}
	if _, err := sr.svc.PreviewEdit(context.Background(), edit, sr.s.env()); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("a previewed edit to an existing --out got %v", err)
	}
	if got, _ := os.ReadFile(kept); string(got) != "the person's other document" {
		t.Fatalf("kept.docx holds %q", got)
	}
	// With --replace, or to a new file, it goes on to the engine, which isn't here.
	for _, req := range []docwire.CLIRequest{
		func() docwire.CLIRequest { r := edit; r.Replace = true; return r }(),
		func() docwire.CLIRequest { r := edit; r.Out = "new.docx"; return r }(),
	} {
		if reply := call(t, sr.svc, sr.s, req); reply.Exit != docwire.ExitUnavailable {
			t.Fatalf("%+v got %d %q", req, reply.Exit, reply.Error)
		}
	}
}
