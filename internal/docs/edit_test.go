package docs_test

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// Every edit omni doc offers, against the real engine in the real sandbox, on
// documents made from nothing. Each checks that the edit landed where its anchor
// says, that the formatting around it held, and that nothing else changed: no
// other item of the view, and no part of the package the edit had no business in.

// editDoc reads a document, makes edits against its view's hash and returns
// the views and packages before and after.
type edited struct {
	before, after         map[string]string
	partsBefore, partsAft map[string][]byte
	reply                 docwire.CLIReply
	path                  string
}

func editDoc(t *testing.T, name string, data []byte, edits ...string) edited {
	t.Helper()
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, name, data)
	v := view(t, svc, s, path)
	e := edited{before: texts(v), partsBefore: parts(t, path), path: path}
	var raw []json.RawMessage
	for _, x := range edits {
		raw = append(raw, json.RawMessage(x))
	}
	e.reply = call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{name}, Hash: v.Hash, Edits: raw})
	if e.reply.Exit != 0 {
		t.Fatalf("edit: exit %d: %s", e.reply.Exit, e.reply.Error)
	}
	e.after = texts(view(t, svc, s, path))
	e.partsAft = parts(t, path)
	return e
}

// runOf is the run properties of the run holding text in a Word part.
func runOf(t *testing.T, part []byte, text string) string {
	t.Helper()
	runs := regexp.MustCompile(`(?s)<w:r>(.*?)</w:r>`).FindAllSubmatch(part, -1)
	for _, r := range runs {
		if strings.Contains(string(r[1]), ">"+text+"<") {
			if m := regexp.MustCompile(`(?s)<w:rPr>(.*?)</w:rPr>`).FindSubmatch(r[1]); m != nil {
				return string(m[1])
			}
			return ""
		}
	}
	t.Fatalf("no run holds %q in %s", text, part)
	return ""
}

func TestEditReplacesTextInItsParagraphAndKeepsItsFormatting(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	// "2025" is in p2, p3, p5 and the footer; the edit names p3 only.
	e := editDoc(t, "report.docx", richDocx().zip(t), `{"op":"replace","at":"p3","find":"2025","with":"2026"}`)
	if got := e.after["p3"]; got != "The 2026 plan stays as it is." {
		t.Fatalf("p3 is %q", got)
	}
	sameItems(t, e.before, e.after, "p3")
	onlyChanged(t, e.partsBefore, e.partsAft, "word/document.xml")
	if !strings.Contains(string(e.partsAft["word/footer1.xml"]), "Footer 2025 text") {
		t.Fatal("the footer changed")
	}

	// In a paragraph of three runs, the bold red one keeps bold and red, and the
	// italic ones stay italic.
	e = editDoc(t, "report.docx", richDocx().zip(t), `{"op":"replace","at":"p2","find":"2025","with":"2027"}`)
	if got := e.after["p2"]; got != "Revenue grew in 2027 across every region." {
		t.Fatalf("p2 is %q", got)
	}
	sameItems(t, e.before, e.after, "p2")
	onlyChanged(t, e.partsBefore, e.partsAft, "word/document.xml")
	doc := e.partsAft["word/document.xml"]
	if rpr := runOf(t, doc, "2027"); !strings.Contains(rpr, "<w:b") || !strings.Contains(rpr, `C00000`) || strings.Contains(rpr, "<w:i") {
		t.Fatalf("the replaced run's formatting is %s", rpr)
	}
	if rpr := runOf(t, doc, "Revenue grew in "); !strings.Contains(rpr, "<w:i") || strings.Contains(rpr, "<w:b") {
		t.Fatalf("the run before it is now %s", rpr)
	}
}

