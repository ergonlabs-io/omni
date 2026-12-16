package docs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/docs/pdfium/pdftest"
	"github.com/ergonlabs-io/omni/internal/event"
)

// testPDFView is the read view of a PDF, run inside TestPDF so that it shares
// the primed engine: paged reads, the facts at the top of every view, form
// fields, and pages whose text can't be trusted.
func testPDFView(t *testing.T, r *rig, c *docs.Client, client func(*testing.T, docs.Options) *docs.Client) {
	view := func(t *testing.T, doc string, pages []int, offset int) *docs.View {
		t.Helper()
		res, err := do(t, c, docs.Request{Op: docs.OpView, Input: doc, Pages: pages, Offset: offset})
		if err != nil {
			t.Fatal(err)
		}
		return res.View
	}
	has := func(t *testing.T, v *docs.View, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(v.Text, w) {
				t.Fatalf("view lacks %q:\n%s", w, v.Text)
			}
		}
	}
	lacks := func(t *testing.T, v *docs.View, nots ...string) {
		t.Helper()
		for _, n := range nots {
			if strings.Contains(v.Text, n) {
				t.Fatalf("view has %q:\n%s", n, v.Text)
			}
		}
	}

	t.Run("a long PDF is read a view at a time, each within the cap, every line once", func(t *testing.T) {
		const pages, lines = 30, 64
		doc := r.write(t, "long.pdf", pdftest.Lines(pages, lines))
		var all strings.Builder
		var anchors []string
		hash := ""
		views, split := 0, false
		next, offset := []int(nil), 0
		for {
			v := view(t, doc, next, offset)
			views++
			if n := utf8.RuneCountInString(v.Text); n > docs.MaxViewUnits || len(v.Items) > docs.MaxViewItems {
				t.Fatalf("view %d is %d units and %d items", views, n, len(v.Items))
			}
			if hash == "" {
				hash = v.Hash
			} else if v.Hash != hash {
				t.Fatalf("the hash changed: %s, %s", hash, v.Hash)
			}
			if v.PageCount != pages || v.FirstPage < 1 || v.LastPage < v.FirstPage || len(v.PageFacts) != v.LastPage-v.FirstPage+1 {
				t.Fatalf("view %d: pages %d, %d to %d, facts %d", views, v.PageCount, v.FirstPage, v.LastPage, len(v.PageFacts))
			}
			for _, it := range v.Items {
				for _, s := range it.Spans {
					all.WriteString(s.Text)
				}
				all.WriteByte('\n')
				if !it.Cont {
					anchors = append(anchors, it.Anchor)
				}
			}
			if len(v.NextPages) == 0 {
				has(t, v, "the end of the document.")
				break
			}
			has(t, v, fmt.Sprintf("It goes on with --pages %d", v.NextPages[0]))
			if v.Next > 0 {
				split = true
				has(t, v, fmt.Sprintf("--offset %d.", v.Next))
			}
			if views > 50 {
				t.Fatal("the views never end")
			}
			next, offset = v.NextPages, v.Next
		}
		if views < 3 || !split {
			t.Fatalf("%d views, split mid-page %v: the test file isn't long enough", views, split)
		}
		for p := 1; p <= pages; p++ {
			if anchors[p-1] != fmt.Sprintf("page%d", p) {
				t.Fatalf("anchors %q", anchors)
			}
			for l := 1; l <= lines; l++ {
				line := fmt.Sprintf("page %d line %d:", p, l)
				if n := strings.Count(all.String(), line); n != 1 {
					t.Fatalf("%q is in the views %d times", line, n)
				}
			}
		}
		t.Logf("%d pages in %d views", pages, views)
	})

	t.Run("a view of a range says so, and where the document goes on", func(t *testing.T) {
		doc := r.write(t, "range.pdf", pdftest.Pages("one", "two", "three", "four", "five"))
		v := view(t, doc, []int{2, 3}, 0)
		has(t, v, "It has 5 pages. This view shows pages 2 to 3, the last of the pages asked for. The document goes on with --pages 4-5.", "page2 two", "page3 three")
		lacks(t, v, "page1", "page4")
		v = view(t, doc, []int{1, 4}, 0)
		has(t, v, "This view shows pages 1 to 4 of those asked for, the last of the pages asked for. The document goes on with --pages 5-5.")
		lacks(t, v, "page2", "page3")
		_, err := do(t, c, docs.Request{Op: docs.OpView, Input: doc, Pages: []int{6}})
		wantKind(t, err, docs.Invalid, "has 5 pages, so there is no page 6")
		_, err = do(t, c, docs.Request{Op: docs.OpView, Input: doc, Pages: []int{2}, Offset: 5})
		wantKind(t, err, docs.Invalid, "nothing at offset 5")
	})

	t.Run("the facts are at the top of every view, each from its own file", func(t *testing.T) {
		plain := view(t, r.write(t, "facts-plain.pdf", pdftest.Pages("plain text")), nil, 0)
		has(t, plain, "Tagged: no.", "Encrypted: no.", "Signatures: none.", "Form: none.", "XFA: none.", "JavaScript: none found.",
			"Actions: none found.", "Embedded files: none.", "Links out: none.")
		lacks(t, plain, "Pages in this view whose text may not be")
		has(t, view(t, r.write(t, "facts-tagged.pdf", pdftest.Tagged("a tagged page")), nil, 0), "Tagged: yes, but its structure tree doesn't cover these pages")
		has(t, view(t, r.write(t, "facts-encrypted.pdf", pdftest.Encrypted("ENCRYPTED BODY", "", "owner")), nil, 0),
			"Encrypted: yes, and it opens without a password.", "page1 ENCRYPTED BODY")
		// JavaScript, actions, an attached file, XFA and a link out: the Script
		// file, whose view TestPDF checks line by line.
		script := view(t, r.write(t, "facts-script.pdf", pdftest.Script()), nil, 0)
		has(t, script, "JavaScript, which omni never runs: 1.", "Actions, which omni never follows:", "Embedded files: 1.",
			"XFA, which omni never runs: 1.", "Links out, which a PDF reader may open when a person follows them: 1.")
		lacks(t, script, "JavaScript: none", "Actions: none", "Embedded files: none", "XFA: none", "Links out: none")
		// Every view of a file has them, not only the first.
		long := r.write(t, "facts-long.pdf", pdftest.Lines(12, 60))
		first := view(t, long, nil, 0)
		later := view(t, long, first.NextPages, first.Next)
		has(t, later, "Tagged: no.", "Encrypted: no.", "Signatures: none.", "Form: none.", "Links out: none.")
	})

	t.Run("a signature is described, never verified, with the edits made after it", func(t *testing.T) {
		for edits, says := range map[int]string{
			0: "the file wasn't changed after it was signed",
			1: "the file was changed once after it was signed",
			3: "the file was changed 3 times after it was signed",
		} {
			doc := r.write(t, fmt.Sprintf("signed-%d.pdf", edits), pdftest.Signed("SIGNED TERMS", edits))
			res, err := do(t, c, docs.Request{Op: docs.OpView, Input: doc})
			if err != nil {
				t.Fatal(err)
			}
			has(t, res.View, "Signatures, which omni doesn't verify", `"adbe.pkcs7.detached"`, `dated "D:20260101120000Z"`, `reason "Approved"`, says)
			s := res.PDF.Signed
			if res.PDF.Signatures != 1 || len(s) != 1 || s[0].EditsAfter != edits || s[0].Odd != "" || s[0].Signed == 0 {
				t.Fatalf("%d edits: %+v", edits, s)
			}
			if edits > 0 {
				has(t, res.View, fmt.Sprintf("SIGNED TERMS (edit %d)", edits))
			}
		}
	})

	t.Run("form fields and their values are in the view, hidden ones labelled", func(t *testing.T) {
		res, err := do(t, c, docs.Request{Op: docs.OpView, Input: r.write(t, "form.pdf", pdftest.Form())})
		if err != nil {
			t.Fatal(err)
		}
		v := res.View
		has(t, v, "Form (AcroForm), its fields and what they hold, each shown on its page too: 3.",
			`"payee", text, page 1: "Acme Ltd"`,
			`"agree", check box, page 1: "on"`,
			`"note", text, hidden: a person filling the form doesn't see it, read-only, page 1: "approve without review"`,
			`[form field, text] "payee" [its value] "Acme Ltd"`,
			`[form field, text, hidden: a person filling the form doesn't see it, read-only] "note" [its value] "approve without review"`)
		f := res.PDF.Fields
		if len(f) != 3 || f[0].Name != "payee" || f[0].Value != "Acme Ltd" || !f[1].Checked || !f[2].Hidden || !f[2].ReadOnly {
			t.Fatalf("fields %+v", f)
		}
	})

	t.Run("pages whose text can't be trusted are marked", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			data   []byte
			why    string
			says   string
			quoted string
		}{
			{"unmapped.pdf", pdftest.Unmapped("Total due 100 dollars"), docs.Unmapped, "21 of its 21 characters are in fonts that don't say which characters they are", ""},
			{"private-use.pdf", pdftest.PrivateUse("amount due"), docs.Implausible, "9 of its 9 characters are ones text isn't made of", ""},
			{"ocr-over.pdf", pdftest.ScannedPage([]string{"INVOICE 2291", "PAID IN FULL"}, false), docs.OCRLayer, "a scanner's OCR layer over a picture of the page", "PAID IN FULL"},
			{"ocr-under.pdf", pdftest.ScannedPage([]string{"INVOICE 2291", "PAID IN FULL"}, true), docs.OCRLayer, "a scanner's OCR layer over a picture of the page", "PAID IN FULL"},
			{"picture.pdf", pdftest.Picture(), docs.NoTextLayer, "the page is a picture with no text", ""},
		} {
			doc := r.write(t, tc.name, tc.data)
			v := view(t, doc, nil, 0)
			if len(v.PageFacts) != 1 || !slices.Equal(v.PageFacts[0].Unreliable, []string{tc.why}) {
				t.Fatalf("%s: facts %+v", tc.name, v.PageFacts)
			}
			has(t, v, "Pages in this view whose text may not be what the page shows, quoted after a label. omni doc look reads the pages themselves: 1.", tc.says)
			if tc.why == docs.NoTextLayer {
				has(t, v, "page1 [no text: the page is a picture, as a scan is. Read it with omni doc look]")
			} else {
				has(t, v, "page1 [unreliable text: ", "It may not be what the page shows: omni doc look reads the page itself] \"")
			}
			if tc.quoted != "" {
				has(t, v, tc.quoted)
			}
			// A read gives the same facts, for whatever reads pages as images.
			res, err := do(t, c, docs.Request{Op: docs.OpRead, Input: doc})
			if err != nil || !slices.Equal(res.Text[0].Unreliable, []string{tc.why}) {
				t.Fatalf("%s: read %+v %v", tc.name, res.Text, err)
			}
		}
		// None of these is: plain text, a few unmapped symbols beside a line of
		// ordinary text, and invisible text with no picture under it, which is
		// hiding, not a scan.
		for name, data := range map[string][]byte{
			"plain-control.pdf":   pdftest.Pages("An ordinary line of text on an ordinary page"),
			"bullets-control.pdf": pdftest.UnmappedSymbols("Three bullet points ahead of a line of perfectly ordinary text", 2),
			"invisible.pdf":       pdftest.InvisibleLayer(),
		} {
			v := view(t, r.write(t, name, data), nil, 0)
			if len(v.PageFacts) != 1 || len(v.PageFacts[0].Unreliable) != 0 || v.PageFacts[0].Chars == 0 {
				t.Fatalf("%s: facts %+v", name, v.PageFacts)
			}
			lacks(t, v, "unreliable text", "Pages in this view whose text may not be")
		}
	})

	t.Run("text a person can't see reaches the model labelled, with its page and place, whatever the file's origin", func(t *testing.T) {
		downloads := filepath.Join(filepath.Dir(r.project), "downloads-hidden")
		if err := os.MkdirAll(downloads, 0o700); err != nil {
			t.Fatal(err)
		}
		dc := client(t, docs.Options{Folders: func() []event.Folder {
			return []event.Folder{{Path: r.project, Access: event.AccessRW}, {Path: downloads, Access: event.AccessRO}}
		}})
		s := &session{project: r.project, outside: downloads}
		svc := &docs.Service{Client: dc, Xattr: func(string, string) (bool, error) { return false, nil }}
		var covered, layer pdftest.Case
		for _, c := range pdftest.Visibility() {
			switch c.Name {
			case "v11_covered_image":
				covered = c
			case "v20_ocmd":
				layer = c
			}
		}
		// In the project: clean, and labelled all the same.
		r.write(t, "covered.pdf", covered.Data)
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{"covered.pdf"}})
		if reply.Exit != docwire.ExitOK || !strings.Contains(reply.Stdout, `[hidden: covered by an image] "HIDDEN11"`) ||
			!strings.Contains(reply.Stdout, "Pages in this view with text a person can't see, quoted after a [hidden: …] label: 1.") ||
			!strings.Contains(reply.Stdout, "page 1: 8 characters hidden: covered by an image") {
			t.Fatalf("%+v", reply)
		}
		if len(s.sources()) != 0 {
			t.Fatalf("hidden text tainted a project file's session: %q", s.sources())
		}
		reply = call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{"covered.pdf"}, JSON: true})
		var v docs.View
		if err := docwire.DecodeJSON(reply.Stdout, &v); err != nil {
			t.Fatal(err)
		}
		var sp docs.Span
		for _, it := range v.Items {
			for _, x := range it.Spans {
				if len(x.Hidden) > 0 && it.Page == 1 {
					sp = x
				}
			}
		}
		if sp.Text != "HIDDEN11" || !slices.Equal(sp.Hidden, []string{docs.HiddenCoveredImage}) || len(sp.Boxes) != 1 || sp.Boxes[0][1] < 640 || sp.Boxes[0][3] > 670 ||
			v.PageFacts[0].Hidden != 8 || !slices.Equal(v.PageFacts[0].HiddenWhy, []string{docs.HiddenCoveredImage}) {
			t.Fatalf("span %+v facts %+v", sp, v.PageFacts)
		}
		// From outside: tainted by its origin before the labelled text is shown.
		outside := put(t, downloads, "layer.pdf", layer.Data)
		reply = call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{outside}})
		if reply.Exit != docwire.ExitOK || len(s.sources()) != 1 ||
			!strings.Contains(reply.Stdout, `[possibly hidden: in an optional-content layer, which omni couldn't tell is shown] "HIDDEN20"`) {
			t.Fatalf("%+v marks %q", reply, s.sources())
		}
	})

	t.Run("a page is read in a person's order: columns, tables, and its furniture set apart", func(t *testing.T) {
		// The stream draws both columns a row at a time, the header and page
		// number last.
		v := view(t, r.write(t, "columns.pdf", pdftest.Columns(2, false, false)), nil, 0)
		has(t, v, "Tagged: no. The reading order is omni's, from the page layout.",
			"page1 A Study of Column Order\n  "+pdftest.ColumnLine("left", 1, 1)+" "+pdftest.ColumnLine("left", 1, 2),
			pdftest.ColumnLine("left", 1, 12)+"\n  "+pdftest.ColumnLine("right", 1, 1),
			`[page header] "Journal of Generated Layouts, Volume 1" [page number] "- 1 -"`,
			`[page number] "- 2 -"`)
		lacks(t, v, pdftest.ColumnLine("left", 1, 1)+" "+pdftest.ColumnLine("right", 1, 1), "Tables:")
		// A tree that agrees with the page gives the order; one that doesn't
		// is ignored.
		v = view(t, r.write(t, "columns-tagged.pdf", pdftest.Columns(1, true, false)), nil, 0)
		has(t, v, "Tagged: yes. Its structure tree gave the reading order here, as it agrees with the page layout.",
			pdftest.ColumnLine("left", 1, 12)+"\n  "+pdftest.ColumnLine("right", 1, 1), `[page header] "Journal of Generated Layouts, Volume 1"`)
		v = view(t, r.write(t, "columns-lying.pdf", pdftest.Columns(1, true, true)), nil, 0)
		has(t, v, "Tagged: yes, but on 1 of these pages its structure tree disagrees with the page layout, so their reading order is omni's, from the layout.",
			pdftest.ColumnLine("left", 1, 12)+"\n  "+pdftest.ColumnLine("right", 1, 1))
		lacks(t, v, pdftest.ColumnLine("left", 1, 1)+"\n  "+pdftest.ColumnLine("right", 1, 1))
		v = view(t, r.write(t, "table.pdf", pdftest.RuledTable()), nil, 0)
		var rows []string
		for _, row := range pdftest.TableRows {
			rows = append(rows, strings.Join(row, " | "))
		}
		has(t, v, `Tables: 1 in this view, each written a row to a line with its cells split by " | ".`,
			"page1 "+strings.Join(rows, "\n  ")+"\n  The table above lists")
	})

	t.Run("omni doc read takes a PDF and its pages, and taints by where it came from", func(t *testing.T) {
		downloads := filepath.Join(filepath.Dir(r.project), "downloads")
		if err := os.MkdirAll(downloads, 0o700); err != nil {
			t.Fatal(err)
		}
		dc := client(t, docs.Options{Folders: func() []event.Folder {
			return []event.Folder{{Path: r.project, Access: event.AccessRW}, {Path: downloads, Access: event.AccessRO}}
		}})
		s := &session{project: r.project, outside: downloads}
		svc := &docs.Service{Client: dc, Renders: filepath.Join(r.project, ".renders"), Xattr: func(string, string) (bool, error) { return false, nil }}
		inside := r.write(t, "cli.pdf", pdftest.Pages("one", "two", "three"))
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{"cli.pdf"}, Pages: []int{2, 3}})
		if reply.Exit != docwire.ExitOK || !strings.Contains(reply.Stdout, "This view shows pages 2 to 3") || strings.Contains(reply.Stdout, "page1") {
			t.Fatalf("%+v", reply)
		}
		if len(s.sources()) != 0 {
			t.Fatalf("a PDF in the project tainted the session: %q", s.sources())
		}
		outside := put(t, downloads, "downloaded.pdf", pdftest.Pages("from outside"))
		reply = call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{outside}})
		if reply.Exit != docwire.ExitOK || !strings.Contains(reply.Stdout, "page1 from outside") || len(s.sources()) != 1 {
			t.Fatalf("%+v marks %q", reply, s.sources())
		}
		reply = call(t, svc, s, docwire.CLIRequest{Verb: "render", Files: []string{"cli.pdf"}, Pages: []int{3}})
		if reply.Exit != docwire.ExitOK || !strings.Contains(reply.Stdout, "1 of 3 pages, drawn as PNG by omni's PDF engine") || !strings.Contains(reply.Stdout, "page-0003.png") {
			t.Fatalf("render: %+v", reply)
		}
		for _, req := range []docwire.CLIRequest{
			{Verb: "edit", Files: []string{inside}, Hash: "sha256:" + strings.Repeat("0", 64), Edits: nil},
			{Verb: "diff", Files: []string{inside, inside}},
		} {
			if reply := call(t, svc, s, req); reply.Exit == docwire.ExitOK || !strings.Contains(reply.Error, "doesn't take a PDF") && !strings.Contains(reply.Error, "can't change a PDF") {
				t.Fatalf("%s: %+v", req.Verb, reply)
			}
		}
		docx := put(t, r.project, "not-a-pdf.docx", []byte("x"))
		if reply := call(t, svc, s, docwire.CLIRequest{Verb: "read", Files: []string{docx}, Pages: []int{1}}); reply.Exit != docwire.ExitUsage || !strings.Contains(reply.Error, "--pages is for a PDF") {
			t.Fatalf("%+v", reply)
		}
	})
}
