package docs_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// A tracked insertion is a whole paragraph a reviewer can reject: its text and
// its paragraph mark are both marked as inserted by its author, so rejecting
// every change gives the document back as it was. This is what a model wrote a
// redline's XML by hand for.
func TestEditInsertsATrackedParagraph(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	before := richDocx().zip(t)
	e := editDoc(t, "report.docx", before,
		`{"op":"replace","at":"p3","find":"2025","with":"2026","tracked":true,"author":"Counsel"}`,
		`{"op":"insert","after":"p3","text":"A clause both sides agreed.","tracked":true,"author":"Counsel"}`)
	if got := e.after["p4"]; got != "A clause both sides agreed." {
		t.Fatalf("p4 is %q", got)
	}
	onlyChanged(t, e.partsBefore, e.partsAft, "word/document.xml")
	doc := e.partsAft["word/document.xml"]
	s := string(doc)
	i := strings.Index(s, "A clause both sides agreed.")
	start := strings.LastIndex(s[:i], "<w:p ")
	if k := strings.LastIndex(s[:i], "<w:p>"); k > start {
		start = k
	}
	para := s[start : i+strings.Index(s[i:], "</w:p>")]
	if !strings.Contains(para, `<w:rPr><w:ins `) || strings.Count(para, `w:author="Counsel"`) < 2 {
		t.Fatalf("the paragraph and its mark aren't both an insertion by Counsel: %s", para)
	}
	if strings.ContainsAny(s, "") {
		t.Fatal("the engine's marker is left in the document")
	}
	seen := map[string]bool{}
	for _, id := range revisionIDs(t, doc) {
		if seen[id] {
			t.Fatalf("revision id %s is used twice", id)
		}
		seen[id] = true
	}
	accepted := paragraphsAfter(t, doc, true)
	if !contains(accepted, "A clause both sides agreed.") || !contains(accepted, "The 2026 plan stays as it is.") {
		t.Fatalf("accepting gives %q", accepted)
	}
	var rejected []string
	for _, p := range paragraphsAfter(t, doc, false) {
		if p != "" {
			rejected = append(rejected, p)
		}
	}
	var original []string
	for _, p := range paragraphsAfter(t, partOf(t, before, "word/document.xml"), true) {
		if p != "" {
			original = append(original, p)
		}
	}
	if strings.Join(rejected, "\n") != strings.Join(original, "\n") {
		t.Fatalf("rejecting gives %q, not the document as it was, %q", rejected, original)
	}

	// An author without tracked is a mistake, and so is the engine's marker.
	r := newRig(t)
	svc, ss := newService(t, r, true)
	path := put(t, r.project, "report.docx", before)
	v := view(t, svc, ss, path)
	for edit, want := range map[string]string{
		`{"op":"insert","after":"p3","text":"x","author":"Counsel"}`: `"author" only with "tracked":true`,
		`{"op":"insert","after":"p3","text":"x0"}`:                 "U+E000",
	} {
		rep := call(t, svc, ss, docwire.CLIRequest{Verb: "edit", Files: []string{"report.docx"}, Hash: v.Hash, Edits: raws(edit)})
		if rep.Exit == 0 || !strings.Contains(rep.Error, want) {
			t.Errorf("%s: exit %d, %q", edit, rep.Exit, rep.Error)
		}
	}
}

// add-slide takes a layout by the name PowerPoint shows, and gives the new
// slide that layout's placeholders, which the view lists as empty and set-text
// fills. set-text also replaces all of a shape's text, a line a paragraph.
func TestEditAddsASlideAndSetsItsText(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, "deck.pptx", richPptx().zip(t))
	v := view(t, svc, s, path)
	rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash,
		Edits: raws(`{"op":"add-slide","after":"s3","layout":"Title"}`, `{"op":"set-text","at":"s1.sp3","text":"First line\nSecond line"}`)})
	if rep.Exit != 0 {
		t.Fatalf("edit: %s", rep.Error)
	}
	v = view(t, svc, s, path)
	if it := itemAt(v, "s4.sp2"); it == nil || it.Kind != "placeholder" || it.Style != "Title 1, empty placeholder" {
		t.Fatalf("the new slide's title placeholder isn't listed as empty: %+v", v.Items)
	}
	if got := texts(v)["s1.sp3"]; got != "First line\nSecond line" {
		t.Fatalf("s1.sp3 is %q", got)
	}
	rep = call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash,
		Edits: raws(`{"op":"set-text","at":"s4.sp2","text":"Next steps"}`)})
	if rep.Exit != 0 {
		t.Fatalf("set-text on the placeholder: %s", rep.Error)
	}
	after := texts(view(t, svc, s, path))
	if after["s4.sp2"] != "Next steps" || after["s1.sp2"] != "Opening" || after["s3.sp2"] != "Closing" {
		t.Fatalf("after set-text: %v", after)
	}

	v = view(t, svc, s, path)
	for edit, want := range map[string]string{
		`{"op":"add-slide","after":"s1","layout":"No such layout"}`: "no layout of that name",
		`{"op":"set-text","at":"s1","text":"x"}`:                    "names a shape",
		`{"op":"set-text","at":"s1.sp3","text":"a\u0007b"}`:         "control characters",
	} {
		rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash, Edits: raws(edit)})
		if rep.Exit == 0 || !strings.Contains(rep.Error, want) {
			t.Errorf("%s: exit %d, %q", edit, rep.Exit, rep.Error)
		}
	}
}

