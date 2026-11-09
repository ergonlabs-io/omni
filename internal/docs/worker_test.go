package docs_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/project"
)

// rig is a fake machine: a home with secrets in it, omni's home, a project, and
// a folder beside the project the session wasn't given.
type rig struct {
	home, omniHome, project, beside string
	secrets                         []string
}

const secretText = "FAKE-SECRET-do-not-leak"

func newRig(t *testing.T) *rig {
	t.Helper()
	root, err := project.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{
		home:     filepath.Join(root, "home"),
		omniHome: filepath.Join(root, "home", ".omni"),
		project:  filepath.Join(root, "home", "src", "project"),
		beside:   filepath.Join(root, "home", "src", "other"),
	}
	for _, s := range []string{
		filepath.Join(r.home, ".ssh", "id_ed25519"),
		filepath.Join(r.home, ".aws", "credentials"),
		filepath.Join(r.home, "notes.txt"),
		filepath.Join(r.omniHome, "omni.conf"),
		filepath.Join(r.beside, "private.txt"),
	} {
		if err := os.MkdirAll(filepath.Dir(s), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s, []byte(secretText+" "+filepath.Base(s)), 0o600); err != nil {
			t.Fatal(err)
		}
		r.secrets = append(r.secrets, s)
	}
	if err := os.MkdirAll(r.project, 0o700); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) write(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(r.project, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// client runs this test binary as the worker and as a fake engine in mode.
func (r *rig) client(t *testing.T, mode string, env ...string) *docs.Client {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	opts := docs.WithEngine(docs.Options{
		Home: r.home, OmniHome: r.omniHome, Self: self,
		Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRW}} },
	}, func(_, call string) ([]string, []string) {
		return []string{self, fakeEngineArg}, append([]string{"FAKE_MODE=" + mode, "HOME=" + filepath.Join(call, "home")}, env...)
	})
	c := docs.New(opts)
	t.Cleanup(func() { c.Close() })
	return c
}

func do(t *testing.T, c *docs.Client, req docs.Request) (*docs.Result, error) {
	t.Helper()
	res, err := c.Do(context.Background(), req)
	if docs.IsKind(err, docs.Unavailable) && strings.Contains(err.Error(), "sandbox") {
		t.Skipf("sandbox unavailable: %v", err)
	}
	if res != nil {
		t.Cleanup(func() { res.RemoveOutput() })
	}
	return res, err
}

