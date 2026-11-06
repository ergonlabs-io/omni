package docs_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Every check the guard makes has a test that the failure it targets is
// caught: a dropped comment, a deleted table, an empty formula value, an
// engine disagreement, a stale value, and a file that no longer opens. The
// documents are made here from nothing.

// before copies data outside the project, as the daemon does with what the
// checkpoint store kept, and returns its path.
func before(t *testing.T, name string, data []byte) string {
	t.Helper()
	dir := t.TempDir()
	if d, err := filepath.EvalSymlinks(dir); err == nil {
		dir = d
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func guardCheck(t *testing.T, c *docs.Client, after, prior string) *docs.Check {
	t.Helper()
	res, err := do(t, c, docs.Request{Op: docs.OpCheck, Input: after, Before: prior})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if res.Check == nil {
		t.Fatal("a check with no Check")
	}
	return res.Check
}

func finding(t *testing.T, ck *docs.Check, kind docs.FindingKind, feature string) docs.Finding {
	t.Helper()
	for _, f := range ck.Findings {
		if f.Kind == kind && (feature == "" || f.Feature == feature) {
			return f
		}
	}
	t.Fatalf("no %s finding for %q in %s", kind, feature, show(ck))
	return docs.Finding{}
}

func noFinding(t *testing.T, ck *docs.Check, kinds ...docs.FindingKind) {
	t.Helper()
	for _, f := range ck.Findings {
		if slices.Contains(kinds, f.Kind) {
			t.Fatalf("unexpected %s finding: %s", f.Kind, f.Text)
		}
	}
}

func show(ck *docs.Check) string {
	b, _ := json.MarshalIndent(ck, "", "  ")
	return string(b)
}

const sheetNS = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="` + nsRel + `"`

// richWorkbook has a comment, a table, a conditional format, a validation, a
// protection and a defined name, and formulas whose saved values are given.
func richWorkbook(cells string, comment bool) pkg {
	p := xlsxParts()
	sheet := xmlHead + `<worksheet ` + sheetNS + `><sheetData>` + cells + `</sheetData>` +
		`<sheetProtection sheet="1"/>` +
		`<conditionalFormatting sqref="A1:A9"><cfRule type="cellIs" dxfId="0" priority="1" operator="greaterThan"><formula>10</formula></cfRule></conditionalFormatting>` +
		`<dataValidations count="1"><dataValidation type="whole" sqref="B1:B9"><formula1>0</formula1></dataValidation></dataValidations>` +
		`<tableParts count="1"><tablePart r:id="rT"/></tableParts></worksheet>`
	p = p.set("xl/worksheets/sheet1.xml", []byte(sheet))
	sheetRels := []string{rel("rT", "table", "../tables/table1.xml")}
	ct := string(p.get("[Content_Types].xml"))
	ct = strings.Replace(ct, "</Types>", `<Override PartName="/xl/tables/table1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.table+xml"/></Types>`, 1)
	p = p.set("xl/tables/table1.xml", []byte(xmlHead+`<table xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" id="1" name="Sales" displayName="Sales" ref="A1:B3"><tableColumns count="2"><tableColumn id="1" name="A"/><tableColumn id="2" name="B"/></tableColumns></table>`))
	if comment {
		sheetRels = append(sheetRels, rel("rC", "comments", "../comments1.xml"))
		ct = strings.Replace(ct, "</Types>", `<Override PartName="/xl/comments1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.comments+xml"/></Types>`, 1)
		p = p.set("xl/comments1.xml", []byte(xmlHead+`<comments xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><authors><author>Reviewer</author></authors><commentList><comment ref="B2" authorId="0"><text><t>Check this</t></text></comment></commentList></comments>`))
	}
	p = p.set("xl/worksheets/_rels/sheet1.xml.rels", rels(sheetRels...))
	p = p.set("xl/workbook.xml", []byte(xmlHead+`<workbook `+sheetNS+`><workbookProtection lockStructure="1"/><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets><definedNames><definedName name="Rate">Sheet1!$A$1</definedName></definedNames></workbook>`))
	return p.set("[Content_Types].xml", []byte(ct))
}

const plainCells = `<row r="1"><c r="A1"><v>2</v></c><c r="B1"><v>1</v></c></row>` +
	`<row r="2"><c r="A2"><v>3</v></c><c r="B2"><f>A1+A2</f><v>5</v></c></row>`

func TestGuardNamesADroppedComment(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "check", `FAKE_REPLY={"ok":true,"formulas":[]}`)
	prior := before(t, "book.xlsx", richWorkbook(plainCells, true).zip(t))
	after := r.write(t, "book.xlsx", richWorkbook(plainCells, false).zip(t))
	ck := guardCheck(t, c, after, prior)
	f := finding(t, ck, docs.Dropped, docs.FeatureComments)
	if f.Before != 1 || f.After != 0 || len(f.Items) != 1 || !strings.Contains(f.Items[0], `"Sheet1!B2"`) {
		t.Fatalf("dropped comment: %+v", f)
	}
	lost := finding(t, ck, docs.LostParts, "")
	if !slices.ContainsFunc(lost.Items, func(s string) bool { return strings.Contains(s, "xl/comments1.xml") }) {
		t.Fatalf("lost parts: %+v", lost)
	}
	if !ck.Opens || !ck.Reopened {
		t.Fatalf("it should have reopened: %s", show(ck))
	}
	// Nothing else went: the table, formats, validations, protections and the name are all there.
	for _, f := range ck.Findings {
		if f.Kind == docs.Dropped && f.Feature != docs.FeatureComments {
			t.Fatalf("only the comment went, but: %s", f.Text)
		}
	}
	for _, feature := range []string{docs.FeatureTables, docs.FeatureCondFormats, docs.FeatureValidations, docs.FeatureDefinedNames} {
		if ck.Features[feature] != 1 {
			t.Errorf("%s: %d, want 1", feature, ck.Features[feature])
		}
	}
	if ck.Features[docs.FeatureProtections] != 2 {
		t.Errorf("protections: %d, want the sheet's and the workbook's", ck.Features[docs.FeatureProtections])
	}
}

