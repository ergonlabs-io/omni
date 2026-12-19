package docs_test

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// bodyPptx is richPptx whose bodies are the layout's body placeholder, as a
// deck made in PowerPoint has them, and whose layout has one.
func bodyPptx() pkg {
	out := pkg{}
	for _, x := range richPptx() {
		s := string(x.data)
		switch {
		case strings.HasPrefix(x.name, "ppt/slides/slide") && strings.HasSuffix(x.name, ".xml"):
			s = strings.Replace(s, `<p:cNvSpPr txBox="1"/><p:nvPr/>`, `<p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph idx="1"/></p:nvPr>`, 1)
		case x.name == "ppt/slideLayouts/slideLayout1.xml":
			s = strings.Replace(s, `</p:spTree>`, `<p:sp><p:nvSpPr><p:cNvPr id="3" name="Content Placeholder 2"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph idx="1"/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp></p:spTree>`, 1)
		}
		out = append(out, part{x.name, []byte(s)})
	}
	return out
}

func TestANewSlidesTextLooksLikeTheOtherSlides(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, "deck.pptx", bodyPptx().zip(t))
	v := view(t, svc, s, path)
	// A slide named in the call that adds it.
	rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash,
		Edits: raws(`{"op":"add-slide","after":"s3"}`, `{"op":"set-text","at":"s4.sp2","text":"Next"}`)})
	if rep.Exit == 0 || !strings.Contains(rep.Error, "run add-slide on its own, and its answer names the new slide's places") || strings.Contains(rep.Error, "Read it again") {
		t.Errorf("a slide named in the call that adds it: %q", rep.Error)
	}
	rep = call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash, Edits: raws(`{"op":"add-slide","after":"s3"}`)})
	if rep.Exit != 0 {
		t.Fatalf("add-slide: %s", rep.Error)
	}
	// The answer names the new slide's places, so the next call needn't read.
	if !strings.Contains(rep.Stdout, `New: s4.sp2 "Title 1", s4.sp3 "Content Placeholder 2".`) {
		t.Fatalf("the answer doesn't name the new places: %s", rep.Stdout)
	}
	v = view(t, svc, s, path)
	rep = call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash,
		Edits: raws(`{"op":"set-text","at":"s4.sp2","text":"Next steps"}`, `{"op":"set-text","at":"s4.sp3","text":"• Plant the beds\n• Open the gates"}`)})
	if rep.Exit != 0 {
		t.Fatalf("set-text: %s", rep.Error)
	}
	if got := texts(view(t, svc, s, path))["s4.sp3"]; got != "Plant the beds\nOpen the gates" {
		t.Fatalf("the body is %q: its typed bullets are still there", got)
	}
	slide := string(partOf(t, mustRead(t, path), "ppt/slides/slide4.xml"))
	title := slide[strings.Index(slide, "Title 1"):]
	if !strings.Contains(title[:strings.Index(title, "Next steps")], `sz="4000"`) {
		t.Fatalf("the new title hasn't the other titles' size: %s", slide)
	}
	body := slide[strings.Index(slide, "Content Placeholder 2"):]
	if !strings.Contains(body, `<a:srgbClr val="C00000"/>`) {
		t.Fatalf("the new body hasn't the other bodies' colour: %s", slide)
	}
}

// salesBook is a sheet whose header row is green with white bold text.
func salesBook() pkg {
	p := xlsxParts()
	styles := xmlHead + `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><color rgb="FFFFFFFF"/><name val="Calibri"/></font></fonts>` +
		`<fills count="3"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill><fill><patternFill patternType="solid"><fgColor rgb="FF2E7D32"/><bgColor indexed="64"/></patternFill></fill></fills>` +
		`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders><cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
		`<cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1"/></cellXfs></styleSheet>`
	head := func(ref, text string) string {
		return `<c r="` + ref + `" s="1" t="inlineStr"><is><t>` + text + `</t></is></c>`
	}
	row := func(n, plant, sold, price string) string {
		return `<row r="` + n + `"><c r="A` + n + `" t="inlineStr"><is><t>` + plant + `</t></is></c><c r="B` + n + `"><v>` + sold + `</v></c><c r="C` + n + `"><v>` + price + `</v></c></row>`
	}
	sheet := xmlHead + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
		`<row r="1">` + head("A1", "Plant") + head("B1", "Sold") + head("C1", "Price") + `</row>` +
		row("2", "Lavender", "40", "4.5") + row("3", "Rosemary", "25", "3") + row("4", "Thyme", "60", "2.5") +
		`</sheetData><pageMargins left="0.7" right="0.7" top="0.75" bottom="0.75" header="0.3" footer="0.3"/></worksheet>`
	return p.set("xl/styles.xml", []byte(styles)).set("xl/worksheets/sheet1.xml", []byte(sheet))
}

