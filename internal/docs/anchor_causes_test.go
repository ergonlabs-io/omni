package docs_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// DOC-12: each way the view's paragraph numbering and the engine's can part.
// Every case is a synthetic body; every paragraph that carries a token like
// Tk07 is edited by its anchor, against the real engine in the real sandbox. An
// edit must either land at exactly that anchor and nowhere else, or be refused
// with a reason. The table below says which, per cause.

const nsAnchor = nsW + ` xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006" xmlns:wps="http://schemas.microsoft.com/office/word/2010/wordprocessingShape" xmlns:m="http://schemas.openxmlformats.org/officeDocument/2006/math"`

func tp(tok string) string {
	return `<w:p><w:r><w:t xml:space="preserve">Alpha ` + tok + ` omega.</w:t></w:r></w:p>`
}

func anchorDoc(t testing.TB, body string) []byte {
	p := docxParts()
	p = p.set("word/document.xml", []byte(xmlHead+`<w:document `+nsAnchor+`><w:body>`+body+
		`<w:sectPr><w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720" w:gutter="0"/></w:sectPr></w:body></w:document>`))
	return p.zip(t)
}

type anchorCase struct {
	name string
	body string
	// want maps a token to "lands" or a substring of the refusal. Tokens not
	// listed must land.
	want map[string]string
}

var tokenRe = regexp.MustCompile(`Tk\d\d`)