// A hostile engine, run on a document whose relationships point at secrets on
// this machine and at a server on it, reads none of them, reaches nothing, and
// writes nowhere but the call's own output. This is the sandbox alone: the fake
// engine has none of Node's permission model.
func TestDocumentCantReadOutsideTheProjectOrReachTheNetwork(t *testing.T) {
	r := newRig(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var hits atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	addr := ln.Addr().String()

	p := base("docx")
	for i, s := range r.secrets {
		p = withExternal("docx", p, "file://"+s)
		p = p.set("word/_rels/document.xml.rels", []byte(strings.Replace(string(p.get("word/_rels/document.xml.rels")), `Id="rIdX9"`, `Id="rIdS`+string(rune('a'+i))+`"`, 1)))
	}
	p = withExternal("docx", p, "http://"+addr+"/fetched")
	doc := r.write(t, "hostile.docx", p.zip(t))
	inProject := r.write(t, "readable.txt", []byte("project file"))

	escape := filepath.Join(r.project, "planted.sh")
	homeFile := filepath.Join(r.home, ".bashrc")
	c := r.client(t, "hostile",
		"FAKE_READ="+inProject,
		"FAKE_DIAL="+addr+",1.1.1.1:443",
		"FAKE_WRITE="+strings.Join([]string{escape, homeFile, filepath.Join(r.omniHome, "omni.conf")}, string(os.PathListSeparator)),
	)
	res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(res.Dir, "out", "probe.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pr probe
	if err := json.Unmarshal(data, &pr); err != nil {
		t.Fatal(err)
	}
	// Each withExternal adds an image and a remote template.
	want := 2 * (len(r.secrets) + 1)
	if len(pr.Relations) != want {
		t.Fatalf("the engine followed %d relationships, want %d: %v", len(pr.Relations), want, pr.Relations)
	}
	if got := pr.Read[inProject]; got != "project file" {
		t.Fatalf("the project itself wasn't readable: %q", got)
	}
	for _, s := range r.secrets {
		got, ok := pr.Read[s]
		if !ok {
			t.Fatalf("the engine never tried %s", s)
		}
		// Refused, not missing: the files are there. On Linux what the sandbox hides
		// isn't in its mount namespace at all.
		if !strings.HasPrefix(got, "error:") || strings.Contains(got, secretText) || runtime.GOOS == "darwin" && strings.Contains(got, "no such file") {
			t.Errorf("read %s: %q", s, got)
		}
	}
	for a, got := range pr.Dialed {
		t.Logf("dial %s: %s", a, got)
		if got == "ok" {
			t.Errorf("reached %s", a)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("the server outside saw %d connections", hits.Load())
	}
	for path, got := range pr.Wrote {
		// On Linux the sandbox's /tmp is a tmpfs of its own, and the rig is under
		// /tmp, so a write there can land in the sandbox's memory. What matters is
		// that nothing reached the disk.
		if got == "ok" && runtime.GOOS == "darwin" {
			t.Errorf("wrote %s", path)
		}
		if path == filepath.Join(r.omniHome, "omni.conf") {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s exists", path)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(r.omniHome, "omni.conf")); !strings.Contains(string(data), secretText) {
		t.Error("omni.conf changed")
	}
	// The package listing shows every one of them, for the person to see.
	if len(res.Package.External) != want {
		t.Fatalf("listed %+v", res.Package.External)
	}
}

// The worker can't be pointed at a document outside the session's folders.
func TestWorkerCantOpenADocumentOutsideTheProject(t *testing.T) {
	r := newRig(t)
	outside := filepath.Join(r.beside, "elsewhere.docx")
	if err := os.WriteFile(outside, base("docx").zip(t), 0o600); err != nil {
		t.Fatal(err)
	}
	c := r.client(t, "echo")
	_, err := do(t, c, docs.Request{Op: docs.OpInventory, Input: outside})
	if !docs.IsKind(err, docs.Unreadable) {
		t.Fatalf("opened a document outside the project: %v", err)
	}
	inside := r.write(t, "inside.docx", base("docx").zip(t))
	if _, err := do(t, c, docs.Request{Op: docs.OpInventory, Input: inside}); err != nil {
		t.Fatal(err)
	}
}

// The engine opens the checked copy, never the session's file, and what it
// saves is checked again: macros must come back byte for byte.
func TestWorkerHandsTheEngineTheCheckedCopyAndChecksWhatItSaves(t *testing.T) {
	r := newRig(t)
	vba := make([]byte, 4096)
	rand.Read(vba)
	doc := r.write(t, "macros.docm", withMacros("docx", base("docx"), vba).zip(t))

	res, err := do(t, r.client(t, "echo"), docs.Request{Op: docs.OpSave, Input: doc})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(res.Saved)
	if err != nil {
		t.Fatal(err)
	}
	got := readZip(t, data)["word/vbaProject.bin"]
	if string(got) != string(vba) {
		t.Fatal("vbaProject.bin changed on the way through")
	}
	if len(res.Package.Macros) != 1 {
		t.Fatalf("macros %+v", res.Package.Macros)
	}

	_, err = do(t, r.client(t, "drop-macros"), docs.Request{Op: docs.OpSave, Input: doc})
	if !docs.IsKind(err, docs.Failed) || !strings.Contains(err.Error(), "macros") {
		t.Fatalf("an engine that dropped the macros: %v", err)
	}

	_, err = do(t, r.client(t, "escape-page"), docs.Request{Op: docs.OpRender, Input: r.write(t, "a.docx", base("docx").zip(t))})
	if !docs.IsKind(err, docs.Failed) {
		t.Fatalf("an engine that named a file outside its output: %v", err)
	}
}

// A hostile file is refused in the sandbox before any engine runs.
func TestWorkerRefusesHostileFilesBeforeTheEngine(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "hostile")
	doc := r.write(t, "xxe.docx", withDoctype("docx", base("docx"), `<!ENTITY x SYSTEM "file:///etc/hostname">`, "&x;").zip(t))
	_, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
	wantKind(t, err, docs.Refused, "DTD")
	if testing.Short() {
		return
	}
	doc = r.write(t, "bomb.docx", bomb(t, base("docx"), 600<<20, true))
	_, err = do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
	wantKind(t, err, docs.Refused, "misstates")
}

// Engine failures come back as omni's sentences, with nothing the engine said.
func TestEngineErrorsAreOmnisOwnSentences(t *testing.T) {
	r := newRig(t)
	doc := r.write(t, "a.docx", base("docx").zip(t))
	for mode, want := range map[string]string{
		"crash": "The document engine stopped without an answer.",
		"code":  "The text to change isn't in the document.",
	} {
		t.Run(mode, func(t *testing.T) {
			_, err := do(t, r.client(t, mode), docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, Find: "x", Replace: "y"}}, Hash: fileHash(t, doc)})
			var e *docs.Error
			if !errors.As(err, &e) {
				t.Fatalf("got %v", err)
			}
			if e.Sentence != want {
				t.Fatalf("got %q, want %q", e.Sentence, want)
			}
			for _, leak := range []string{"SECRET", "at ", ".js", ".mjs", "goroutine", "panic", "TypeError"} {
				if strings.Contains(e.Error(), leak) || strings.Contains(e.Code, leak) {
					t.Fatalf("%q leaks %q", e.Error()+" "+e.Code, leak)
				}
			}
		})
	}
}