// chartPptx is richPptx with a column chart on its second slide, sp4, whose
// data is one series in the embedded workbook's Notes sheet: labels in C2:C4,
// the name in D1 and the values in D2:D4.
func chartPptx(t *testing.T) []byte {
	const c = `xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="` + nsRel + `"`
	pts := func(vs ...string) string {
		var b strings.Builder
		for i, v := range vs {
			b.WriteString(`<c:pt idx="` + string(rune('0'+i)) + `"><c:v>` + v + `</c:v></c:pt>`)
		}
		return b.String()
	}
	chart := xmlHead + `<c:chartSpace ` + c + `><c:chart><c:plotArea><c:layout/><c:barChart><c:barDir val="col"/><c:grouping val="clustered"/>` +
		`<c:ser><c:idx val="0"/><c:order val="0"/><c:tx><c:strRef><c:f>Notes!$D$1</c:f><c:strCache><c:ptCount val="1"/>` + pts("Signups") + `</c:strCache></c:strRef></c:tx>` +
		`<c:cat><c:strRef><c:f>Notes!$C$2:$C$4</c:f><c:strCache><c:ptCount val="3"/>` + pts("Apr", "May", "Jun") + `</c:strCache></c:strRef></c:cat>` +
		`<c:val><c:numRef><c:f>Notes!$D$2:$D$4</c:f><c:numCache><c:formatCode>General</c:formatCode><c:ptCount val="3"/>` + pts("10", "20", "30") + `</c:numCache></c:numRef></c:val></c:ser>` +
		`<c:axId val="1"/><c:axId val="2"/></c:barChart><c:catAx><c:axId val="1"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="b"/><c:crossAx val="2"/></c:catAx>` +
		`<c:valAx><c:axId val="2"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="l"/><c:crossAx val="1"/></c:valAx></c:plotArea></c:chart><c:externalData r:id="rId1"/></c:chartSpace>`
	frame := `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="4" name="Chart 3"/><p:cNvGraphicFramePr/><p:nvPr/></p:nvGraphicFramePr>` +
		`<p:xfrm><a:off x="457200" y="1600200"/><a:ext cx="8229600" cy="4525963"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/chart">` +
		`<c:chart xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" r:id="rId2"/></a:graphicData></a:graphic></p:graphicFrame>`
	p := richPptx()
	p = p.set("ppt/slides/slide2.xml", []byte(strings.Replace(string(p.get("ppt/slides/slide2.xml")), "</p:spTree>", frame+"</p:spTree>", 1)))
	p = p.set("ppt/slides/_rels/slide2.xml.rels", rels(rel("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"), rel("rId2", "chart", "../charts/chart1.xml")))
	p = p.set("ppt/charts/chart1.xml", []byte(chart))
	p = p.set("ppt/charts/_rels/chart1.xml.rels", rels(rel("rId1", "package", "../embeddings/Microsoft_Excel_Sheet1.xlsx")))
	p = p.set("ppt/embeddings/Microsoft_Excel_Sheet1.xlsx", richXlsx().zip(t))
	p = p.set("[Content_Types].xml", []byte(strings.Replace(string(p.get("[Content_Types].xml")), "</Types>",
		`<Default Extension="xlsx" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"/>`+
			`<Override PartName="/ppt/charts/chart1.xml" ContentType="application/vnd.openxmlformats-officedocument.drawingml.chart+xml"/></Types>`, 1)))
	return p.zip(t)
}

