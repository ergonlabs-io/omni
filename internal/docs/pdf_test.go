package docs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/docs/pdfium/pdftest"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// notices is a session's log as a Service writes to it.
type notices struct{ items []event.Item }

func (n *notices) Emit(it event.Item) error { n.items = append(n.items, it); return nil }
func (n *notices) EmitDelta(event.Delta)    {}

// TestPDF runs PDFs through the same client as Office documents: the real
// worker, under the sandbox, with the PDF engine in it. The tests share one
// rig and one stage, so the engine is compiled once, by the priming call.
func TestPDF(t *testing.T) {
	r := newRig(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stage := docs.NewStage(documentengine.Bundle{}, r.omniHome)
	t.Cleanup(func() { stage.Close() })
	client := func(t *testing.T, opts docs.Options) *docs.Client {
		opts.Home, opts.OmniHome, opts.Self, opts.Stage = r.home, r.omniHome, self, stage
		if opts.Folders == nil {
			opts.Folders = func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRW}} }
		}
		c := docs.New(opts)
		t.Cleanup(func() { c.Close() })
		return c
	}
	var opts docs.Options
	if raceBuild {
		// Priming takes its call's timeout, and a race-built worker on a loaded
		// machine can take minutes to compile the engine.
		opts.Timeout = 10 * time.Minute
	}
	c := client(t, opts)

	t.Run("a snapshot is drawn with its hidden text marked where it sits", func(t *testing.T) {
		var data []byte
		for _, cs := range pdftest.Visibility() {
			if cs.Want != "" && !cs.Possibly {
				data = cs.Data
				break
			}
		}
		got, err := c.RenderSnapshot(context.Background(), "reports/a.pdf", data, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got.PageCount != 1 || len(got.Pages) != 1 || !bytes.HasPrefix(got.Pages[0].PNG, []byte("\x89PNG")) {
			t.Fatalf("%d of %d pages", len(got.Pages), got.PageCount)
		}
		if m := got.Pages[0].Marks; len(m) != 1 || m[0].Kind != docs.MarkHidden || m[0].Label == "" {
			t.Fatalf("marks %+v", m)
		}
	})

	t.Run("a snapshot's mismatch marks come from the drawn check's results for those bytes only", func(t *testing.T) {
		// The page shows 900 where its text layer says 100. The check's results
		// are handed in as the pane's lookup has them, not found by running OCR.
		data := pdftest.LyingMap("AMOUNT DUE 900 DOLLARS", "9", "1")
		found := &docs.DrawnInput{Hash: docs.HashOf(data), Checks: []docs.DrawnCheck{{
			Page: 1, Lines: 1, Compared: 1, Words: 3,
			Runs: []docs.DrawnRun{{From: 53, To: 56, Kind: docs.DrawnMismatch, Reads: "900"}},
		}}}
		mismatches := func(drawn *docs.DrawnInput) []docs.Mark {
			t.Helper()
			got, err := c.RenderSnapshot(context.Background(), "reports/a.pdf", data, nil, drawn)
			if err != nil {
				t.Fatal(err)
			}
			var out []docs.Mark
			for _, m := range got.Pages[0].Marks {
				if m.Kind == docs.MarkMismatch {
					out = append(out, m)
				}
			}
			return out
		}
		m := mismatches(found)
		if len(m) != 1 || m[0].Text != "100" || len(m[0].Boxes) != 1 || !strings.Contains(m[0].Label, `"900"`) {
			t.Fatalf("mismatch marks %+v", m)
		}
		if m := mismatches(nil); len(m) != 0 {
			t.Fatalf("marks with no results: %+v", m)
		}
		// Results of other bytes say nothing of these.
		other := *found
		other.Hash = docs.HashOf([]byte("other bytes"))
		if m := mismatches(&other); len(m) != 0 {
			t.Fatalf("marks from another file's results: %+v", m)
		}
	})

	t.Run("the first call primes the engine's cache, which later calls only read", func(t *testing.T) {
		doc := r.write(t, "plain.pdf", pdftest.Page(pdftest.Line("Quarterly report for the board", 700), ""))
		t0 := time.Now()
		if _, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc}); err != nil {
			t.Fatal(err)
		}
		cold := time.Since(t0)
		cached, _ := filepath.Glob(filepath.Join(r.omniHome, "run", "docs-*", "pdfium", "wazero-*", "*"))
		if len(cached) != 1 {
			t.Fatalf("cache files %q", cached)
		}
		if info, err := os.Stat(cached[0]); err != nil || info.Mode().Perm()&0o222 != 0 {
			t.Fatalf("the cache is writable: %v", err)
		}
		t1 := time.Now()
		res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		warm := time.Since(t1)
		t.Logf("first call %s, then %s at %d MiB", cold, warm, res.PeakRSS>>20)
		if res.PeakRSS > 300<<20 {
			t.Fatalf("a cached call held %d MiB: the cache wasn't used", res.PeakRSS>>20)
		}
	})

	t.Run("read", func(t *testing.T) {
		doc := r.write(t, "three.pdf", pdftest.Pages("first page", "second page", "third page"))
		res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		if res.Format != docs.PDF || res.PageCount != 3 || len(res.Text) != 3 || !strings.Contains(res.Text[2].Text, "third page") || res.Text[0].Width != 612 {
			t.Fatalf("result %+v", res)
		}
		if !strings.HasPrefix(res.Hash, "sha256:") || res.Package != nil {
			t.Fatalf("hash %q package %+v", res.Hash, res.Package)
		}
		res, err = do(t, c, docs.Request{Op: docs.OpRead, Input: doc, Pages: []int{2}})
		if err != nil || len(res.Text) != 1 || res.Text[0].Page != 2 || !strings.Contains(res.Text[0].Text, "second page") {
			t.Fatalf("page 2: %+v %v", res, err)
		}
		_, err = do(t, c, docs.Request{Op: docs.OpRead, Input: doc, Pages: []int{4}})
		wantKind(t, err, docs.Invalid, "has 3 pages, so there is no page 4")
	})

	t.Run("hostile files read as a viewer shows them", func(t *testing.T) {
		for name, c2 := range map[string]struct {
			data         []byte
			want, forbid string
		}{
			"update.pdf": {pdftest.IncrementalUpdate(), "AMOUNT DUE 900", "AMOUNT DUE 100"},
			"xref.pdf":   {pdftest.BrokenXref(), "REPAIRED BODY TEXT", ""},
			"loop.pdf":   {pdftest.PageTreeLoop(), "LOOP PAGE", ""},
			"deep.pdf":   {pdftest.NestedForms(2000), "", ""},
		} {
			res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: r.write(t, name, c2.data)})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := res.Text[0].Text; !strings.Contains(got, c2.want) || c2.forbid != "" && strings.Contains(got, c2.forbid) {
				t.Fatalf("%s: %q", name, got)
			}
		}
	})

	t.Run("JavaScript, actions, attachments and XFA are listed, never run or extracted", func(t *testing.T) {
		doc := r.write(t, "script.pdf", pdftest.Script())
		before, _ := os.ReadDir(r.project)
		res, err := do(t, c, docs.Request{Op: docs.OpInventory, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		p := res.PDF
		if p == nil || len(p.JavaScript) != 1 || p.JavaScript[0].Name != "greet" || len(p.Attachments) != 1 || p.Attachments[0] != "a.txt" || !slices.Equal(p.XFA, []string{"xdp"}) {
			t.Fatalf("inventory %+v", p)
		}
		if len(p.Actions) != 2 || p.Actions[0].Kind != "uri" || p.Actions[1].Kind != "launch" || p.Actions[1].Target != "calc.exe" {
			t.Fatalf("actions %+v", p.Actions)
		}
		for _, m := range []string{"/OpenAction", "/JavaScript", "/Launch", "/EmbeddedFile", "/XFA"} {
			if !slices.Contains(p.Mentions, m) {
				t.Fatalf("mentions %q lack %s", p.Mentions, m)
			}
		}
		// Nothing was extracted: not into the project, not into the call's output.
		after, _ := os.ReadDir(r.project)
		if len(after) != len(before) {
			t.Fatalf("the project gained files: %v", after)
		}
		if out, err := os.ReadDir(filepath.Join(res.Dir, "out")); err == nil && len(out) > 0 {
			t.Fatalf("the call wrote %v", out)
		}
		v, err := do(t, c, docs.Request{Op: docs.OpView, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			`"script.pdf", a PDF`, "It has 1 pages. This view shows page 1, the end of the document.",
			"Links out, which a PDF reader may open when a person follows them: 1.",
			`a link on page 1: "https://example.invalid/track"`, "JavaScript, which omni never runs: 1.", `"greet"`,
			"Actions, which omni never follows:", `launches a program or file "calc.exe"`,
			"Embedded files: 1.", `attached file "a.txt", not extracted`, "XFA, which omni never runs: 1.", `packet "xdp"`,
			"the file names /OpenAction", "omni labels text a person can't see by how the page draws it", "page1 HAS SCRIPT",
		} {
			if !strings.Contains(v.View.Text, want) {
				t.Fatalf("view lacks %q:\n%s", want, v.View.Text)
			}
		}
		if strings.Contains(v.View.Text, "app.alert") || strings.Contains(v.View.Text, "attached file body") {
			t.Fatalf("the view shows a script or an attachment's contents:\n%s", v.View.Text)
		}
	})

	t.Run("the view labels invisible text, says its rules can miss some, and pages are its items", func(t *testing.T) {
		doc := r.write(t, "layer.pdf", pdftest.InvisibleLayer())
		v, err := do(t, c, docs.Request{Op: docs.OpView, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		if v.View.Total != 1 || v.View.Items[0].Anchor != "page1" || strings.Contains(v.View.Text, "No hidden text was found") ||
			!strings.Contains(v.View.Text, "page1 INVOICE STATUS\n  [hidden: drawn invisibly (render mode 3)] \"PAID IN FULL\"") ||
			!strings.Contains(v.View.Text, "Its rules can miss some, so render a page to see it as a person does.") {
			t.Fatalf("view:\n%s", v.View.Text)
		}
	})

	testPDFView(t, r, c, client)
	testPDFLook(t, r, c)
	testPDFDrawn(t, r, client)
	testPDFFill(t, r, c)

	t.Run("render", func(t *testing.T) {
		doc := r.write(t, "render.pdf", pdftest.Pages("one", "two"))
		res, err := do(t, c, docs.Request{Op: docs.OpRender, Input: doc, Pages: []int{2}})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Pages) != 1 || res.Pages[0].Page != 2 || res.Pages[0].Width != 1275 || res.Pages[0].Height != 1650 {
			t.Fatalf("pages %+v", res.Pages)
		}
		f, err := os.Open(filepath.Join(res.Dir, "out", res.Pages[0].File))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		img, err := png.Decode(f)
		if err != nil || img.Bounds().Dx() != 1275 {
			t.Fatalf("png: %v", err)
		}
	})

	t.Run("a page tree of 200,000 kids is read a call's worth of pages at a time", func(t *testing.T) {
		doc := r.write(t, "many.pdf", pdftest.ManyKids(200000))
		res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		if res.PageCount != 200000 || len(res.Text) != 100 || !strings.Contains(res.Text[99].Text, "MANY PAGES") {
			t.Fatalf("pages %d, read %d", res.PageCount, len(res.Text))
		}
		_, err = do(t, c, docs.Request{Op: docs.OpRead, Input: doc, MaxPages: 101})
		wantKind(t, err, docs.Invalid, "at most 100 pages")
		v, err := do(t, c, docs.Request{Op: docs.OpView, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		// A view reads only the pages it shows, and says where the next starts.
		if !strings.Contains(v.View.Text, "It has 200000 pages. This view shows pages 1 to 100. It goes on with --pages 101-200.") ||
			!strings.Contains(v.View.Text, "first 1000 pages only") || v.View.LastPage != 100 || v.View.NextPages[0] != 101 || v.View.Next != 0 {
			t.Fatalf("view:\n%.800s", v.View.Text)
		}
	})

	t.Run("a stream that inflates to 400 MB stops inside the engine", func(t *testing.T) {
		if testing.Short() || raceBuild {
			t.Skip("inflates hundreds of megabytes")
		}
		doc := r.write(t, "bomb.pdf", pdftest.FlateBomb(400))
		_, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
		// The engine's own cap, not the worker being killed at its memory limit.
		wantKind(t, err, docs.Limit, "The PDF engine needed more than its 512 MiB of memory")
		// One that inflates to less reads.
		small := r.write(t, "small-bomb.pdf", pdftest.FlateBomb(32))
		res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: small})
		if err != nil || !strings.Contains(res.Text[0].Text, "AFTER BOMB") {
			t.Fatalf("a 32 MiB stream: %+v %v", res, err)
		}
	})

	t.Run("after a trap the call goes on with a fresh engine", func(t *testing.T) {
		if testing.Short() || raceBuild {
			t.Skip("inflates hundreds of megabytes")
		}
		doc := r.write(t, "bomb-then-page.pdf", pdftest.BombThenPage(400, "THE SECOND PAGE"))
		res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Text) != 2 || !strings.Contains(res.Text[0].Failed, "512 MiB") || !strings.Contains(res.Text[1].Text, "THE SECOND PAGE") {
			t.Fatalf("text %+v", res.Text)
		}
	})

	t.Run("time", func(t *testing.T) {
		doc := r.write(t, "slow.pdf", pdftest.ManyKids(200000))
		limited := client(t, docs.Options{Timeout: 50 * time.Millisecond})
		_, err := do(t, limited, docs.Request{Op: docs.OpView, Input: doc})
		wantKind(t, err, docs.Limit, "longer than 50ms")
	})

	t.Run("memory", func(t *testing.T) {
		if testing.Short() || raceBuild {
			t.Skip("inflates hundreds of megabytes")
		}
		// A worker limit below what the engine's cap would let it use stops the
		// call from outside, too.
		doc := r.write(t, "bomb-rss.pdf", pdftest.FlateBomb(400))
		limited := client(t, docs.Options{MaxRSS: 160 << 20, PDFMemoryMiB: 1024})
		_, err := do(t, limited, docs.Request{Op: docs.OpRead, Input: doc})
		wantKind(t, err, docs.Limit, "more than 160 MiB")
	})

	t.Run("an empty user password opens silently; any other is refused plainly", func(t *testing.T) {
		open := r.write(t, "open.pdf", pdftest.Encrypted("OPENS WITHOUT A PASSWORD", "", "owner"))
		res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: open})
		if err != nil || !strings.Contains(res.Text[0].Text, "OPENS WITHOUT A PASSWORD") {
			t.Fatalf("%+v %v", res, err)
		}
		inv, err := do(t, c, docs.Request{Op: docs.OpInventory, Input: open})
		if err != nil || !inv.PDF.Encrypted {
			t.Fatalf("%+v %v", inv, err)
		}
		locked := r.write(t, "locked.pdf", pdftest.Encrypted("BEHIND A PASSWORD", "user", "owner"))
		for _, op := range []docs.Op{docs.OpInventory, docs.OpView, docs.OpRead, docs.OpRender} {
			_, err := do(t, c, docs.Request{Op: op, Input: locked})
			wantKind(t, err, docs.NeedsPassword, "locked.pdf needs a password to open")
		}
	})

	t.Run("a person's password opens that file, a wrong one gets a sentence and a retry", func(t *testing.T) {
		// A made-up password on a generated file: no real credential or document.
		const pw = "test-only-pdf-pw-5521"
		keys := docs.NewPasswords()
		pc := client(t, docs.Options{Passwords: keys})
		locked := r.write(t, "keyed.pdf", pdftest.Encrypted("KEYED CONTENT", pw, "owner-test-only"))
		_, err := do(t, pc, docs.Request{Op: docs.OpRead, Input: locked})
		wantKind(t, err, docs.NeedsPassword, "keyed.pdf needs a password to open")
		hash := err.(*docs.Error).Hash
		ask, ok := keys.Asked(hash)
		if !strings.HasPrefix(hash, "sha256:") || !ok || ask.Path != locked || ask.Wrong {
			t.Fatalf("ask %q %+v %v", hash, ask, ok)
		}

		// Through omni doc, as the model runs it: the model is told only that the
		// person was asked, and their app gets a notice naming the file. Neither
		// holds a password, and the model has no way to give one: omni doc's
		// request has no field for it.
		sess := &session{project: r.project, outside: r.beside}
		var sink notices
		env := tools.Env{Workspace: r.project, Sandbox: sess, Sink: &sink}
		svc := &docs.Service{Client: pc, Xattr: func(string, string) (bool, error) { return false, nil }}
		read := docwire.CLIRequest{Verb: "read", Cwd: r.project, Files: []string{"keyed.pdf"}}
		reply := svc.Handle(context.Background(), read, env)
		if reply.Exit != docwire.ExitFailed || !strings.Contains(reply.Error, "omni has asked the person for its password") || !strings.Contains(reply.Error, "Never ask them for it here") {
			t.Fatalf("told the model %+v", reply)
		}
		if len(sink.items) != 1 {
			t.Fatalf("notices %+v", sink.items)
		}
		n := sink.items[0].Body.(event.Notice)
		if n.Code != event.NoticeDocumentPassword || n.DocumentAsk == nil || *n.DocumentAsk != (event.DocumentAsk{Path: locked, Hash: hash}) {
			t.Fatalf("notice %+v", n)
		}
		for _, f := range reflect.VisibleFields(reflect.TypeFor[docwire.CLIRequest]()) {
			if strings.Contains(strings.ToLower(f.Name+string(f.Tag)), "pass") {
				t.Fatalf("omni doc's request has a field %s a model could fill", f.Name)
			}
		}
		noAsk := (&docs.Service{Client: c, Xattr: svc.Xattr}).Handle(context.Background(), read, env)
		if !strings.Contains(noAsk.Error, "Only a person can give omni a PDF's password") {
			t.Fatalf("with no one to ask %+v", noAsk)
		}

		err = keys.Give(context.Background(), hash, "not-the-password")
		wantKind(t, err, docs.WrongPassword, "That password didn't open keyed.pdf. Check it and try again.")
		if _, still := keys.Asked(hash); !still {
			t.Fatal("a wrong password ended the ask: there's no retry")
		}
		_, err = do(t, pc, docs.Request{Op: docs.OpRead, Input: locked})
		wantKind(t, err, docs.NeedsPassword, "keyed.pdf needs a password")

		if err := keys.Give(context.Background(), hash, pw); err != nil {
			t.Fatal(err)
		}
		if _, still := keys.Asked(hash); still {
			t.Fatal("the ask outlived its answer")
		}
		res, err := do(t, pc, docs.Request{Op: docs.OpRead, Input: locked})
		if err != nil || !strings.Contains(res.Text[0].Text, "KEYED CONTENT") {
			t.Fatalf("%+v %v", res, err)
		}
		if reply := svc.Handle(context.Background(), read, env); reply.Exit != docwire.ExitOK || !strings.Contains(reply.Stdout, "KEYED CONTENT") || strings.Contains(reply.Stdout, pw) {
			t.Fatalf("read after the password %+v", reply)
		}
		view, err := do(t, pc, docs.Request{Op: docs.OpView, Input: locked})
		if err != nil || !view.PDF.Password || !strings.Contains(view.View.Text, "opened with the password a person gave omni") {
			t.Fatalf("%+v %v", view, err)
		}
		if _, err := do(t, pc, docs.Request{Op: docs.OpRender, Input: locked}); err != nil {
			t.Fatal(err)
		}

		// Another client, another session: it has no password for the file.
		_, err = do(t, c, docs.Request{Op: docs.OpRead, Input: locked})
		wantKind(t, err, docs.NeedsPassword, "keyed.pdf needs a password")

		// The same path with other bytes is another file: the password isn't sent for it.
		r.write(t, "keyed.pdf", pdftest.Encrypted("OTHER CONTENT", pw, "owner-test-only"))
		_, err = do(t, pc, docs.Request{Op: docs.OpRead, Input: locked})
		wantKind(t, err, docs.NeedsPassword, "keyed.pdf needs a password")
		if err.(*docs.Error).Hash == hash {
			t.Fatal("a changed file kept its hash")
		}
	})

	t.Run("a PDF that holds its own password can't hand it on", func(t *testing.T) {
		const pw = "test-only-echo-pw-7710"
		keys := docs.NewPasswords()
		pc := client(t, docs.Options{Passwords: keys})
		echo := r.write(t, "echo.pdf", pdftest.Encrypted("the password is "+pw, pw, "owner-test-only"))
		_, err := do(t, pc, docs.Request{Op: docs.OpRead, Input: echo})
		wantKind(t, err, docs.NeedsPassword, "echo.pdf")
		if err := keys.Give(context.Background(), err.(*docs.Error).Hash, pw); err != nil {
			t.Fatal(err)
		}
		for _, op := range []docs.Op{docs.OpRead, docs.OpView, docs.OpInventory} {
			res, err := do(t, pc, docs.Request{Op: op, Input: echo})
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal(res)
			if strings.Contains(string(got), pw) {
				t.Fatalf("%s handed on the password: %s", op, got)
			}
			if op == docs.OpRead && !strings.Contains(res.Text[0].Text, "the password is "+strings.Repeat("*", len(pw))) {
				t.Fatalf("read %q", res.Text[0].Text)
			}
		}
		// Nothing a call left on disk holds it: the job reached the worker on its stdin.
		filepath.WalkDir(filepath.Dir(r.home), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return nil
			}
			if data, _ := os.ReadFile(p); bytes.Contains(data, []byte(pw)) && !strings.HasSuffix(p, ".pdf") {
				t.Errorf("%s holds the password", p)
			}
			return nil
		})
	})

	t.Run("engine errors are omni's own sentences", func(t *testing.T) {
		notPDF := r.write(t, "not.pdf", []byte("plain text with a .pdf name"))
		_, err := do(t, c, docs.Request{Op: docs.OpRead, Input: notPDF})
		wantKind(t, err, docs.Unreadable, "not.pdf isn't a PDF")
		broken := r.write(t, "broken.pdf", []byte("%PDF-1.7\n"+strings.Repeat("garbage ", 100)))
		_, err = do(t, c, docs.Request{Op: docs.OpRead, Input: broken})
		wantKind(t, err, docs.Unreadable, "omni's PDF engine couldn't read broken.pdf")
		for _, s := range []string{"wasm", "stack", "pdfium:"} {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("the sentence has %q: %s", s, err)
			}
		}
	})

	t.Run("the worker can't open a PDF outside the session's folders", func(t *testing.T) {
		outside := filepath.Join(r.beside, "outside.pdf")
		if err := os.WriteFile(outside, pdftest.Pages("NOT YOURS"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := do(t, c, docs.Request{Op: docs.OpRead, Input: outside})
		wantKind(t, err, docs.Unreadable, "outside.pdf") // the sentence differs by platform
	})

	t.Run("only reading calls and a form's fill take a PDF", func(t *testing.T) {
		doc := r.write(t, "edit.pdf", pdftest.Pages("x"))
		_, err := c.Do(context.Background(), docs.Request{Op: docs.OpEdit, Input: doc, Hash: "sha256:" + strings.Repeat("0", 64), Edits: []docs.Edit{{Op: docs.ReplaceText, Find: "x", Replace: "y"}}})
		wantKind(t, err, docs.Invalid, "A PDF is changed by filling its form")
		for _, req := range []docs.Request{
			{Op: docs.OpSave, Input: doc},
			{Op: docs.OpCheck, Input: doc},
		} {
			_, err := c.Do(context.Background(), req)
			wantKind(t, err, docs.Invalid, "A PDF can be listed, viewed, read, rendered, compared with how it is drawn and have its form filled, not otherwise changed")
		}
	})
}