func TestGuardNamesADeletedTable(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "check", `FAKE_REPLY={"ok":true}`)
	table := func(head string) string {
		return `<w:tbl><w:tblPr/><w:tblGrid><w:gridCol w:w="2000"/><w:gridCol w:w="2000"/></w:tblGrid>` +
			`<w:tr><w:tc><w:p><w:r><w:t>` + head + `</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Amount</w:t></w:r></w:p></w:tc></w:tr>` +
			`<w:tr><w:tc><w:p><w:r><w:t>North</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>10</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`
	}
	withTables := func(heads ...string) []byte {
		p := docxParts()
		var b strings.Builder
		for _, h := range heads {
			b.WriteString(table(h) + `<w:p/>`)
		}
		doc := strings.Replace(string(p.get("word/document.xml")), "<w:sectPr", b.String()+"<w:sectPr", 1)
		return p.set("word/document.xml", []byte(doc)).zip(t)
	}
	prior := before(t, "report.docx", withTables("Region", "Quarter"))
	after := r.write(t, "report.docx", withTables("Quarter"))
	ck := guardCheck(t, c, after, prior)
	f := finding(t, ck, docs.Dropped, docs.FeatureTables)
	if f.Count != 1 || len(f.Items) != 1 || !strings.Contains(f.Items[0], `"Region Amount"`) {
		t.Fatalf("dropped table: %+v", f)
	}
	if !strings.Contains(f.Text, "1 fewer tables") {
		t.Fatalf("text: %s", f.Text)
	}

	// Editing a table's text isn't losing it.
	after = r.write(t, "report.docx", withTables("Region (EU)", "Quarter"))
	noFinding(t, guardCheck(t, c, after, prior), docs.Dropped)
}

func TestGuardReportsEmptyFormulaValues(t *testing.T) {
	// What openpyxl leaves: the formulas are kept and their values aren't.
	cells := `<row r="1"><c r="A1"><v>2</v></c></row><row r="2"><c r="A2"><f>A1*10</f></c><c r="B2"><f>A1+1</f><v>3</v></c></row>`
	r := newRig(t)
	reply := `FAKE_REPLY={"ok":true,"formulas":[` +
		`{"sheet":"Sheet1","cell":"A2","formula":"A1*10","bo":{"kind":"number","value":20},"ic":{"kind":"number","value":20}},` +
		`{"sheet":"Sheet1","cell":"B2","formula":"A1+1","bo":{"kind":"number","value":3},"ic":{"kind":"number","value":3}}]}`
	for name, c := range map[string]*docs.Client{"with an engine": r.client(t, "check", reply), "without one": noEngineClient(t, r)} {
		t.Run(name, func(t *testing.T) {
			prior := before(t, "calc.xlsx", richWorkbook(strings.Replace(cells, `<f>A1*10</f>`, `<f>A1*10</f><v>20</v>`, 1), false).zip(t))
			after := r.write(t, "calc.xlsx", richWorkbook(cells, false).zip(t))
			ck := guardCheck(t, c, after, prior)
			f := finding(t, ck, docs.EmptyValues, "")
			if f.Count != 1 || f.Items[0] != `"Sheet1!A2"` || !f.Recalculate {
				t.Fatalf("empty values: %+v", f)
			}
			noFinding(t, ck, docs.StaleValues, docs.Disagreement)
		})
	}
}