func TestEditInsertsAParagraphInAStyle(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "report.docx", richDocx().zip(t), `{"op":"insert","after":"p3","text":"A new section","style":"Heading2"}`)
	// The new paragraph is p4, and every one after it moves down by one.
	if got := e.after["p4"]; got != "A new section" {
		t.Fatalf("p4 is %q", got)
	}
	shifted := map[string]string{}
	for anchor, text := range e.before {
		var n int
		if _, err := fmt.Sscanf(anchor, "p%d", &n); err == nil && n >= 4 {
			anchor = fmt.Sprintf("p%d", n+1)
		}
		shifted[anchor] = text
	}
	sameItems(t, shifted, e.after, "p4")
	onlyChanged(t, e.partsBefore, e.partsAft, "word/document.xml")
	doc := string(e.partsAft["word/document.xml"])
	i := strings.Index(doc, "A new section")
	start := strings.LastIndex(doc[:i], "<w:p")
	if !strings.Contains(doc[start:i], `<w:pStyle w:val="Heading2"/>`) {
		t.Fatalf("the new paragraph isn't in Heading2: %s", doc[start:i])
	}
	if strings.Index(doc, wordP3) > i {
		t.Fatal("the new paragraph isn't after p3")
	}
}

func TestEditTrackedChangeAcceptsAndRejectsWithUniqueIDs(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "report.docx", richDocx().zip(t),
		`{"op":"replace","at":"p3","find":"2025","with":"2026","tracked":true,"author":"Reviewer"}`,
		`{"op":"replace","at":"p6","find":"Closing","with":"Final","tracked":true}`)
	onlyChanged(t, e.partsBefore, e.partsAft, "word/document.xml")
	doc := e.partsAft["word/document.xml"]
	ids := revisionIDs(t, doc)
	if len(ids) < 4 {
		t.Fatalf("expected an insertion and a deletion per edit, got ids %v", ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("revision id %s is used twice: %v", id, ids)
		}
		seen[id] = true
	}
	if !strings.Contains(string(doc), `w:author="Reviewer"`) {
		t.Fatal("the change isn't signed")
	}
	accepted, rejected := paragraphsAfter(t, doc, true), paragraphsAfter(t, doc, false)
	if !contains(accepted, "The 2026 plan stays as it is.") || !contains(accepted, "Final words.") {
		t.Fatalf("accepting gives %q", accepted)
	}
	if !contains(rejected, wordP3) || !contains(rejected, "Closing words.") {
		t.Fatalf("rejecting gives %q", rejected)
	}
	for _, p := range []string{wordP2, "Cell one", "Cell two 2025", "Quarterly report"} {
		if !contains(accepted, p) || !contains(rejected, p) {
			t.Fatalf("%q is gone after accepting or rejecting", p)
		}
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// revisionIDs are the ids of every insertion and deletion in a part.
func revisionIDs(t *testing.T, part []byte) []string {
	t.Helper()
	var ids []string
	for _, m := range regexp.MustCompile(`<w:(?:ins|del)\b[^>]*\bw:id="([^"]*)"`).FindAllSubmatch(part, -1) {
		ids = append(ids, string(m[1]))
	}
	return ids
}

// paragraphsAfter is each body paragraph's text once every tracked change is
// accepted, or every one rejected, as Word would.
func paragraphsAfter(t *testing.T, part []byte, accept bool) []string {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(string(part)))
	var (
		out  []string
		cur  strings.Builder
		ins  int
		del  int
		text bool
	)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch x := tok.(type) {
		case xml.StartElement:
			switch x.Name.Local {
			case "p":
				cur.Reset()
			case "ins":
				ins++
			case "del":
				del++
			case "t", "delText":
				text = true
			}
		case xml.EndElement:
			switch x.Name.Local {
			case "p":
				out = append(out, cur.String())
			case "ins":
				ins--
			case "del":
				del--
			case "t", "delText":
				text = false
			}
		case xml.CharData:
			if !text {
				continue
			}
			if accept && del == 0 || !accept && ins == 0 {
				cur.Write(x)
			}
		}
	}
	return out
}