func anchorCases() []anchorCase {
	box := func(tok string) string {
		return `<w:p><w:r><mc:AlternateContent><mc:Choice Requires="wps"><w:drawing><wp:inline><a:graphic xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:graphicData uri="http://schemas.microsoft.com/office/word/2010/wordprocessingShape"><wps:wsp><wps:txbx><w:txbxContent>` +
			tp(tok) + `</w:txbxContent></wps:txbx></wps:wsp></a:graphicData></a:graphic></wp:inline></w:drawing></mc:Choice><mc:Fallback><w:pict><v:shape><v:textbox><w:txbxContent>` + tp(tok) + `</w:txbxContent></v:textbox></v:shape></w:pict></mc:Fallback></mc:AlternateContent></w:r></w:p>`
	}
	cell := func(s string) string {
		return `<w:tc><w:tcPr><w:tcW w:w="2000" w:type="dxa"/></w:tcPr>` + s + `</w:tc>`
	}
	return []anchorCase{
		{name: "plain", body: tp("Tk01") + tp("Tk02")},
		{name: "empty paragraphs", body: tp("Tk01") + `<w:p/>` + `<w:p><w:pPr/></w:p>` + tp("Tk02") + `<w:p><w:r><w:t></w:t></w:r></w:p>` + tp("Tk03")},
		{name: "table", body: tp("Tk01") + `<w:tbl><w:tblGrid><w:gridCol w:w="2000"/><w:gridCol w:w="2000"/></w:tblGrid><w:tr>` + cell(tp("Tk02")) + cell(tp("Tk03")+tp("Tk04")) + `</w:tr><w:tr>` + cell(tp("Tk05")) + cell(tp("Tk06")) + `</w:tr></w:tbl>` + tp("Tk07")},
		{name: "two tables", body: `<w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:tr>` + cell(tp("Tk01")) + `</w:tr></w:tbl>` + tp("Tk02") + `<w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:tr>` + cell(tp("Tk03")) + `</w:tr></w:tbl>` + tp("Tk04")},
		{name: "nested table", body: tp("Tk01") + `<w:tbl><w:tblGrid><w:gridCol w:w="4000"/></w:tblGrid><w:tr>` + cell(tp("Tk02")+`<w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:tr>`+cell(tp("Tk03"))+`</w:tr></w:tbl><w:p/>`+tp("Tk04")) + `</w:tr></w:tbl>` + tp("Tk05")},
		{name: "merged cells", body: `<w:tbl><w:tblGrid><w:gridCol w:w="2000"/><w:gridCol w:w="2000"/></w:tblGrid><w:tr><w:tc><w:tcPr><w:gridSpan w:val="2"/></w:tcPr>` + tp("Tk01") + `</w:tc></w:tr><w:tr><w:tc><w:tcPr><w:vMerge w:val="restart"/></w:tcPr>` + tp("Tk02") + `</w:tc>` + cell(tp("Tk03")) + `</w:tr><w:tr><w:tc><w:tcPr><w:vMerge/></w:tcPr><w:p/></w:tc>` + cell(tp("Tk04")) + `</w:tr></w:tbl>` + tp("Tk05")},
		{name: "text box", body: tp("Tk01") + box("Tk02") + tp("Tk03"), want: map[string]string{"Tk02": "text box"}},
		{name: "vml text box only", body: tp("Tk01") + `<w:p><w:r><w:pict><v:shape><v:textbox><w:txbxContent>` + tp("Tk02") + `</w:txbxContent></v:textbox></v:shape></w:pict></w:r></w:p>` + tp("Tk03"), want: map[string]string{"Tk02": "text box"}},
		{name: "text box in a table cell", body: `<w:tbl><w:tblGrid><w:gridCol w:w="4000"/></w:tblGrid><w:tr>` + cell(box("Tk01")+tp("Tk02")) + `</w:tr></w:tbl>` + tp("Tk03"), want: map[string]string{"Tk01": "text box"}},
		{name: "simple field", body: tp("Tk01") + `<w:p><w:fldSimple w:instr=" PAGE "><w:r><w:t>Alpha Tk02 omega.</w:t></w:r></w:fldSimple></w:p>` + tp("Tk03"), want: map[string]string{"Tk02": "a field"}},
		{name: "complex field", body: `<w:p><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:r><w:fldChar w:fldCharType="begin"/></w:r><w:r><w:instrText xml:space="preserve"> REF Tk09 \h </w:instrText></w:r><w:r><w:fldChar w:fldCharType="separate"/></w:r><w:r><w:t>Tk01</w:t></w:r><w:r><w:fldChar w:fldCharType="end"/></w:r><w:r><w:t xml:space="preserve"> omega Tk02.</w:t></w:r></w:p>` + tp("Tk03"), want: map[string]string{"Tk09": "isn't in", "Tk01": "a field"}},
		{name: "tracked insertion", body: `<w:p><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:ins w:id="1" w:author="A" w:date="2025-01-01T00:00:00Z"><w:r><w:t>Tk01</w:t></w:r></w:ins><w:r><w:t xml:space="preserve"> omega Tk02.</w:t></w:r></w:p>` + tp("Tk03"), want: map[string]string{"Tk01": "a tracked change"}},
		{name: "tracked deletion", body: `<w:p><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:del w:id="2" w:author="A" w:date="2025-01-01T00:00:00Z"><w:r><w:delText>gone Tk09</w:delText></w:r></w:del><w:r><w:t xml:space="preserve"> omega Tk01.</w:t></w:r></w:p>` + tp("Tk02"), want: map[string]string{"Tk09": "isn't in"}},
		{name: "tracked paragraph mark", body: `<w:p><w:pPr><w:rPr><w:del w:id="3" w:author="A" w:date="2025-01-01T00:00:00Z"/></w:rPr></w:pPr><w:r><w:t>Alpha Tk01</w:t></w:r></w:p>` + tp("Tk02") + `<w:p><w:pPr><w:rPr><w:ins w:id="4" w:author="A" w:date="2025-01-01T00:00:00Z"/></w:rPr></w:pPr><w:r><w:t>Alpha Tk03</w:t></w:r></w:p>` + tp("Tk04")},
		{name: "moved text", body: `<w:p><w:moveFrom w:id="5" w:author="A" w:date="2025-01-01T00:00:00Z"><w:r><w:delText>moved Tk09</w:delText></w:r></w:moveFrom><w:r><w:t>Alpha Tk01</w:t></w:r></w:p><w:p><w:moveTo w:id="6" w:author="A" w:date="2025-01-01T00:00:00Z"><w:r><w:t>moved Tk02</w:t></w:r></w:moveTo></w:p>` + tp("Tk03"), want: map[string]string{"Tk09": "isn't in", "Tk02": "a tracked change"}},
		{name: "inline content control", body: `<w:p><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:sdt><w:sdtPr><w:alias w:val="x"/></w:sdtPr><w:sdtContent><w:r><w:t>Tk01</w:t></w:r></w:sdtContent></w:sdt><w:r><w:t xml:space="preserve"> omega Tk02.</w:t></w:r></w:p>` + tp("Tk03"), want: map[string]string{"Tk01": "a content control"}},
		{name: "block content control", body: tp("Tk01") + `<w:sdt><w:sdtPr><w:alias w:val="x"/></w:sdtPr><w:sdtContent>` + tp("Tk02") + tp("Tk03") + `</w:sdtContent></w:sdt>` + tp("Tk04")},
		{name: "placeholder content control", body: `<w:sdt><w:sdtPr><w:showingPlcHdr/></w:sdtPr><w:sdtContent><w:p><w:r><w:t>Click here Tk01</w:t></w:r></w:p></w:sdtContent></w:sdt>` + tp("Tk02")},
		{name: "content control around a row", body: `<w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:sdt><w:sdtContent><w:tr>` + cell(tp("Tk01")) + `</w:tr></w:sdtContent></w:sdt><w:tr>` + cell(tp("Tk02")) + `</w:tr></w:tbl>` + tp("Tk03")},
		{name: "hyperlink", body: `<w:p><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:hyperlink w:anchor="top"><w:r><w:t>Tk01</w:t></w:r></w:hyperlink><w:r><w:t xml:space="preserve"> omega Tk02.</w:t></w:r></w:p>` + tp("Tk03")},
		{name: "smart tag", body: `<w:p><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:smartTag w:uri="urn:x" w:element="place"><w:r><w:t>Tk01</w:t></w:r></w:smartTag><w:r><w:t xml:space="preserve"> omega Tk02.</w:t></w:r></w:p>` + tp("Tk03")},
		{name: "bookmark proofing and breaks", body: `<w:p><w:bookmarkStart w:id="0" w:name="b"/><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:proofErr w:type="spellStart"/><w:r><w:t>Tk01</w:t></w:r><w:proofErr w:type="spellEnd"/><w:bookmarkEnd w:id="0"/><w:r><w:tab/><w:t>tabbed Tk02</w:t><w:br/><w:t>after Tk03</w:t></w:r></w:p>` + tp("Tk04")},
		{name: "symbol and hyphen", body: `<w:p><w:r><w:t xml:space="preserve">Alpha </w:t></w:r><w:r><w:sym w:font="Wingdings" w:char="F0FC"/></w:r><w:r><w:noBreakHyphen/><w:t>Tk01</w:t></w:r><w:r><w:softHyphen/><w:t xml:space="preserve"> omega Tk02.</w:t></w:r></w:p>` + tp("Tk03")},
		{name: "math", body: `<w:p><w:r><w:t xml:space="preserve">Alpha Tk01 </w:t></w:r><m:oMath><m:r><m:t>x+1</m:t></m:r></m:oMath><w:r><w:t xml:space="preserve"> omega Tk02.</w:t></w:r></w:p>` + tp("Tk03")},
		{name: "comment range", body: `<w:p><w:commentRangeStart w:id="0"/><w:r><w:t>Alpha Tk01</w:t></w:r><w:commentRangeEnd w:id="0"/><w:r><w:commentReference w:id="0"/></w:r></w:p>` + tp("Tk02")},
		{name: "custom xml wrapper", body: `<w:customXml w:uri="urn:x" w:element="e">` + tp("Tk01") + `</w:customXml>` + tp("Tk02")},
		{name: "alternate content choice", body: `<mc:AlternateContent><mc:Choice Requires="wps">` + tp("Tk01") + `</mc:Choice><mc:Fallback>` + tp("Tk09") + `</mc:Fallback></mc:AlternateContent>` + tp("Tk02"), want: map[string]string{"Tk01": "alternate content"}},
		{name: "text in a merged continuation cell", body: `<w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:tr><w:tc><w:tcPr><w:vMerge w:val="restart"/></w:tcPr>` + tp("Tk01") + `</w:tc></w:tr><w:tr><w:tc><w:tcPr><w:vMerge/></w:tcPr>` + tp("Tk02") + `</w:tc></w:tr></w:tbl>` + tp("Tk03"), want: map[string]string{"Tk02": "merged cell"}},
		{name: "content control in a cell", body: `<w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:tr>` + cell(tp("Tk01")+`<w:sdt><w:sdtContent>`+tp("Tk02")+`</w:sdtContent></w:sdt>`+tp("Tk03")) + `</w:tr></w:tbl>` + tp("Tk04")},
		{name: "nested content controls", body: `<w:sdt><w:sdtContent>` + tp("Tk01") + `<w:sdt><w:sdtContent>` + tp("Tk02") + `</w:sdtContent></w:sdt>` + tp("Tk03") + `</w:sdtContent></w:sdt><w:sdt><w:sdtContent>` + tp("Tk04") + `</w:sdtContent></w:sdt>` + tp("Tk05")},
		{name: "table in a content control", body: `<w:sdt><w:sdtContent><w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:tr>` + cell(tp("Tk01")) + `</w:tr></w:tbl>` + tp("Tk02") + `</w:sdtContent></w:sdt>` + tp("Tk03")},
		{name: "field across paragraphs", body: `<w:p><w:r><w:fldChar w:fldCharType="begin"/></w:r><w:r><w:instrText> TOC </w:instrText></w:r><w:r><w:fldChar w:fldCharType="separate"/></w:r><w:r><w:t>Tk01</w:t></w:r></w:p><w:p><w:r><w:t>Tk02</w:t></w:r><w:r><w:fldChar w:fldCharType="end"/></w:r></w:p>` + tp("Tk03"), want: map[string]string{"Tk01": "a field", "Tk02": "a field"}},
		{name: "text beside a field result", body: `<w:p><w:r><w:t xml:space="preserve">Tk01 </w:t></w:r><w:fldSimple w:instr=" DATE "><w:r><w:t>today</w:t></w:r></w:fldSimple><w:r><w:t xml:space="preserve"> Tk02</w:t></w:r></w:p>` + tp("Tk03")},
		{name: "alternate content block with a table", body: tp("Tk01") + `<mc:AlternateContent><mc:Choice Requires="wps"><w:tbl><w:tblGrid><w:gridCol w:w="2000"/></w:tblGrid><w:tr>` + cell(tp("Tk02")) + `</w:tr></w:tbl></mc:Choice><mc:Fallback>` + tp("Tk09") + `</mc:Fallback></mc:AlternateContent>` + tp("Tk03"), want: map[string]string{"Tk02": "alternate content"}},
	}
}