func TestANewColumnsHeaderTakesTheHeaderRowsLook(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "sales.xlsx", salesBook().zip(t),
		`{"op":"set","at":"Sheet1!D1","value":"Takings"}`,
		`{"op":"set","at":"Sheet1!D2:D4","formulas":[["=B2*C2"],["=B3*C3"],["=B4*C4"]]}`)
	_, headFont := cellFormat(t, e.partsAft, "xl/worksheets/sheet1.xml", "C1")
	if _, font := cellFormat(t, e.partsAft, "xl/worksheets/sheet1.xml", "D1"); font != headFont {
		t.Fatalf("D1 has font %s, the header row %s", font, headFont)
	}
	if !strings.Contains(cellXML(t, e.partsAft["xl/worksheets/sheet1.xml"], "D1"), ` s="`) {
		t.Fatal("D1 has no style")
	}
	// The values beside plain cells stay plain.
	if _, font := cellFormat(t, e.partsAft, "xl/worksheets/sheet1.xml", "D2"); font != "0" {
		t.Fatalf("D2 has font %s", font)
	}
}

func TestAddChartDrawsAWorkbooksCells(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "sales.xlsx", salesBook().zip(t), `{"op":"add-chart","at":"Sheet1!A1:B4","type":"column","title":"Plants sold"}`)
	chart := string(e.partsAft["xl/charts/chart1.xml"])
	for _, want := range []string{`<c:barDir val="col"/>`, `<c:f>Sheet1!$B$2:$B$4</c:f>`, `<c:f>Sheet1!$A$2:$A$4</c:f>`, `<c:v>Lavender</c:v>`, `<c:v>60</c:v>`, `<a:t>Plants sold</a:t>`} {
		if !strings.Contains(chart, want) {
			t.Errorf("the chart has no %s: %s", want, chart)
		}
	}
	sheet := string(e.partsAft["xl/worksheets/sheet1.xml"])
	if d, m := strings.Index(sheet, "<drawing "), strings.Index(sheet, "<pageMargins"); d < 0 || d < m {
		t.Fatalf("the sheet's drawing isn't after its margins: %s", sheet)
	}
	for _, name := range []string{"xl/drawings/drawing1.xml", "xl/drawings/_rels/drawing1.xml.rels", "xl/worksheets/_rels/sheet1.xml.rels"} {
		if e.partsAft[name] == nil {
			t.Errorf("no %s", name)
		}
	}
	ct := string(e.partsAft["[Content_Types].xml"])
	if !strings.Contains(ct, `/xl/charts/chart1.xml`) || !strings.Contains(ct, `/xl/drawings/drawing1.xml`) {
		t.Fatalf("the content types don't name the new parts: %s", ct)
	}
	// The view now says the sheet has a chart, and nothing else changed.
	sameItems(t, e.before, e.after, "Sheet1.chart2")
	if got := e.after["Sheet1.chart2"]; !strings.Contains(got, "column chart “Plants sold” of Sheet1!B1, Sheet1!A2:A4, Sheet1!B2:B4") {
		t.Fatalf("the view says the chart is %q", got)
	}
}

func TestAddChartIsRefusedWhereItCantBe(t *testing.T) {
	r := newRig(t)
	svc, s := newService(t, r, false)
	path := put(t, r.project, "sales.xlsx", salesBook().zip(t))
	v := view(t, svc, s, path)
	for edit, want := range map[string]string{
		`{"op":"add-chart","at":"Sheet1!A1:A4"}`:                            "at least 2 rows and 2 columns",
		`{"op":"add-chart","at":"Sheet1!A1:B4","type":"radar"}`:             "the types are column, bar, line and pie",
		`{"op":"chart","at":"Sheet1!A1:B4","categories":["a"],"series":[]}`: "use add-chart",
	} {
		rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"sales.xlsx"}, Hash: v.Hash, Edits: raws(edit)})
		if rep.Exit == 0 || !strings.Contains(rep.Error, want) {
			t.Errorf("%s: exit %d, %q", edit, rep.Exit, rep.Error)
		}
	}
}

func TestAnAddedChartIsInTheWorkbooksDiff(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "sales.xlsx", salesBook().zip(t), `{"op":"add-chart","at":"Sheet1!A1:B4","type":"column","title":"Plants sold"}`)
	var before, after pkg
	for n, b := range e.partsBefore {
		before = before.set(n, b)
	}
	for n, b := range e.partsAft {
		after = after.set(n, b)
	}
	d := workerDiff(t, "sales.xlsx", before.zip(t), after.zip(t), 0)
	hasDiff(t, d, "@@ added chart; after sheet \"Sheet1\" @@", "column chart “Plants sold”")
}