// noEngineClient is a client with no engine installed: a check still compares
// the files and reads the formulas, and says it couldn't reopen them.
func noEngineClient(t *testing.T, r *rig) *docs.Client {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := docs.New(docs.WithEngine(docs.Options{Home: r.home, OmniHome: r.omniHome, Self: self,
		Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRW}} }},
		func(string, string) ([]string, []string) { return nil, nil }))
	t.Cleanup(func() { c.Close() })
	return c
}

func TestGuardReportsEnginesThatDisagree(t *testing.T) {
	cells := `<row r="1"><c r="A1"><v>2</v></c></row>` +
		`<row r="2"><c r="A2"><f>NOSUCHFN(A1)</f><v>7</v></c><c r="B2"><f>A1*3</f><v>99</v></c></row>`
	r := newRig(t)
	// BetterOffice keeps the saved 7 for a function it can't calculate, and
	// says nothing; IronCalc says #NAME?. B2's saved value is stale.
	reply := `FAKE_REPLY={"ok":true,"formulas":[` +
		`{"sheet":"Sheet1","cell":"A2","formula":"NOSUCHFN(A1)","bo":{"kind":"number","value":7},"ic":{"kind":"error","value":"#NAME?"}},` +
		`{"sheet":"Sheet1","cell":"B2","formula":"A1*3","bo":{"kind":"number","value":6},"ic":{"kind":"number","value":6.0000000000001}}]}`
	c := r.client(t, "check", reply)
	after := r.write(t, "calc.xlsx", richWorkbook(cells, false).zip(t))
	ck := guardCheck(t, c, after, "")
	if !ck.New {
		t.Fatal("a check with no earlier copy is of a new file")
	}
	d := finding(t, ck, docs.Disagreement, "")
	if d.Count != 1 || !strings.Contains(d.Items[0], `"Sheet1!A2": BetterOffice 7, IronCalc #NAME?`) || d.Recalculate {
		t.Fatalf("disagreement: %+v", d)
	}
	s := finding(t, ck, docs.StaleValues, "")
	if s.Count != 1 || !strings.Contains(s.Items[0], `"Sheet1!B2" holds 99, should be 6`) || !s.Recalculate {
		t.Fatalf("stale: %+v", s)
	}
	if ck.Formulas != 2 {
		t.Fatalf("recalculated %d formulas, want 2", ck.Formulas)
	}

	// The same disagreement, untouched by a turn, is counted and not listed again.
	prior := before(t, "calc.xlsx", richWorkbook(cells, false).zip(t))
	ck = guardCheck(t, c, after, prior)
	noFinding(t, ck, docs.Disagreement)
}

func TestGuardReportsAFileThatNoLongerOpens(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "check", `FAKE_REPLY={"ok":true}`)
	prior := before(t, "deck.pptx", pptxParts().zip(t))
	broken := pptxParts().zip(t)
	after := r.write(t, "deck.pptx", broken[:len(broken)/2])
	ck := guardCheck(t, c, after, prior)
	f := finding(t, ck, docs.NotOpened, "")
	if ck.Opens || !strings.HasPrefix(f.Text, "It no longer opens") {
		t.Fatalf("not opened: %s", show(ck))
	}

	// One the engine refuses is caught too.
	c = r.client(t, "code")
	after = r.write(t, "deck.pptx", pptxParts().zip(t))
	ck = guardCheck(t, c, after, prior)
	finding(t, ck, docs.NotOpened, "")
}