func TestAnchorCauses(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	var report []string
	for _, c := range anchorCases() {
		data := anchorDoc(t, c.body)
		path := put(t, r.project, "case.docx", data)
		v := view(t, svc, s, path)
		before := texts(v)
		var anchors []string
		for a, text := range before {
			if tokenRe.MatchString(text) && regexp.MustCompile(`^p\d+$`).MatchString(a) {
				anchors = append(anchors, a)
			}
		}
		sort.Slice(anchors, func(i, j int) bool {
			var x, y int
			fmt.Sscanf(anchors[i], "p%d", &x)
			fmt.Sscanf(anchors[j], "p%d", &y)
			return x < y
		})
		for _, a := range anchors {
			for _, tok := range tokenRe.FindAllString(before[a], -1) {
				put(t, r.project, "case.docx", data)
				edit := fmt.Sprintf(`{"op":"replace","at":%q,"find":%q,"with":"Zz"}`, a, tok)
				reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: v.Hash, Edits: []json.RawMessage{json.RawMessage(edit)}})
				outcome := "lands"
				if reply.Exit != 0 {
					outcome = "refused: " + reply.Error
				} else {
					after := texts(view(t, svc, s, path))
					for k, was := range before {
						want := was
						if k == a {
							want = strings.Replace(was, tok, "Zz", 1)
						}
						if after[k] != want {
							outcome = fmt.Sprintf("WRONG PLACE: %s is %q, want %q", k, after[k], want)
						}
					}
				}
				report = append(report, fmt.Sprintf("%-30s %-5s %s %s", c.name, a, tok, outcome))
				want := c.want[tok]
				switch {
				case strings.HasPrefix(outcome, "WRONG PLACE"):
					t.Errorf("%s %s %s: %s", c.name, a, tok, outcome)
				case want == "" || want == "lands":
					if outcome != "lands" {
						t.Errorf("%s %s %s: %s", c.name, a, tok, outcome)
					}
				case !strings.Contains(outcome, want):
					t.Errorf("%s %s %s: want a refusal saying %q, got %s", c.name, a, tok, want, outcome)
				}
			}
		}
	}
	t.Log("\n" + strings.Join(report, "\n"))
}