func TestEditCommentsOnTextInItsParagraph(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "report.docx", richDocx().zip(t), `{"op":"comment","at":"p5","find":"2025","text":"Check this year","author":"Reviewer"}`)
	// The view shows the comment, and on the paragraph it names; nothing else moved.
	var comment string
	for anchor, text := range e.after {
		if strings.HasPrefix(anchor, "comment") {
			comment = anchor
			if !strings.Contains(text, "Check this year") {
				t.Fatalf("%s says %q", anchor, text)
			}
		}
	}
	if comment == "" {
		t.Fatalf("no comment in the view: %v", e.after)
	}
	sameItems(t, e.before, e.after, comment)
	onlyChanged(t, e.partsBefore, e.partsAft, "word/document.xml", "word/comments.xml", "word/commentsExtended.xml", "word/commentsIds.xml",
		"word/commentsExtensible.xml", "word/_rels/document.xml.rels", "[Content_Types].xml")
	doc := string(e.partsAft["word/document.xml"])
	start, end := strings.Index(doc, "commentRangeStart"), strings.Index(doc, "commentRangeEnd")
	if start < 0 || end < start || !strings.Contains(doc[start:end], "2025") || strings.Contains(doc[start:end], "Cell one") {
		t.Fatalf("the comment doesn't cover the text in p5: %s", doc[max(0, start-200):min(len(doc), end+50)])
	}
}

// A replace that names a paragraph the text isn't in, or is in twice, changes
// nothing and says why; a stale hash says to read again.
func TestEditRefusesWhatCouldLandInTheWrongPlace(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	data := richDocx().zip(t)
	path := put(t, r.project, "report.docx", data)
	v := view(t, svc, s, path)
	for _, c := range []struct{ edit, want string }{
		{`{"op":"replace","at":"p1","find":"2025","with":"x"}`, "isn't in p1"},
		{`{"op":"replace","at":"p4","find":"Cell","with":"x"}`, ""},
		{`{"op":"replace","at":"p99","find":"x","with":"y"}`, "no p99"},
		{`{"op":"replace","at":"footer1.p1","find":"2025","with":"y"}`, "body paragraph"},
		{`{"op":"set","at":"Sheet1!A1","value":1}`, "workbook"},
	} {
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: v.Hash, Edits: []json.RawMessage{json.RawMessage(c.edit)}})
		if c.want == "" {
			if reply.Exit != 0 {
				t.Fatalf("%s: %s", c.edit, reply.Error)
			}
			// That one landed; put the file back.
			put(t, r.project, "report.docx", data)
			continue
		}
		if reply.Exit == 0 || !strings.Contains(reply.Error, c.want) {
			t.Fatalf("%s: exit %d, %q", c.edit, reply.Exit, reply.Error)
		}
	}
	// Twice in one paragraph.
	twice := richDocx()
	twice = twice.set("word/document.xml", []byte(strings.Replace(string(twice.get("word/document.xml")), wordP3, "2025 and 2025 again.", 1)))
	put(t, r.project, "twice.docx", twice.zip(t))
	tv := view(t, svc, s, r.project+"/twice.docx")
	reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"twice.docx"}, Hash: tv.Hash, Edits: []json.RawMessage{json.RawMessage(`{"op":"replace","at":"p3","find":"2025","with":"x"}`)}})
	if reply.Exit == 0 || !strings.Contains(reply.Error, "2 times") {
		t.Fatalf("twice: exit %d, %q", reply.Exit, reply.Error)
	}
	// Stale: the file changed after the view.
	put(t, r.project, "report.docx", append(data[:len(data):len(data)], 0))
	reply = call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: v.Hash, Edits: []json.RawMessage{json.RawMessage(`{"op":"replace","at":"p3","find":"2025","with":"x"}`)}})
	if reply.Exit == 0 || !strings.Contains(reply.Error, "Read the document again") {
		t.Fatalf("stale: exit %d, %q", reply.Exit, reply.Error)
	}
}