func TestGuardReportsAddedMacrosAndLinks(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "check", `FAKE_REPLY={"ok":true}`)
	prior := before(t, "a.docx", docxParts().zip(t))
	after := r.write(t, "a.docx", withExternal("docx", withMacros("docx", docxParts(), []byte("vba")), "http://example.invalid/x").zip(t))
	ck := guardCheck(t, c, after, prior)
	finding(t, ck, docs.AddedMacros, "")
	l := finding(t, ck, docs.AddedLinks, "")
	if !strings.Contains(strings.Join(l.Items, " "), "example.invalid") {
		t.Fatalf("links: %+v", l)
	}
}

func TestGuardSlidesAndSpeakerNotes(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "check", `FAKE_REPLY={"ok":true}`)
	deck := pptxParts()
	withNotes := deck.set("ppt/slides/_rels/slide2.xml.rels", rels(rel("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"), rel("rN", "notesSlide", "../notesSlides/notesSlide1.xml"))).
		set("ppt/notesSlides/notesSlide1.xml", []byte(xmlHead+`<p:notes xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"/>`))
	prior := before(t, "deck.pptx", withNotes.zip(t))
	// Slide 2 deleted, with its notes.
	pres := strings.Replace(string(deck.get("ppt/presentation.xml")), `<p:sldId id="257" r:id="rId4"/>`, "", 1)
	after := r.write(t, "deck.pptx", deck.set("ppt/presentation.xml", []byte(pres)).zip(t))
	ck := guardCheck(t, c, after, prior)
	s := finding(t, ck, docs.Dropped, docs.FeatureSlides)
	if s.Items[0] != "slide 2" {
		t.Fatalf("slides: %+v", s)
	}
	finding(t, ck, docs.Dropped, docs.FeatureNotes)
	sh := finding(t, ck, docs.Dropped, docs.FeatureShapes)
	if !strings.Contains(sh.Items[0], `"Title 1" on slide 2`) {
		t.Fatalf("shapes: %+v", sh)
	}
}

func TestGuardRealEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	c := realClient(t, r)
	cells := `<row r="1"><c r="A1"><v>2</v></c><c r="B1"><v>3</v></c></row>` +
		`<row r="2"><c r="A2"><f>A1+B1</f><v>99</v></c>` + // stale
		`<c r="B2"><f>A1*10</f></c>` + // empty, as openpyxl leaves it
		`<c r="C2"><f>NOSUCHFN(A1)</f><v>7</v></c>` + // BetterOffice keeps 7, IronCalc #NAME?
		`<c r="D2"><f>Rate*2</f><v>4</v></c>` + // right, through a defined name
		`<c r="E2" t="str"><f>"x"&amp;A1</f><v>x2</v></c></row>`
	prior := before(t, "real.xlsx", richWorkbook(strings.NewReplacer(`<f>A1*10</f>`, `<f>A1*10</f><v>20</v>`, `NOSUCHFN(A1)`, `A1+5`).Replace(cells), true).zip(t))
	after := r.write(t, "real.xlsx", richWorkbook(cells, false).zip(t))
	start := time.Now()
	ck := guardCheck(t, c, after, prior)
	t.Logf("check of a small workbook: %s\n%s", time.Since(start).Round(time.Millisecond), show(ck))
	if !ck.Opens || !ck.Reopened || ck.Formulas != 5 {
		t.Fatalf("opens %v, reopened %v, formulas %d", ck.Opens, ck.Reopened, ck.Formulas)
	}
	finding(t, ck, docs.Dropped, docs.FeatureComments)
	if f := finding(t, ck, docs.StaleValues, ""); f.Count != 1 || !strings.Contains(f.Items[0], `"Sheet1!A2" holds 99, should be 5`) {
		t.Fatalf("stale: %+v", f)
	}
	if f := finding(t, ck, docs.EmptyValues, ""); f.Count != 1 || f.Items[0] != `"Sheet1!B2"` {
		t.Fatalf("empty: %+v", f)
	}
	if f := finding(t, ck, docs.Disagreement, ""); f.Count != 1 || !strings.Contains(f.Items[0], `"Sheet1!C2": BetterOffice 7, IronCalc #NAME?`) {
		t.Fatalf("disagreement: %+v", f)
	}

	for _, format := range []string{"docx", "pptx"} {
		start := time.Now()
		doc := r.write(t, "real."+format, base(format).zip(t))
		ck := guardCheck(t, c, doc, before(t, "real."+format, base(format).zip(t)))
		t.Logf("check of a small %s: %s", format, time.Since(start).Round(time.Millisecond))
		if !ck.Opens || len(ck.Findings) != 0 {
			t.Fatalf("%s: %s", format, show(ck))
		}
	}
}