// OMNI_DUMP_ANCHOR_CASES=<dir> writes each case's document there, to look at
// with the engine's own tools.
func TestDumpAnchorCases(t *testing.T) {
	dir := os.Getenv("OMNI_DUMP_ANCHOR_CASES")
	if dir == "" {
		t.Skip("not asked to")
	}
	for _, c := range anchorCases() {
		if err := os.WriteFile(filepath.Join(dir, strings.ReplaceAll(c.name, " ", "_")+".docx"), anchorDoc(t, c.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The same for a deck: one slide of shapes, each edited by its anchor.
func deckDoc(t testing.TB, shapes string) []byte {
	const p = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="` + nsRel + `" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`
	const tree = `<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`
	return pptxParts().set("ppt/slides/slide1.xml", []byte(xmlHead+`<p:sld `+p+`><p:cSld><p:spTree>`+tree+shapes+`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)).zip(t)
}

func shape(id int, name string, paras ...string) string {
	return fmt.Sprintf(`<p:sp><p:nvSpPr><p:cNvPr id="%d" name=%q/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/>%s</p:txBody></p:sp>`, id, name, strings.Join(paras, ""))
}

func ap(runs string) string { return `<a:p>` + runs + `</a:p>` }
func ar(text string) string { return `<a:r><a:rPr lang="en-US"/><a:t>` + text + `</a:t></a:r>` }

func TestAnchorCausesInDecks(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	cases := []anchorCase{
		{name: "two shapes", body: shape(2, "A", ap(ar("Alpha Tk01 omega"))) + shape(3, "B", ap(ar("Alpha Tk02 omega")))},
		{name: "several paragraphs and empty ones", body: shape(2, "A", ap(ar("Alpha Tk01")), ap(""), ap(ar("Alpha Tk02")), `<a:p><a:endParaRPr lang="en-US"/></a:p>`)},
		{name: "line break", body: shape(2, "A", ap(ar("Alpha Tk01")+`<a:br/>`+ar("beta Tk02")))},
		{name: "field", body: shape(2, "A", ap(ar("Alpha Tk01 ")+`<a:fld id="{00000000-0000-0000-0000-000000000000}" type="slidenum"><a:rPr lang="en-US"/><a:t>7</a:t></a:fld>`+ar(" Tk02")))},
		{name: "same name twice", body: shape(2, "Box", ap(ar("Alpha Tk01"))) + shape(3, "Box", ap(ar("Alpha Tk02")))},
		{name: "same name and text twice", body: shape(2, "Box", ap(ar("Alpha Tk01"))) + shape(3, "Box", ap(ar("Alpha Tk01"))), want: map[string]string{"Tk01": "can't be told from the others"}},
		{name: "grouped shapes", body: `<p:grpSp><p:nvGrpSpPr><p:cNvPr id="9" name="Group"/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>` + shape(2, "In", ap(ar("Alpha Tk01"))) + `</p:grpSp>` + shape(3, "Out", ap(ar("Alpha Tk02")))},
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	var report []string
	for _, c := range cases {
		data := deckDoc(t, c.body)
		path := put(t, r.project, "case.pptx", data)
		v := view(t, svc, s, path)
		before := texts(v)
		shapeRe := regexp.MustCompile(`^s1\.sp\d+$`)
		var anchors []string
		for a, text := range before {
			if shapeRe.MatchString(a) && tokenRe.MatchString(text) {
				anchors = append(anchors, a)
			}
		}
		sort.Strings(anchors)
		for _, a := range anchors {
			for _, tok := range tokenRe.FindAllString(before[a], -1) {
				put(t, r.project, "case.pptx", data)
				edit := fmt.Sprintf(`{"op":"replace","at":%q,"find":%q,"with":"Zz"}`, a, tok)
				reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: v.Hash, Edits: []json.RawMessage{json.RawMessage(edit)}})
				outcome := "lands"
				if reply.Exit != 0 {
					outcome = "refused: " + reply.Error
				} else {
					after := texts(view(t, svc, s, path))
					for k, was := range before {
						want := was
						if k == a {
							want = strings.Replace(was, tok, "Zz", 1)
						}
						if after[k] != want {
							outcome = fmt.Sprintf("WRONG PLACE: %s is %q, want %q", k, after[k], want)
						}
					}
				}
				report = append(report, fmt.Sprintf("%-34s %-8s %s %s", c.name, a, tok, outcome))
				want := c.want[tok]
				switch {
				case strings.HasPrefix(outcome, "WRONG PLACE"):
					t.Errorf("%s %s %s: %s", c.name, a, tok, outcome)
				case want == "" || want == "lands":
					if outcome != "lands" {
						t.Errorf("%s %s %s: %s", c.name, a, tok, outcome)
					}
				case !strings.Contains(outcome, want):
					t.Errorf("%s %s %s: want a refusal saying %q, got %s", c.name, a, tok, want, outcome)
				}
			}
		}
	}
	t.Log("\n" + strings.Join(report, "\n"))
}