// cellXML is a cell's element in a sheet part.
func cellXML(t *testing.T, sheet []byte, ref string) string {
	t.Helper()
	m := regexp.MustCompile(`<c r="` + ref + `"[^>]*?(?:/>|>.*?</c>)`).Find(sheet)
	if m == nil {
		t.Fatalf("no cell %s in %s", ref, sheet)
	}
	return string(m)
}

// cached is a cell's cached value.
func cached(t *testing.T, sheet []byte, ref string) string {
	t.Helper()
	c := cellXML(t, sheet, ref)
	m := regexp.MustCompile(`<v>([^<]*)</v>`).FindStringSubmatch(c)
	if m == nil {
		t.Fatalf("%s has no cached value: %s", ref, c)
	}
	return m[1]
}

// everyFormulaCached fails if any formula in a workbook has no cached value.
func everyFormulaCached(t *testing.T, p map[string][]byte) {
	t.Helper()
	for name, b := range p {
		if !strings.HasPrefix(name, "xl/worksheets/sheet") {
			continue
		}
		for _, c := range regexp.MustCompile(`(?s)<c [^>]*?(?:/>|>.*?</c>)`).FindAll(b, -1) {
			if strings.Contains(string(c), "<f") && !strings.Contains(string(c), "<v>") {
				t.Errorf("%s: a formula with no cached value: %s", name, c)
			}
		}
	}
}

func TestEditWritesValuesAndFormulasAndRecalculates(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "model.xlsx", richXlsx().zip(t), `{"op":"set","at":"Inputs!B2","value":25}`)
	sheet := e.partsAft["xl/worksheets/sheet1.xml"]
	// The input, the sum and what doubles it, and the other sheet's reference to
	// the sum, are all calculated again; nothing comes back empty.
	for ref, want := range map[string]string{"B2": "25", "B4": "65", "B5": "130"} {
		if got := cached(t, sheet, ref); got != want {
			t.Errorf("Inputs!%s is %s, want %s", ref, got, want)
		}
	}
	if got := cached(t, e.partsAft["xl/worksheets/sheet2.xml"], "A2"); got != "65" {
		t.Errorf("Notes!A2 is %s, want 65", got)
	}
	everyFormulaCached(t, e.partsAft)
	// The cell keeps its style: bold, two decimals.
	if c := cellXML(t, sheet, "B2"); !strings.Contains(c, `s="1"`) {
		t.Errorf("B2 lost its style: %s", c)
	}
	if !strings.Contains(e.after["'Notes'!1:1"]+e.after["Notes!1:1"], "The total was 60") {
		t.Errorf("Notes' text changed: %v", e.after)
	}
	// Only the sheets' cells move: row 2 for the input, and the formulas' values.
	for anchor, text := range e.before {
		if anchor == "Inputs!2:2" || anchor == "Inputs!4:4" || anchor == "Inputs!5:5" || anchor == "Notes!2:2" {
			continue
		}
		if e.after[anchor] != text {
			t.Errorf("%s changed from %q to %q", anchor, text, e.after[anchor])
		}
	}

	// A formula, in a new cell.
	e = editDoc(t, "model.xlsx", richXlsx().zip(t), `{"op":"set","at":"Inputs!C1:C2","formulas":[["=B1*3"],["=SUM(B1:B2)"]]}`)
	sheet = e.partsAft["xl/worksheets/sheet1.xml"]
	if got := cached(t, sheet, "C1"); got != "30" {
		t.Errorf("C1 is %s", got)
	}
	if got := cached(t, sheet, "C2"); got != "30" {
		t.Errorf("C2 is %s", got)
	}
	if c := cellXML(t, sheet, "C1"); !strings.Contains(c, "<f>B1*3</f>") {
		t.Errorf("C1 is %s", c)
	}
	everyFormulaCached(t, e.partsAft)
	if got := cached(t, sheet, "B4"); got != "60" {
		t.Errorf("B4 changed to %s", got)
	}
}