// chart gives a chart new data: the values it keeps with it, which a viewer
// draws and the view shows, and the cells of its embedded workbook, which
// PowerPoint edits it from. Its references grow with the categories.
func TestEditChangesAChartsData(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, "deck.pptx", chartPptx(t))
	v := view(t, svc, s, path)
	if it := itemAt(v, "s2.sp4"); it == nil || it.Kind != "chart" || texts(v)["s2.sp4"] != "column chart\ncategories: Apr | May | Jun\nSignups: 10 | 20 | 30" {
		t.Fatalf("the view doesn't show the chart: %+v", v.Items)
	}
	before := parts(t, path)
	rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash,
		Edits: raws(`{"op":"chart","at":"s2.sp4","categories":["Jul","Aug","Sep","Oct"],"series":[{"name":"Sign-ups","values":[40,50,60,70.5]}]}`)})
	if rep.Exit != 0 {
		t.Fatalf("edit: %s", rep.Error)
	}
	if !strings.Contains(rep.Stdout, "  chart at s2.sp4: 1 change\n") {
		t.Errorf("the reply doesn't name the chart: %s", rep.Stdout)
	}
	v = view(t, svc, s, path)
	if got := texts(v)["s2.sp4"]; got != "column chart\ncategories: Jul | Aug | Sep | Oct\nSign-ups: 40 | 50 | 60 | 70.5" {
		t.Fatalf("after the edit the view shows %q", got)
	}
	after := parts(t, path)
	onlyChanged(t, before, after, "ppt/charts/chart1.xml", "ppt/embeddings/Microsoft_Excel_Sheet1.xlsx", "docProps/")
	chart := string(after["ppt/charts/chart1.xml"])
	for _, want := range []string{"<c:f>Notes!$C$2:$C$5</c:f>", "<c:f>Notes!$D$2:$D$5</c:f>", "<c:f>Notes!$D$1</c:f>", `<c:ptCount val="4"/>`} {
		if !strings.Contains(chart, want) {
			t.Errorf("the chart has no %s: %s", want, chart)
		}
	}
	book := unzipped(t, after["ppt/embeddings/Microsoft_Excel_Sheet1.xlsx"])
	var notes string
	for name, b := range book {
		if strings.HasPrefix(name, "xl/") {
			notes += string(b)
		}
	}
	for _, want := range []string{">Jul<", ">Oct<", ">Sign-ups<", ">70.5<", ">The total was 60<"} {
		if !strings.Contains(notes, want) {
			t.Errorf("the embedded workbook has no %s", want)
		}
	}

	v = view(t, svc, s, path)
	for edit, want := range map[string]string{
		`{"op":"chart","at":"s2.sp4","categories":["a"],"series":[{"values":[1]},{"values":[2]}]}`: "different number of series",
		`{"op":"chart","at":"s2.sp4","categories":["a","b"],"series":[{"values":[1]}]}`:            "1 values for 2 categories",
		`{"op":"chart","at":"s2.sp3","categories":["a"],"series":[{"values":[1]}]}`:                "isn't a chart",
	} {
		rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash, Edits: raws(edit)})
		if rep.Exit == 0 || !strings.Contains(rep.Error, want) {
			t.Errorf("%s: exit %d, %q", edit, rep.Exit, rep.Error)
		}
	}
}

func itemAt(v docs.View, anchor string) *docs.ViewItem {
	for i := range v.Items {
		if v.Items[i].Anchor == anchor {
			return &v.Items[i]
		}
	}
	return nil
}

func raws(edits ...string) []json.RawMessage {
	var out []json.RawMessage
	for _, e := range edits {
		out = append(out, json.RawMessage(e))
	}
	return out
}

func partOf(t *testing.T, pkgBytes []byte, name string) []byte {
	t.Helper()
	return unzipped(t, pkgBytes)[name]
}

func unzipped(t *testing.T, b []byte) map[string][]byte {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name], _ = io.ReadAll(r)
		r.Close()
	}
	return out
}

// A table has an anchor of its own in the view, and a replace there changes the
// one cell that holds the words, in that cell's formatting. set-text can't set a
// table's text whole, and says so.
func TestEditReplacesTextInATable(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	cell := func(text string) string {
		return `<a:tc><a:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="1800"/><a:t>` + text + `</a:t></a:r></a:p></a:txBody><a:tcPr/></a:tc>`
	}
	frame := `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="4" name="Table 3"/><p:cNvGraphicFramePr><a:graphicFrameLocks noGrp="1"/></p:cNvGraphicFramePr><p:nvPr/></p:nvGraphicFramePr>` +
		`<p:xfrm><a:off x="457200" y="3000000"/><a:ext cx="6000000" cy="740000"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table">` +
		`<a:tbl><a:tblPr firstRow="1"/><a:tblGrid><a:gridCol w="3000000"/><a:gridCol w="3000000"/></a:tblGrid>` +
		`<a:tr h="370000">` + cell("Metric") + cell("Q2") + `</a:tr><a:tr h="370000">` + cell("Users") + cell("41,200") + `</a:tr>` +
		`</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`
	p := richPptx()
	p = p.set("ppt/slides/slide2.xml", []byte(strings.Replace(string(p.get("ppt/slides/slide2.xml")), "</p:spTree>", frame+"</p:spTree>", 1)))
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, "deck.pptx", p.zip(t))
	v := view(t, svc, s, path)
	if itemAt(v, "s2.sp4") == nil {
		t.Fatalf("the view gives the table no anchor: %+v", v.Items)
	}
	rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash,
		Edits: raws(`{"op":"replace","at":"s2.sp4","find":"41,200","with":"44,900"}`)})
	if rep.Exit != 0 {
		t.Fatalf("edit: %s", rep.Error)
	}
	slide := string(parts(t, path)["ppt/slides/slide2.xml"])
	if !strings.Contains(slide, `<a:rPr lang="en-US" sz="1800"/><a:t>44,900</a:t>`) || strings.Contains(slide, "41,200") {
		t.Fatalf("the cell isn't 44,900 in its own formatting: %s", slide)
	}
	v = view(t, svc, s, path)
	rep = call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"deck.pptx"}, Hash: v.Hash,
		Edits: raws(`{"op":"set-text","at":"s2.sp4","text":"x"}`)})
	if rep.Exit == 0 || !strings.Contains(rep.Error, "is a table") {
		t.Fatalf("set-text on a table: exit %d, %q", rep.Exit, rep.Error)
	}
}
