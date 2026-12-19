package docs_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/docs/pdfium/pdftest"
)

// TestFormFixturesAreCurrent keeps the hand-made form PDFs under testdata/forms
// the ones pdftest writes. OMNI_WRITE_FIXTURES=1 writes them again.
func TestFormFixturesAreCurrent(t *testing.T) {
	for name, want := range map[string][]byte{
		"membership-form.pdf": pdftest.Membership(),
		"flat-page.pdf":       pdftest.Page(pdftest.Line("LIBRARY MEMBERSHIP", 740)+pdftest.Line("Full name: ________________", 690)+pdftest.Line("Email: ________________", 660), ""),
	} {
		path := filepath.Join("testdata", "forms", name)
		if os.Getenv("OMNI_WRITE_FIXTURES") == "1" {
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s is out of date: run OMNI_WRITE_FIXTURES=1 go test ./internal/docs -run TestFormFixturesAreCurrent", path)
		}
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "forms", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// testPDFFill is omni doc edit on a PDF form: fields listed, text, check box,
// radio, drop-down and list box filled into a new copy, the original never
// touched, and the plain refusals for what can't be filled.
func testPDFFill(t *testing.T, r *rig, c *docs.Client) {
	s := &session{project: r.project}
	svc := &docs.Service{Client: c, Renders: filepath.Join(r.project, ".renders"), Xattr: func(string, string) (bool, error) { return false, nil }}
	hashOf := func(t *testing.T, path string) string {
		t.Helper()
		res, err := do(t, c, docs.Request{Op: docs.OpView, Input: path})
		if err != nil {
			t.Fatal(err)
		}
		return res.Hash
	}
	fill := func(file, out, hash string, fields map[string]any) docwire.CLIReply {
		edit, _ := json.Marshal(map[string]any{"op": "fill", "fields": fields})
		return call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{file}, Out: out, Hash: hash, Edits: []json.RawMessage{edit}})
	}
	values := func(t *testing.T, path string) map[string]docs.PDFField {
		t.Helper()
		res, err := do(t, c, docs.Request{Op: docs.OpView, Input: path})
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]docs.PDFField{}
		for _, f := range res.PDF.Fields {
			m[f.Name] = f
		}
		return m
	}

	t.Run("a form's fields are listed with the choices of those that have them", func(t *testing.T) {
		form := r.write(t, "fields.pdf", fixture(t, "membership-form.pdf"))
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{form}})
		if reply.Exit != docwire.ExitOK {
			t.Fatalf("%+v", reply)
		}
		for _, want := range []string{`"Full name", text, page 1: ""`, `"Branch", combo box, page 1: "", choices "Central", "Eastside", "Harbour"`,
			`"Plan", radio button, page 1: "off", choices "Basic", "Family"`, `"Interests", list box, page 1: "", choices "Fiction", "History", "Gardening"`,
			`"Office use", text, read-only, page 1: "card 0042"`} {
			if !strings.Contains(reply.Stdout, want) {
				t.Fatalf("no %q in:\n%s", want, reply.Stdout)
			}
		}
	})

	t.Run("every kind of field is filled into a new copy, and the original is never changed", func(t *testing.T) {
		original := fixture(t, "membership-form.pdf")
		form := r.write(t, "member.pdf", original)
		reply := fill(form, "member filled.pdf", hashOf(t, form), map[string]any{
			"Full name": "Maren Holloway", "Email": "maren@example.org", "Address": "1 Mill Lane\nBristol",
			"Newsletter": true, "Plan": "family", "Branch": "Eastside", "Interests": "History",
		})
		if reply.Exit != docwire.ExitOK || !strings.Contains(reply.Stdout, "a new copy of the form with 7 fields filled in. The original is untouched.") {
			t.Fatalf("%+v", reply)
		}
		if got, _ := os.ReadFile(form); !bytes.Equal(got, original) {
			t.Fatal("the original form changed")
		}
		copyPath := filepath.Join(r.project, "member filled.pdf")
		v := values(t, copyPath)
		for name, want := range map[string]string{"Full name": "Maren Holloway", "Email": "maren@example.org", "Address": "1 Mill Lane\nBristol", "Branch": "Eastside", "Interests": "History", "Plan": "Family", "Office use": "card 0042"} {
			if got := strings.ReplaceAll(strings.ReplaceAll(v[name].Value, "\r\n", "\n"), "\r", "\n"); got != want {
				t.Errorf("%s holds %q, want %q", name, got, want)
			}
		}
		if !v["Newsletter"].Checked || !v["Plan"].Checked {
			t.Errorf("newsletter %+v, plan %+v", v["Newsletter"], v["Plan"])
		}
		// It is a PDF a reader draws: it renders.
		if _, err := do(t, c, docs.Request{Op: docs.OpRender, Input: copyPath, Pages: []int{1}}); err != nil {
			t.Fatal(err)
		}
		// And its own hash goes on: the copy can be filled again, in a third file.
		again := fill(copyPath, "member again.pdf", hashOf(t, copyPath), map[string]any{"Newsletter": false, "Email": "m@example.org"})
		if again.Exit != docwire.ExitOK {
			t.Fatalf("%+v", again)
		}
		v = values(t, filepath.Join(r.project, "member again.pdf"))
		if v["Newsletter"].Checked || v["Email"].Value != "m@example.org" || v["Full name"].Value != "Maren Holloway" {
			t.Fatalf("%+v", v)
		}
	})

	t.Run("a check box takes yes or no in words", func(t *testing.T) {
		form := r.write(t, "words.pdf", fixture(t, "membership-form.pdf"))
		if reply := fill(form, "words filled.pdf", hashOf(t, form), map[string]any{"Newsletter": "Yes"}); reply.Exit != docwire.ExitOK {
			t.Fatalf("%+v", reply)
		}
		if !values(t, filepath.Join(r.project, "words filled.pdf"))["Newsletter"].Checked {
			t.Fatal("not ticked")
		}
	})

	t.Run("nothing is written unless every field can be filled, and each problem is named", func(t *testing.T) {
		form := r.write(t, "problems.pdf", fixture(t, "membership-form.pdf"))
		reply := fill(form, "problems out.pdf", hashOf(t, form), map[string]any{
			"Full name": "Maren", "Fullname": "typo", "Branch": "Westside", "Plan": "Gold", "Office use": "x", "Staff note": "x", "Email": true, "Newsletter": "maybe",
		})
		if reply.Exit == docwire.ExitOK {
			t.Fatalf("%+v", reply)
		}
		for _, want := range []string{"Nothing was filled in problems.pdf, and no file was written",
			`"Fullname": there is no field with this name`, `"Branch": it has no such choice (its choices are "Central", "Eastside", "Harbour")`,
			`"Plan": it has no such choice (its choices are "Basic", "Family")`, `"Office use": it is read-only`, `"Staff note": it is hidden`,
			`"Email": it isn't a check box`, `"Newsletter": it is a check box: it takes true or false`, `The fields it has to fill are: "Full name" (text)`} {
			if !strings.Contains(reply.Error, want) {
				t.Errorf("no %q in:\n%s", want, reply.Error)
			}
		}
		if strings.Contains(reply.Error, `"Office use" (text)`) || strings.Contains(reply.Error, `"Staff note" (text)`) {
			t.Errorf("a field that can't be filled is offered:\n%s", reply.Error)
		}
		if _, err := os.Stat(filepath.Join(r.project, "problems out.pdf")); err == nil {
			t.Fatal("a file was written")
		}
	})

	t.Run("a form is never filled over itself, over another file or from a changed view", func(t *testing.T) {
		original := fixture(t, "membership-form.pdf")
		form := r.write(t, "guard.pdf", original)
		hash := hashOf(t, form)
		for name, tc := range map[string]struct {
			out, hash, want string
		}{
			"no --out":       {"", hash, "filled into a new file, never over the one it came from"},
			"itself":         {"guard.pdf", hash, "--out is the form itself"},
			"itself by path": {"./guard.pdf", hash, "--out is the form itself"},
			"not a PDF":      {"guard.docx", hash, "--out must be a PDF file"},
			"stale hash":     {"guard out.pdf", "sha256:" + strings.Repeat("0", 64), "has changed since the view"},
		} {
			reply := fill(form, tc.out, tc.hash, map[string]any{"Email": "x"})
			if reply.Exit == docwire.ExitOK || !strings.Contains(reply.Error, tc.want) {
				t.Errorf("%s: %+v", name, reply)
			}
		}
		if got, _ := os.ReadFile(form); !bytes.Equal(got, original) {
			t.Fatal("the original form changed")
		}
		// An existing file is kept unless --replace says otherwise, and the form is not it.
		r.write(t, "taken.pdf", pdftest.Pages("kept"))
		if reply := fill(form, "taken.pdf", hash, map[string]any{"Email": "x"}); reply.Exit == docwire.ExitOK || !strings.Contains(reply.Error, "is already there") {
			t.Fatalf("%+v", reply)
		}
	})

	t.Run("a page with no form fields is refused in plain words with what to do instead", func(t *testing.T) {
		flat := r.write(t, "flat.pdf", fixture(t, "flat-page.pdf"))
		reply := fill(flat, "flat filled.pdf", hashOf(t, flat), map[string]any{"Full name": "Maren"})
		if reply.Exit == docwire.ExitOK {
			t.Fatalf("%+v", reply)
		}
		for _, want := range []string{"has no form fields to fill: it is a flat page or a scan", "omni can't fill it in", "Preview", "tell the person plainly"} {
			if !strings.Contains(reply.Error, want) {
				t.Errorf("no %q in: %s", want, reply.Error)
			}
		}
		if strings.Contains(reply.Error, "AcroForm") {
			t.Errorf("jargon: %s", reply.Error)
		}
	})

	t.Run("a signed form, a protected one and an older kind of form are refused, and nothing is written", func(t *testing.T) {
		for name, tc := range map[string]struct {
			data []byte
			want string
		}{
			"signed.pdf":   {pdftest.Signed("SIGNED TERMS", 0), "has been signed"},
			"locked.pdf":   {pdftest.Encrypted("LOCKED", "", "owner"), "protected"},
			"xfa-form.pdf": {pdftest.Script(), "older kind of form"},
			"nofields.pdf": {pdftest.Pages("one"), "no form fields"},
		} {
			path := r.write(t, name, tc.data)
			out := strings.TrimSuffix(name, ".pdf") + " out.pdf"
			reply := fill(path, out, hashOf(t, path), map[string]any{"a": "b"})
			if reply.Exit == docwire.ExitOK || !strings.Contains(reply.Error, tc.want) {
				t.Errorf("%s: %+v", name, reply)
			}
			if _, err := os.Stat(filepath.Join(r.project, out)); err == nil {
				t.Errorf("%s: a file was written", name)
			}
		}
	})

	t.Run("an edit that isn't a fill says what a PDF takes", func(t *testing.T) {
		form := r.write(t, "shape.pdf", fixture(t, "membership-form.pdf"))
		hash := hashOf(t, form)
		for name, tc := range map[string]struct {
			edit, want string
		}{
			"replace":   {`{"op":"replace_text","find":"a","replace":"b"}`, `there is no "replace_text" edit of a PDF`},
			"no fields": {`{"op":"fill"}`, `a fill needs "fields"`},
			"null":      {`{"op":"fill","fields":{"Email":null}}`, `needs text, or true or false`},
			"extra key": {`{"op":"fill","fields":{"Email":"x"},"page":2}`, `a fill takes "op" and "fields"`},
			"empty":     {`{"op":"fill","fields":{}}`, `at least one field`},
		} {
			reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{form}, Out: "shape out.pdf", Hash: hash, Edits: []json.RawMessage{json.RawMessage(tc.edit)}})
			if reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, tc.want) {
				t.Errorf("%s: %+v", name, reply)
			}
		}
	})

	t.Run("omni doc edit is parsed for a PDF as for any document", func(t *testing.T) {
		a, err := docwire.ParseArgs([]string{"edit", "form.pdf", "--hash", "sha256:00", "--out", "filled.pdf", "--edit", `{"op":"fill","fields":{"Name":"Maren"}}`})
		if err != nil || a.Req.Verb != "edit" || a.Req.Out != "filled.pdf" {
			t.Fatalf("%v %+v", err, a)
		}
	})

}
