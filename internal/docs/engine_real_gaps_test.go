package docs_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
)

// These run the document engine's truncation, paging and hit-count handling on
// the real engine, against generated documents. engine_stub_test.go (package
// docs) holds the same scenarios against a stand-in for the package, which only
// shows what the stand-in was written to show.

const nsA = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="` + nsRel + `" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`

func lettersOf(prefix string, n int) string {
	return prefix + strings.Repeat("abcdefghij", n/10)
}

// docxBody is the sample Word document with its body replaced.
func docxBody(body string) pkg {
	p := docxParts()
	doc := string(p.get("word/document.xml"))
	i, j := strings.Index(doc, "<w:body>")+len("<w:body>"), strings.Index(doc, "<w:sectPr")
	return p.set("word/document.xml", []byte(doc[:i]+body+doc[j:]))
}

func wpara(text string) string {
	return `<w:p><w:r><w:t xml:space="preserve">` + text + `</w:t></w:r></w:p>`
}

// pptxShapes is the sample deck with its first slide's shapes replaced.
func pptxShapes(shapes string) pkg {
	p := pptxParts()
	s := string(p.get("ppt/slides/slide1.xml"))
	i, j := strings.Index(s, "<p:grpSpPr/>")+len("<p:grpSpPr/>"), strings.Index(s, "</p:spTree>")
	return p.set("ppt/slides/slide1.xml", []byte(s[:i]+shapes+s[j:]))
}

func apara(runs ...string) string {
	var b strings.Builder
	b.WriteString("<a:p>")
	for i, r := range runs {
		if i > 0 {
			b.WriteString("<a:br/>")
		}
		b.WriteString(`<a:r><a:rPr lang="en-US"/><a:t>` + r + `</a:t></a:r>`)
	}
	return b.String() + "</a:p>"
}

func box(id int, name string, paras ...string) string {
	return fmt.Sprintf(`<p:sp><p:nvSpPr><p:cNvPr id="%d" name="%s"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="%d"/><a:ext cx="8229600" cy="300000"/></a:xfrm></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/>%s</p:txBody></p:sp>`,
		id, name, 100000+id*20000, strings.Join(paras, ""))
}

func table(id int, name string, cells ...string) string {
	var rows strings.Builder
	for _, c := range cells {
		rows.WriteString(`<a:tr h="300000"><a:tc><a:txBody><a:bodyPr/><a:lstStyle/>` + apara(c) + `</a:txBody><a:tcPr/></a:tc></a:tr>`)
	}
	return fmt.Sprintf(`<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="%d" name="%s"/><p:cNvGraphicFramePr/><p:nvPr/></p:nvGraphicFramePr><p:xfrm><a:off x="457200" y="3000000"/><a:ext cx="8229600" cy="300000"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblPr/><a:tblGrid><a:gridCol w="8229600"/></a:tblGrid>%s</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`, id, name, rows.String())
}

func group(id int, name string, children ...string) string {
	return fmt.Sprintf(`<p:grpSp><p:nvGrpSpPr><p:cNvPr id="%d" name="%s"/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>%s</p:grpSp>`, id, name, strings.Join(children, ""))
}

// xlsxBook is a workbook of sheets, each with the cells (inline text, or a
// formula where a value starts with "=").
func xlsxBook(sheets []string, cells map[string]string) pkg {
	p := xlsxParts()
	var ct, wbRels, list strings.Builder
	ct.WriteString(string(types()))
	wbRels.WriteString(rel("rIdStyles", "styles", "styles.xml"))
	var out pkg
	for i, name := range sheets {
		n := i + 1
		list.WriteString(fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="rIdS%d"/>`, name, n, n))
		wbRels.WriteString(rel(fmt.Sprintf("rIdS%d", n), "worksheet", fmt.Sprintf("worksheets/sheet%d.xml", n)))
		var data strings.Builder
		for ref, v := range cells {
			sh, cell, _ := strings.Cut(ref, "!")
			if sh != name {
				continue
			}
			row := strings.TrimLeft(cell, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
			if strings.HasPrefix(v, "=") {
				data.WriteString(fmt.Sprintf(`<row r="%s"><c r="%s"><f>%s</f></c></row>`, row, cell, v[1:]))
			} else {
				data.WriteString(fmt.Sprintf(`<row r="%s"><c r="%s" t="inlineStr"><is><t>%s</t></is></c></row>`, row, cell, v))
			}
		}
		out = append(out, part{fmt.Sprintf("xl/worksheets/sheet%d.xml", n), []byte(xmlHead + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` + data.String() + `</sheetData></worksheet>`)})
	}
	var overrides []string
	overrides = append(overrides, "xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml",
		"xl/styles.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml")
	for i := range sheets {
		overrides = append(overrides, fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml")
	}
	res := pkg{
		{"[Content_Types].xml", types(overrides...)},
		{"_rels/.rels", p.get("_rels/.rels")},
		{"xl/_rels/workbook.xml.rels", rels(strings.Split(strings.ReplaceAll(wbRels.String(), "/><", "/>\x00<"), "\x00")...)},
		{"xl/workbook.xml", []byte(xmlHead + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="` + nsRel + `"><sheets>` + list.String() + `</sheets></workbook>`)},
		{"xl/styles.xml", p.get("xl/styles.xml")},
	}
	return append(res, out...)
}