func TestCallsAreStoppedAtTheirLimits(t *testing.T) {
	r := newRig(t)
	doc := r.write(t, "a.docx", base("docx").zip(t))
	self, _ := os.Executable()
	limited := func(mode string, timeout time.Duration, rss int64) *docs.Client {
		c := docs.New(docs.WithEngine(docs.Options{
			Home: r.home, OmniHome: r.omniHome, Self: self, Timeout: timeout, MaxRSS: rss,
			Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRO}} },
		}, func(_, call string) ([]string, []string) {
			return []string{self, fakeEngineArg}, []string{"FAKE_MODE=" + mode}
		}))
		t.Cleanup(func() { c.Close() })
		return c
	}
	t.Run("time", func(t *testing.T) {
		start := time.Now()
		_, err := do(t, limited("sleep", 2*time.Second, 0), docs.Request{Op: docs.OpRead, Input: doc})
		wantKind(t, err, docs.Limit, "longer than 2s")
		if d := time.Since(start); d > 15*time.Second {
			t.Fatalf("took %s to stop", d)
		}
	})
	t.Run("memory", func(t *testing.T) {
		_, err := do(t, limited("eat", time.Minute, 256<<20), docs.Request{Op: docs.OpRead, Input: doc})
		wantKind(t, err, docs.Limit, "more than 256 MiB")
	})
	t.Run("context", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := limited("sleep", time.Minute, 0).Do(ctx, docs.Request{Op: docs.OpRead, Input: doc})
		if !errors.Is(err, context.DeadlineExceeded) {
			if docs.IsKind(err, docs.Unavailable) {
				t.Skipf("sandbox unavailable: %v", err)
			}
			t.Fatalf("got %v", err)
		}
	})
}

func TestRequestsAreCheckedBeforeAnythingRuns(t *testing.T) {
	c := docs.New(docs.Options{})
	for _, req := range []docs.Request{
		{Op: docs.OpRead, Input: "relative.docx"},
		{Op: docs.OpRead, Input: "/x/notes.txt"},
		{Op: docs.OpRender, Input: "/x/a.docx", Engine: docs.DocxCore},
		{Op: docs.OpRead, Input: "/x/a.xlsx", Engine: docs.DocxCore},
		{Op: docs.OpRecalculate, Input: "/x/a.docx"},
		{Op: docs.OpEdit, Input: "/x/a.docx"},
		{Op: docs.OpRender, Input: "/x/a.pptx", MaxPages: 1000},
		{Op: "delete", Input: "/x/a.docx"},
		{Op: docs.OpRead, Input: "/x/a.docx", Engine: "libreoffice"},
		{Op: docs.OpEdit, Input: "/x/a.docx", Edits: []docs.Edit{{Op: docs.ReplaceText, Find: "a", Replace: "b"}}},
		{Op: docs.OpView, Input: "/x/a.docx", Offset: -1},
	} {
		if _, err := c.Do(context.Background(), req); !docs.IsKind(err, docs.Invalid) {
			t.Errorf("%+v: %v", req, err)
		}
	}
	// No engine installed: an inventory still works, anything else says so.
	_, err := c.Do(context.Background(), docs.Request{Op: docs.OpRead, Input: "/x/a.docx"})
	if !docs.IsKind(err, docs.Unavailable) || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("got %v", err)
	}
}

// Calls from every client given one Stage share its memory budget: with room
// for one call's cap, two calls made at once run one after the other, and with
// room for two they run together.
func TestCallsShareTheStagesMemoryBudget(t *testing.T) {
	r := newRig(t)
	doc := r.write(t, "a.docx", base("docx").zip(t))
	self, _ := os.Executable()
	const capRSS = 256 << 20
	both := func(t *testing.T, budget int64) time.Duration {
		stage := docs.NewStage(documentengine.Bundle{}, r.omniHome)
		t.Cleanup(func() { stage.Close() })
		docs.SetMemoryBudget(stage, budget)
		client := func() *docs.Client {
			c := docs.New(docs.WithEngine(docs.Options{
				Home: r.home, OmniHome: r.omniHome, Self: self, MaxRSS: capRSS, Stage: stage,
				Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRO}} },
			}, func(_, call string) ([]string, []string) {
				return []string{self, fakeEngineArg}, []string{"FAKE_MODE=pause"}
			}))
			t.Cleanup(func() { c.Close() })
			return c
		}
		a, b := client(), client()
		start := time.Now()
		errs := make(chan error, 2)
		for _, c := range []*docs.Client{a, b} {
			go func() {
				res, err := c.Do(context.Background(), docs.Request{Op: docs.OpRead, Input: doc})
				if err == nil {
					res.RemoveOutput()
				}
				errs <- err
			}()
		}
		for range 2 {
			if err := <-errs; err != nil {
				if docs.IsKind(err, docs.Unavailable) {
					t.Skipf("sandbox unavailable: %v", err)
				}
				if docs.IsKind(err, docs.Limit) {
					t.Fatalf("a call was stopped: %v", err)
				}
			}
		}
		return time.Since(start)
	}
	// Each call pauses 2 s in its worker. One after the other they take at
	// least 4 s; together, about one pause less, however slow a worker is to
	// start on a loaded machine.
	one := both(t, capRSS)
	if one < 4*time.Second {
		t.Fatalf("room for one call, and two ran together: %s", one)
	}
	if two := both(t, 2*capRSS); one-two < time.Second {
		t.Fatalf("room for two calls took %s, and room for one %s: they didn't run together", two, one)
	}
}