// cellFormat is the number format a cell's style gives it, by the style's
// numFmtId: a pattern of the workbook's own, or the id of a built-in one.
func cellFormat(t *testing.T, p map[string][]byte, sheet, ref string) (format, font string) {
	t.Helper()
	s := "0"
	if m := regexp.MustCompile(` s="(\d+)"`).FindStringSubmatch(cellXML(t, p[sheet], ref)); m != nil {
		s = m[1]
	}
	styles := string(p["xl/styles.xml"])
	xfs := regexp.MustCompile(`(?s)<cellXfs[^>]*>(.*?)</cellXfs>`).FindStringSubmatch(styles)
	if xfs == nil {
		t.Fatalf("no cellXfs: %s", styles)
	}
	all := regexp.MustCompile(`<xf [^>]*`).FindAllString(xfs[1], -1)
	var n int
	fmt.Sscan(s, &n)
	if n >= len(all) {
		t.Fatalf("%s has style %d of %d", ref, n, len(all))
	}
	attr := func(name string) string {
		m := regexp.MustCompile(` ` + name + `="(\d+)"`).FindStringSubmatch(all[n])
		if m == nil {
			return "0"
		}
		return m[1]
	}
	id := attr("numFmtId")
	if m := regexp.MustCompile(`<numFmt numFmtId="` + id + `" formatCode="([^"]*)"`).FindStringSubmatch(styles); m != nil {
		return strings.ReplaceAll(m[1], "&quot;", `"`), attr("fontId")
	}
	return "builtin " + id, attr("fontId")
}

// format gives cells a number format and nothing else: the values, the formulas,
// the rest of each cell's style and every other sheet stay as they were. This is
// what a model reached for openpyxl for, which drops a workbook's formats.
func TestEditSetsANumberFormat(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "model.xlsx", richXlsx().zip(t),
		`{"op":"set","at":"Inputs!C1:C2","values":[[1234.5],[45000]]}`,
		`{"op":"format","at":"Inputs!C1","number":"#,##0.00"}`,
		`{"op":"format","at":"Inputs!C2","number":"yyyy-mm-dd"}`,
		`{"op":"format","at":"Inputs!b1:b4","number":"\"$\"#,##0"}`,
		`{"op":"format","at":"Inputs!D1:D3","number":"0.0%"}`)
	for _, want := range []string{"format at Inputs!C1: 1 change\n", "format at Inputs!B1:B4: 4 changes\n", "format at Inputs!D1:D3: 3 changes\n"} {
		if !strings.Contains(e.reply.Stdout, want) {
			t.Errorf("the reply doesn't say %q: %s", want, e.reply.Stdout)
		}
	}
	const sheet = "xl/worksheets/sheet1.xml"
	for ref, want := range map[string][2]string{
		"C1": {"#,##0.00", "0"}, "C2": {"yyyy-mm-dd", "0"}, "D1": {"0.0%", "0"},
		// B1:B4 keep their bold font, the one part of their style not asked about.
		"B1": {`"$"#,##0`, "1"}, "B4": {`"$"#,##0`, "1"},
		// B5 wasn't named.
		"B5": {"builtin 0", "0"},
	} {
		if f, font := cellFormat(t, e.partsAft, sheet, ref); f != want[0] || font != want[1] {
			t.Errorf("Inputs!%s has format %q and font %s, want %q and %s", ref, f, font, want[0], want[1])
		}
	}
	// The values and formulas are the ones there were.
	for ref, want := range map[string]string{"B1": "10", "B4": "60", "B5": "120", "C1": "1234.5", "C2": "45000"} {
		if got := cached(t, e.partsAft[sheet], ref); got != want {
			t.Errorf("Inputs!%s is %s, want %s", ref, got, want)
		}
	}
	if c := cellXML(t, e.partsAft[sheet], "B4"); !strings.Contains(c, "<f>SUM(B1:B3)</f>") {
		t.Errorf("B4 lost its formula: %s", c)
	}
	everyFormulaCached(t, e.partsAft)
	if string(e.partsAft["xl/worksheets/sheet2.xml"]) != string(e.partsBefore["xl/worksheets/sheet2.xml"]) {
		t.Errorf("Notes changed:\n%s\n%s", e.partsBefore["xl/worksheets/sheet2.xml"], e.partsAft["xl/worksheets/sheet2.xml"])
	}
}