func TestRealEngineTruncationAndPaging(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	c := realClient(t, r)
	ctx := context.Background()
	call := func(t *testing.T, req docs.Request) (*docs.Result, error) {
		t.Helper()
		if req.Op == docs.OpEdit && req.Hash == "" {
			req.Hash = fileHash(t, req.Input)
		}
		return c.Do(ctx, req)
	}
	must := func(t *testing.T, req docs.Request) *docs.Result {
		t.Helper()
		res, err := call(t, req)
		if err != nil {
			var e *docs.Error
			errors.As(err, &e)
			code := ""
			if e != nil {
				code = e.Code
			}
			t.Fatalf("%s %s: %v (code %q)", req.Op, req.Input, err, code)
		}
		return res
	}
	reread := func(t *testing.T, name string, saved string) string {
		return r.write(t, name, mustRead(t, saved))
	}

	t.Run("a long Word paragraph is read and edited whole", func(t *testing.T) {
		long := lettersOf("", 9000) + " NEEDLE tail"
		doc := r.write(t, "long.docx", docxBody(wpara("first")+wpara(long)).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc})
		if got := res.Paragraphs[1].Text; got != long {
			t.Fatalf("paragraph 2 is %d characters, want %d", len(got), len(long))
		}
		res = must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "p2", Find: "NEEDLE", Replace: "PIN"}}})
		res = must(t, docs.Request{Op: docs.OpRead, Input: reread(t, "long-edited.docx", res.Saved)})
		if want := strings.Replace(long, "NEEDLE", "PIN", 1); res.Paragraphs[1].Text != want {
			t.Fatalf("after the edit the paragraph is %d characters, want %d", len(res.Paragraphs[1].Text), len(want))
		}
	})

	// Two paragraphs with the same first thousands of letters are two places.
	t.Run("a Word paragraph isn't matched by its prefix", func(t *testing.T) {
		same := lettersOf("", 5000)
		doc := r.write(t, "twins.docx", docxBody(wpara(same+" first NEEDLE")+wpara(same+" second NEEDLE")).zip(t))
		res := must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "p2", Find: "NEEDLE", Replace: "PIN"}}})
		res = must(t, docs.Request{Op: docs.OpRead, Input: reread(t, "twins-edited.docx", res.Saved)})
		if !strings.HasSuffix(res.Paragraphs[0].Text, "first NEEDLE") || !strings.HasSuffix(res.Paragraphs[1].Text, "second PIN") {
			t.Fatalf("the edit landed in %q / %q", res.Paragraphs[0].Text[len(same):], res.Paragraphs[1].Text[len(same):])
		}
	})

	// A paragraph of many runs is cut by the engine's read at 100; a pair of
	// UTF-16 units must not be split where a window ends.
	t.Run("Word text across run cuts and surrogates", func(t *testing.T) {
		var runs strings.Builder
		var want strings.Builder
		for i := range 180 {
			s := lettersOf("", 50)
			if i == 80 {
				s = lettersOf("", 40) + "😀😀😀😀😀"
			}
			runs.WriteString(`<w:r><w:t xml:space="preserve">` + s + `</w:t></w:r>`)
			want.WriteString(s)
		}
		want.WriteString(" NEEDLE")
		runs.WriteString(`<w:r><w:t> NEEDLE</w:t></w:r>`)
		doc := r.write(t, "runs.docx", docxBody(`<w:p>`+runs.String()+`</w:p>`+wpara("😀"+lettersOf("", 3990)+"😀"+lettersOf("", 100))).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc})
		if res.Paragraphs[0].Text != want.String() {
			t.Fatalf("runs: %d characters, want %d", len(res.Paragraphs[0].Text), len(want.String()))
		}
		if w := "😀" + lettersOf("", 3990) + "😀" + lettersOf("", 100); res.Paragraphs[1].Text != w {
			t.Fatalf("surrogates: %d characters, want %d", len(res.Paragraphs[1].Text), len(w))
		}
		must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "p1", Find: "NEEDLE", Replace: "PIN"}}})
	})

	// MAX_LIST: more paragraphs than a read hands over.
	t.Run("a long Word document", func(t *testing.T) {
		var b strings.Builder
		for i := range 2500 {
			b.WriteString(wpara(fmt.Sprintf("paragraph %d", i+1)))
		}
		doc := r.write(t, "many.docx", docxBody(b.String()).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc})
		// A read hands over its first 2000 and says it stopped, where it once said nothing.
		if len(res.Paragraphs) != 2000 || res.Truncated != "paragraphs" {
			t.Fatalf("a read of 2500 paragraphs gave %d, truncated %q", len(res.Paragraphs), res.Truncated)
		}
		// An edit past that is not cut off with it.
		res = must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "p2450", Find: "paragraph 2450", Replace: "changed"}}})
		if !strings.Contains(string(readZip(t, mustRead(t, res.Saved))["word/document.xml"]), ">changed<") {
			t.Fatal("an edit of the 2450th paragraph didn't land")
		}
	})

	t.Run("a workbook with many sheets is read to its last", func(t *testing.T) {
		const n = 400
		var names []string
		cells := map[string]string{}
		for i := range n {
			name := fmt.Sprintf("Sheet number %03d with a long name", i+1)[:31]
			names = append(names, name)
			cells[name+"!A1"] = "x"
			cells[name+"!A2"] = "=1+" + fmt.Sprint(i)
		}
		doc := r.write(t, "sheets.xlsx", xlsxBook(names, cells).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc})
		if len(res.Sheets) != n || res.Sheets[n-1].Name != names[n-1] {
			t.Fatalf("a read gave %d sheets of %d", len(res.Sheets), n)
		}
		res = must(t, docs.Request{Op: docs.OpRecalculate, Input: doc, Cells: []docs.CellRange{{Sheet: names[n-1], Range: "A2"}}})
		if len(res.Cells) != 1 || res.Cells[0].Value == nil || res.Cells[0].Value.Value != float64(n) {
			t.Fatalf("recalculated %+v", res.Cells)
		}
	})

	t.Run("a long cell and formula are read and kept whole", func(t *testing.T) {
		text := lettersOf("", 1500)
		formula := `IF(A1="` + lettersOf("", 600) + `",1,0)`
		doc := r.write(t, "cells.xlsx", xlsxBook([]string{"Sheet1"}, map[string]string{"Sheet1!A1": text, "Sheet1!B2": "=" + formula}).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc, Sheet: "Sheet1", Range: "A1:B2"})
		var gotText, gotFormula string
		for _, cl := range res.Cells {
			if cl.Cell == "A1" {
				gotText = cl.Text
			}
			if cl.Cell == "B2" {
				gotFormula = cl.Formula
			}
		}
		t.Logf("cell text %d, formula %d characters", len(gotText), len(gotFormula))
		if gotText != text {
			t.Fatalf("text is %d characters, want %d", len(gotText), len(text))
		}
		if strings.TrimPrefix(gotFormula, "=") != formula {
			t.Fatalf("formula is %d characters, want %d", len(gotFormula), len(formula))
		}
		// A recalculation writes the formulas back; the long one must survive it.
		res = must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.Recalculate}}})
		res = must(t, docs.Request{Op: docs.OpRead, Input: reread(t, "cells-edited.xlsx", res.Saved), Sheet: "Sheet1", Range: "B2"})
		if len(res.Cells) != 1 || strings.TrimPrefix(res.Cells[0].Formula, "=") != formula {
			t.Fatalf("after a recalculation: %+v", res.Cells)
		}
	})

	t.Run("every shape of a slide is found, and its whole text", func(t *testing.T) {
		long := lettersOf("", 700) + " MARK end"
		var shapes strings.Builder
		for i := 1; i <= 14; i++ {
			text := fmt.Sprintf("text %d", i)
			if i == 14 {
				text = long
			}
			shapes.WriteString(box(i+1, fmt.Sprintf("Box %d", i), apara(text)))
		}
		doc := r.write(t, "shapes.pptx", pptxShapes(shapes.String()).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc})
		if txt := res.Slides[0].Text; len(txt) != 14 || txt[13] != long {
			t.Fatalf("slide text has %d shapes; the last is %d characters, want 14 and %d", len(txt), len(txt[len(txt)-1]), len(long))
		}
		res = must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "s1.sp15", Find: "MARK", Replace: "DONE"}}})
		res = must(t, docs.Request{Op: docs.OpRead, Input: reread(t, "shapes-edited.pptx", res.Saved)})
		if got := res.Slides[0].Text[13]; got != strings.Replace(long, "MARK", "DONE", 1) {
			t.Fatalf("after the edit: %d characters", len(got))
		}
	})

	// The deck read and anchored edits on shapes with line breaks, several
	// paragraphs, a table and a group: text the list and the outline may write
	// differently.
	t.Run("shape text with breaks, paragraphs, tables and groups", func(t *testing.T) {
		longA := lettersOf("", 300)
		long := longA + " MARK " + lettersOf("", 100)
		shapes := box(2, "Notes", apara(long, "second line after a break"), apara("next paragraph "+lettersOf("", 120))) +
			group(3, "Group", box(4, "Inner", apara(long, "inner break"), apara("inner paragraph "+lettersOf("", 120)))) +
			table(5, "Table", long+" in a cell", "second row "+lettersOf("", 200))
		for i := 6; i < 16; i++ {
			shapes += box(i, fmt.Sprintf("Filler %d", i), apara("filler"))
		}
		doc := r.write(t, "mixed.pptx", pptxShapes(shapes).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc})
		// A line break is a vertical tab and a paragraph break a newline, as omni's
		// own reading of the file has them, in a long shape as in a short one.
		wantNotes := long + "\vsecond line after a break\nnext paragraph " + lettersOf("", 120)
		if got := res.Slides[0].Text[0]; got != wantNotes {
			t.Fatalf("Notes reads %q, want %q", got[len(longA):], wantNotes[len(longA):])
		}
		short := r.write(t, "breaks.pptx", pptxShapes(box(2, "Short", apara("s1", "s2"), apara("p2"))).zip(t))
		if got := must(t, docs.Request{Op: docs.OpRead, Input: short}).Slides[0].Text[0]; got != "s1\vs2\np2" {
			t.Fatalf("a short shape reads %q", got)
		}
		// The shape with breaks and paragraphs.
		res = must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "s1.sp2", Find: "MARK", Replace: "DONE"}}})
		out := reread(t, "mixed-edited.pptx", res.Saved)
		res = must(t, docs.Request{Op: docs.OpRead, Input: out})
		joined := strings.Join(res.Slides[0].Text, "\n")
		if strings.Count(joined, "DONE") != 1 {
			t.Fatalf("an anchored edit of Notes changed %d places", strings.Count(joined, "DONE"))
		}
		// A shape inside a group, named, not the first with the same text.
		res = must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "s1.sp4", Find: "MARK", Replace: "INNER"}}})
		out = reread(t, "mixed-inner.pptx", res.Saved)
		res = must(t, docs.Request{Op: docs.OpRead, Input: out})
		if joined = strings.Join(res.Slides[0].Text, "\n"); strings.Count(joined, "INNER") != 1 || strings.Count(joined, "MARK") != 2 {
			t.Fatalf("an anchored edit of Inner: %d INNER, %d MARK left", strings.Count(joined, "INNER"), strings.Count(joined, "MARK"))
		}
	})

	t.Run("a replace counts what it changed", func(t *testing.T) {
		doc := r.write(t, "cats.pptx", pptxShapes(box(2, "A", apara("cat cat"))+box(3, "B", apara("a cat"))).zip(t))
		res := must(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, Find: "cat", Replace: "dog"}}})
		if len(res.Applied) != 1 || res.Applied[0].Changes != 3 {
			t.Fatalf("applied %+v, want 3 changes", res.Applied)
		}
		_, err := call(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, Find: "zebra", Replace: "dog"}}})
		wantKind(t, err, docs.Invalid, "The text to change isn't in the document.")
	})

	// omni's own check finds a find that is in a shape twice before the engine
	// is asked; the engine's check is for a find that is twice in the engine's
	// reading and once in omni's.
	t.Run("an anchored replace that would hit twice is refused", func(t *testing.T) {
		doc := r.write(t, "twice.pptx", pptxShapes(box(2, "A", apara("cat cat"))).zip(t))
		_, err := call(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, At: "s1.sp2", Find: "cat", Replace: "dog"}}})
		wantKind(t, err, docs.Invalid, "")
	})

	t.Run("a deck with a long first paragraph and no title is read", func(t *testing.T) {
		title := lettersOf("", 300)
		doc := r.write(t, "untitled.pptx", pptxShapes(box(2, "Body", apara(title))).zip(t))
		res := must(t, docs.Request{Op: docs.OpRead, Input: doc})
		t.Logf("title of %d characters: %q", len(res.Slides[0].Title), res.Slides[0].Title[:min(40, len(res.Slides[0].Title))])
		if !strings.HasPrefix(res.Slides[0].Title, lettersOf("", 100)) {
			t.Fatalf("title %q", res.Slides[0].Title)
		}
		if len(res.Slides) != 2 {
			t.Fatalf("%d slides", len(res.Slides))
		}
		if _, err := call(t, docs.Request{Op: docs.OpView, Input: doc}); err != nil {
			t.Fatalf("inspect: %v", err)
		}
	})

	// What the engine calls missing is the place, not the text to change.
	t.Run("a place that isn't there is said to be missing", func(t *testing.T) {
		for _, c := range []struct {
			name string
			p    pkg
			ext  string
			e    docs.Edit
		}{
			{"slide", pptxParts(), "pptx", docs.Edit{Op: docs.DeleteSlide, Slide: 9}},
			{"move", pptxParts(), "pptx", docs.Edit{Op: docs.MoveSlide, Slide: 1, To: 9}},
			{"sheet", xlsxParts(), "xlsx", docs.Edit{Op: docs.SetCells, Sheet: "Nope", Range: "A1", Values: [][]any{{1}}}},
		} {
			d := r.write(t, "missing-"+c.name+"."+c.ext, c.p.zip(t))
			_, err := call(t, docs.Request{Op: docs.OpEdit, Input: d, Edits: []docs.Edit{c.e}})
			wantKind(t, err, docs.Invalid, "That page, slide, sheet or cell isn't in the document.")
		}
	})
}