// A sheet protected against formatting cells refuses a format, and says so.
func TestEditRefusesToFormatAProtectedSheet(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	wb := richXlsx()
	wb = wb.set("xl/worksheets/sheet1.xml", []byte(strings.Replace(string(wb.get("xl/worksheets/sheet1.xml")), "</sheetData>", `</sheetData><sheetProtection sheet="1"/>`, 1)))
	data := wb.zip(t)
	path := put(t, r.project, "locked.xlsx", data)
	v := view(t, svc, s, path)
	reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: v.Hash, Edits: []json.RawMessage{json.RawMessage(`{"op":"format","at":"Inputs!B1","number":"0"}`)}})
	if reply.Exit != docwire.ExitFailed || !strings.Contains(reply.Error, "protected") {
		t.Fatalf("exit %d, %q", reply.Exit, reply.Error)
	}
	if got := parts(t, path); string(got["xl/worksheets/sheet1.xml"]) != string(wb.get("xl/worksheets/sheet1.xml")) {
		t.Fatal("the refused edit changed the file")
	}
}

// A workbook saved by a tool that leaves formula values empty, as openpyxl does,
// gets every value back from {"op":"recalculate"}, and omni doc check says so
// before and not after.
func TestRecalculateFillsEmptyFormulaValues(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	wb := richXlsx()
	for _, name := range []string{"xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml"} {
		wb = wb.set(name, regexp.MustCompile(`</f><v>[^<]*</v>`).ReplaceAll(wb.get(name), []byte("</f>")))
	}
	path := put(t, r.project, "stripped.xlsx", wb.zip(t))
	reply := call(t, svc, s, docwire.CLIRequest{Verb: "check", Files: []string{path}})
	if reply.Exit != docwire.ExitFound || !strings.Contains(reply.Stdout, "3 formulas have no cached value") {
		t.Fatalf("check before: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
	v := view(t, svc, s, path)
	reply = call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: v.Hash, Edits: []json.RawMessage{json.RawMessage(`{"op":"recalculate"}`)}})
	if reply.Exit != 0 {
		t.Fatalf("recalculate: %s", reply.Error)
	}
	p := parts(t, path)
	everyFormulaCached(t, p)
	if got := cached(t, p["xl/worksheets/sheet1.xml"], "B5"); got != "120" {
		t.Fatalf("B5 is %s", got)
	}
	reply = call(t, svc, s, docwire.CLIRequest{Verb: "check", Files: []string{path}})
	if reply.Exit != 0 || !strings.Contains(reply.Stdout, "No problems found") || !strings.Contains(reply.Stdout, "For all 3 formulas recalculated") {
		t.Fatalf("check after: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
}

// check names a cached value the engine calculates differently.
func TestCheckFindsAStaleCachedValue(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	wb := richXlsx()
	wb = wb.set("xl/worksheets/sheet1.xml", []byte(strings.Replace(string(wb.get("xl/worksheets/sheet1.xml")), "<f>B4*2</f><v>120</v>", "<f>B4*2</f><v>99</v>", 1)))
	path := put(t, r.project, "stale.xlsx", wb.zip(t))
	reply := call(t, svc, s, docwire.CLIRequest{Verb: "check", Files: []string{path}})
	if reply.Exit != docwire.ExitFound || !strings.Contains(reply.Stdout, "Inputs!B5 =B4*2: the file has 99, the engine calculates 120") {
		t.Fatalf("check: %d %q %q", reply.Exit, reply.Stdout, reply.Error)
	}
}

// shapeRun is the run properties around text in a slide part.
func shapeRun(t *testing.T, part []byte, text string) string {
	t.Helper()
	for _, r := range regexp.MustCompile(`(?s)<a:r>(.*?)</a:r>`).FindAllSubmatch(part, -1) {
		if strings.Contains(string(r[1]), ">"+text+"<") {
			if m := regexp.MustCompile(`(?s)<a:rPr[^>]*?(?:/>|>.*?</a:rPr>)`).Find(r[1]); m != nil {
				return string(m)
			}
			return ""
		}
	}
	t.Fatalf("no run holds %q in %s", text, part)
	return ""
}

func TestEditReplacesSlideTextInOneShape(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	// "2025" is on slides 2 and 3; the edit names slide 2's body.
	e := editDoc(t, "deck.pptx", richPptx().zip(t), `{"op":"replace","at":"s2.sp3","find":"2025","with":"2026"}`)
	if got := e.after["s2.sp3"]; got != "Budget 2026" {
		t.Fatalf("s2.sp3 is %q", got)
	}
	sameItems(t, e.before, e.after, "s2.sp3")
	onlyChanged(t, e.partsBefore, e.partsAft, "ppt/slides/slide2.xml")
	if rpr := shapeRun(t, e.partsAft["ppt/slides/slide2.xml"], "Budget 2026"); !strings.Contains(rpr, `b="1"`) || !strings.Contains(rpr, `sz="2400"`) || !strings.Contains(rpr, "C00000") {
		t.Fatalf("the run's formatting is now %s", rpr)
	}
	// A title, by its slide alone.
	e = editDoc(t, "deck.pptx", richPptx().zip(t), `{"op":"replace","at":"s1","find":"Opening","with":"Welcome"}`)
	if got := e.after["s1.sp2"]; got != "Welcome" {
		t.Fatalf("s1.sp2 is %q", got)
	}
	sameItems(t, e.before, e.after, "s1.sp2")
	onlyChanged(t, e.partsBefore, e.partsAft, "ppt/slides/slide1.xml")
}

// slideTitles are a deck's slides' titles, in order, from its view.
func slideTitles(v map[string]string) []string {
	var out []string
	for i := 1; ; i++ {
		if _, ok := v[fmt.Sprintf("s%d", i)]; !ok {
			return out
		}
		out = append(out, v[fmt.Sprintf("s%d.sp2", i)])
	}
}

// slideParts are a deck's slide parts and their relationships, sorted, whatever
// they are named.
func slideParts(p map[string][]byte) []string {
	var out []string
	for name, b := range p {
		if strings.HasPrefix(name, "ppt/slides/") {
			out = append(out, string(b))
		}
	}
	sort.Strings(out)
	return out
}

func TestEditAddsDeletesAndMovesSlides(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	// Delete: slide 2 goes with its relationships; the others are as they were.
	e := editDoc(t, "deck.pptx", richPptx().zip(t), `{"op":"delete-slide","at":"s2"}`)
	if got := slideTitles(e.after); strings.Join(got, ",") != "Opening,Closing" {
		t.Fatalf("after delete: %v", got)
	}
	if e.after["s2.sp3"] != e.before["s3.sp3"] {
		t.Fatalf("the last slide changed: %q", e.after["s2.sp3"])
	}
	onlyChanged(t, e.partsBefore, e.partsAft, "ppt/presentation.xml", "ppt/_rels/presentation.xml.rels", "[Content_Types].xml",
		"ppt/slides/slide2.xml", "ppt/slides/_rels/slide2.xml.rels", "docProps/")

	// Move: the first slide goes last. Only the deck's list of slides changes:
	// every slide is as it was, whatever part it is kept in now.
	e = editDoc(t, "deck.pptx", richPptx().zip(t), `{"op":"move-slide","at":"s1","after":"s3"}`)
	if got := slideTitles(e.after); strings.Join(got, ",") != "Plans,Closing,Opening" {
		t.Fatalf("after move: %v", got)
	}
	onlyChanged(t, e.partsBefore, e.partsAft, "ppt/presentation.xml", "ppt/_rels/presentation.xml.rels", "[Content_Types].xml", "ppt/slides/", "docProps/")
	if a, b := slideParts(e.partsBefore), slideParts(e.partsAft); strings.Join(a, "\x00") != strings.Join(b, "\x00") {
		t.Fatal("a slide's own part changed")
	}

	// Move to the start.
	e = editDoc(t, "deck.pptx", richPptx().zip(t), `{"op":"move-slide","at":"s3","after":"start"}`)
	if got := slideTitles(e.after); strings.Join(got, ",") != "Closing,Opening,Plans" {
		t.Fatalf("after move to the start: %v", got)
	}

	// Add: a new slide after the first, in its layout; the others keep their parts.
	e = editDoc(t, "deck.pptx", richPptx().zip(t), `{"op":"add-slide","after":"s1"}`)
	if n := len(slideTitles(e.after)); n != 4 {
		t.Fatalf("after add, %d slides: %v", n, e.after)
	}
	if e.after["s1.sp2"] != "Opening" || e.after["s3.sp2"] != "Plans" || e.after["s4.sp2"] != "Closing" {
		t.Fatalf("after add: %v", e.after)
	}
	for _, name := range []string{"ppt/slides/slide1.xml", "ppt/slides/slide2.xml", "ppt/slides/slide3.xml", "ppt/slideLayouts/slideLayout1.xml", "ppt/slideMasters/slideMaster1.xml"} {
		if string(e.partsAft[name]) != string(e.partsBefore[name]) {
			t.Errorf("%s changed", name)
		}
	}
}

// add-sheet adds a sheet where it is asked for, and the cells of the same call
// fill it: every other sheet, and what the workbook had, stays. This is what a
// model wrote a sheet's XML by hand for, or reached for openpyxl.
func TestEditAddsASheet(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "model.xlsx", richXlsx().zip(t),
		`{"op":"add-sheet","name":"Summary","after":"Inputs"}`,
		`{"op":"set","at":"Summary!A1:B1","values":[["Total",null]]}`,
		`{"op":"set","at":"Summary!B1","formula":"=Inputs!B4*2"}`,
		`{"op":"format","at":"Summary!B1","number":"#,##0.00"}`)
	if !strings.Contains(e.reply.Stdout, "  add-sheet at Summary: 1 change\n") {
		t.Errorf("the reply doesn't name the add-sheet: %s", e.reply.Stdout)
	}
	names := regexp.MustCompile(`<sheet [^>]*name="([^"]+)"`).FindAllStringSubmatch(string(e.partsAft["xl/workbook.xml"]), -1)
	var order []string
	for _, n := range names {
		order = append(order, n[1])
	}
	if strings.Join(order, ",") != "Inputs,Summary,Notes" {
		t.Fatalf("sheets %v", order)
	}
	// The new sheet holds the cells, with the formula's value saved.
	var summary []byte
	for name, data := range e.partsAft {
		if strings.HasPrefix(name, "xl/worksheets/") && strings.Contains(string(data), "Inputs!B4*2") {
			summary = data
		}
	}
	if summary == nil {
		t.Fatal("no sheet holds the formula")
	}
	if got := cached(t, summary, "B1"); got != "120" {
		t.Errorf("Summary!B1 is %s, want 120", got)
	}
	everyFormulaCached(t, e.partsAft)
	// The sheets that were there hold what they did. (With more than one sheet the
	// engine marks the first as the selected tab, which changes no cell.)
	data := regexp.MustCompile(`(?s)<sheetData.*</sheetData>`)
	for _, part := range []string{"xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml"} {
		if a, b := data.Find(e.partsAft[part]), data.Find(e.partsBefore[part]); a == nil || string(a) != string(b) {
			t.Errorf("%s changed:\n%s\n%s", part, e.partsBefore[part], e.partsAft[part])
		}
	}
}