// A batch's anchors are read off the document before any of its edits, and the
// real engine finds every place before it makes the first edit: an earlier edit
// that moves what an ordinal or a slide number names doesn't carry a later edit
// onto a neighbour with the same text, and a place an earlier edit changed or
// removed is refused with nothing saved. engine_stub_test.go has the same cases.
func TestRealEngineResolvesABatchBeforeEditing(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	c := realClient(t, r)
	ctx := context.Background()
	edit := func(t *testing.T, doc pkg, name string, edits []docs.Edit) (*docs.Result, error) {
		t.Helper()
		in := r.write(t, name, doc.zip(t))
		return c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: in, Hash: fileHash(t, in), Edits: edits})
	}
	after := func(t *testing.T, doc pkg, name string, edits []docs.Edit) []string {
		t.Helper()
		res, err := edit(t, doc, name, edits)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := c.Do(ctx, docs.Request{Op: docs.OpRead, Input: r.write(t, "out-"+name, mustRead(t, res.Saved))})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range out.Paragraphs {
			got = append(got, p.Text)
		}
		for _, s := range out.Slides {
			got = append(got, s.Title)
		}
		return got
	}
	refused := func(t *testing.T, doc pkg, name string, edits []docs.Edit) {
		t.Helper()
		res, err := edit(t, doc, name, edits)
		var e *docs.Error
		if !errors.As(err, &e) || e.Code != "OVERLAPPING_EDITS" || !strings.Contains(e.Sentence, "separate calls") {
			t.Fatalf("%s: %v %+v, want OVERLAPPING_EDITS", name, err, res)
		}
	}
	texts := func(t *testing.T, doc pkg, name string, edits []docs.Edit) []string {
		t.Helper()
		res, err := edit(t, doc, name, edits)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := c.Do(ctx, docs.Request{Op: docs.OpRead, Input: r.write(t, "out-"+name, mustRead(t, res.Saved))})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range out.Slides {
			got = append(got, s.Text...)
		}
		return got
	}
	twins := docxBody(wpara("Alpha") + wpara("Same text here") + wpara("Same text here") + wpara("Omega"))
	deck := func() pkg {
		p := pptxParts()
		return p.set("ppt/slides/slide2.xml", p.get("ppt/slides/slide1.xml")) // two slides, the same text
	}
	replaceAt := func(at string) docs.Edit {
		return docs.Edit{Op: docs.ReplaceText, At: at, Find: "PROBE", Replace: "Edited"}
	}

	t.Run("word: an insert before twin paragraphs", func(t *testing.T) {
		got := after(t, twins, "twins.docx", []docs.Edit{
			{Op: docs.InsertParagraph, At: "p1", Text: "New"},
			{Op: docs.ReplaceText, At: "p3", Find: "here", Replace: "there"},
		})
		if fmt.Sprint(got) != "[Alpha New Same text here Same text there Omega]" {
			t.Fatalf("paragraphs %q", got)
		}
	})
	t.Run("word: an insert after the target", func(t *testing.T) {
		got := after(t, twins, "after.docx", []docs.Edit{
			{Op: docs.InsertParagraph, At: "p3", Text: "New"},
			{Op: docs.ReplaceText, At: "p3", Find: "here", Replace: "there"},
		})
		if fmt.Sprint(got) != "[Alpha Same text here Same text there New Omega]" {
			t.Fatalf("paragraphs %q", got)
		}
	})
	t.Run("word: a target an earlier edit changed", func(t *testing.T) {
		refused(t, twins, "changed.docx", []docs.Edit{
			{Op: docs.ReplaceText, At: "p3", Find: "Same", Replace: "Some"},
			{Op: docs.ReplaceText, At: "p3", Find: "here", Replace: "there"},
		})
	})
	t.Run("deck: a move before an anchored replace", func(t *testing.T) {
		got := after(t, deck(), "move.pptx", []docs.Edit{{Op: docs.MoveSlide, Slide: 1, To: 2}, replaceAt("s1.sp2")})
		if fmt.Sprint(got) != "[PROBE title Edited title]" {
			t.Fatalf("slides %q", got)
		}
	})
	t.Run("deck: a delete before an anchored replace", func(t *testing.T) {
		p := deck()
		s := strings.Replace(string(p.get("ppt/slides/slide2.xml")), "PROBE title", "PROBE second", 1)
		got := after(t, p.set("ppt/slides/slide2.xml", []byte(s)), "delete.pptx", []docs.Edit{{Op: docs.DeleteSlide, Slide: 1}, replaceAt("s2.sp2")})
		if fmt.Sprint(got) != "[Edited second]" {
			t.Fatalf("slides %q", got)
		}
	})
	t.Run("deck: a target an earlier edit deleted", func(t *testing.T) {
		refused(t, deck(), "deleted.pptx", []docs.Edit{{Op: docs.DeleteSlide, Slide: 2}, replaceAt("s2.sp2")})
		refused(t, deck(), "deleted-move.pptx", []docs.Edit{{Op: docs.DeleteSlide, Slide: 1}, {Op: docs.MoveSlide, Slide: 1, To: 2}})
		refused(t, deck(), "deleted-add.pptx", []docs.Edit{{Op: docs.DeleteSlide, Slide: 2}, {Op: docs.AddSlide, To: 2}})
	})

	// A paragraph the engine moves on (its revision) and leaves with the same
	// letters is still the place: a comment, or a punctuation change.
	punct := docxBody(wpara("Alpha") + wpara("Same text here, now.") + wpara("Same text here, now.") + wpara("Omega"))
	t.Run("word: a comment, then a replace in the paragraph", func(t *testing.T) {
		got := after(t, punct, "comment.docx", []docs.Edit{
			{Op: docs.AddComment, At: "p3", Find: "text", Text: "a note"},
			{Op: docs.ReplaceText, At: "p3", Find: "here", Replace: "there"},
		})
		// The comment's place in the paragraph reads as an object, U+FFFC.
		if fmt.Sprint(got) != "[Alpha Same text here, now. Same text\uFFFC there, now. Omega]" {
			t.Fatalf("paragraphs %q", got)
		}
	})
	t.Run("word: a punctuation change, then a replace in the paragraph", func(t *testing.T) {
		got := after(t, punct, "punct.docx", []docs.Edit{
			{Op: docs.ReplaceText, At: "p3", Find: ",", Replace: ";"},
			{Op: docs.ReplaceText, At: "p3", Find: "here", Replace: "there"},
		})
		if fmt.Sprint(got) != "[Alpha Same text here, now. Same text there; now. Omega]" {
			t.Fatalf("paragraphs %q", got)
		}
	})
	t.Run("word: a replace, then an insert after the paragraph", func(t *testing.T) {
		got := after(t, twins, "replace-insert.docx", []docs.Edit{
			{Op: docs.ReplaceText, At: "p3", Find: "here", Replace: "there"},
			{Op: docs.InsertParagraph, At: "p3", Text: "New"},
		})
		if fmt.Sprint(got) != "[Alpha Same text here Same text there New Omega]" {
			t.Fatalf("paragraphs %q", got)
		}
	})
	t.Run("word: inserts after one paragraph keep their order", func(t *testing.T) {
		got := after(t, twins, "inserts.docx", []docs.Edit{
			{Op: docs.InsertParagraph, At: "p1", Text: "First"},
			{Op: docs.ReplaceText, At: "p3", Find: "here", Replace: "there"},
			{Op: docs.InsertParagraph, At: "p1", Text: "Second"},
			{Op: docs.InsertParagraph, At: "p3", Text: "After"},
			{Op: docs.InsertParagraph, At: "p1", Text: "Third"},
		})
		if fmt.Sprint(got) != "[Alpha First Second Third Same text here Same text there After Omega]" {
			t.Fatalf("paragraphs %q", got)
		}
	})
	t.Run("word: an unanchored replace, then an anchored one in its paragraph", func(t *testing.T) {
		refused(t, twins, "unanchored.docx", []docs.Edit{
			{Op: docs.ReplaceText, Find: "here", Replace: "everywhere"},
			{Op: docs.ReplaceText, At: "p2", Find: "Same", Replace: "Some"},
		})
		got := after(t, twins, "unanchored-other.docx", []docs.Edit{
			{Op: docs.ReplaceText, Find: "here", Replace: "everywhere"},
			{Op: docs.ReplaceText, At: "p3", Find: "Same", Replace: "Some"},
		})
		if fmt.Sprint(got) != "[Alpha Same text everywhere Some text here Omega]" {
			t.Fatalf("paragraphs %q", got)
		}
	})

	// Two shapes on a slide, and a second slide with the same shapes.
	shapes := func() pkg {
		p := pptxShapes(box(2, "Body", apara("Twin PROBE one")) + box(3, "Body", apara("Twin PROBE two")))
		return p.set("ppt/slides/slide2.xml", p.get("ppt/slides/slide1.xml"))
	}
	shapeAt := func(at string) docs.Edit {
		return docs.Edit{Op: docs.ReplaceText, At: at, Find: "PROBE", Replace: "Edited"}
	}
	t.Run("deck: two shapes on one slide", func(t *testing.T) {
		got := texts(t, shapes(), "shapes.pptx", []docs.Edit{shapeAt("s1.sp3"), shapeAt("s1.sp2")})
		if fmt.Sprint(got) != "[Twin Edited one Twin Edited two Twin PROBE one Twin PROBE two]" {
			t.Fatalf("slides %q", got)
		}
	})
	t.Run("deck: shapes keep their ids across a move", func(t *testing.T) {
		got := texts(t, shapes(), "shapes-move.pptx", []docs.Edit{{Op: docs.MoveSlide, Slide: 1, To: 2}, shapeAt("s1.sp3"), shapeAt("s2.sp2")})
		if fmt.Sprint(got) != "[Twin Edited one Twin PROBE two Twin PROBE one Twin Edited two]" {
			t.Fatalf("slides %q", got)
		}
	})
	t.Run("deck: an unanchored replace, then an anchored one in its shape", func(t *testing.T) {
		refused(t, shapes(), "shapes-unanchored.pptx", []docs.Edit{{Op: docs.ReplaceText, Find: "one", Replace: "uno"}, shapeAt("s2.sp2")})
	})
}
