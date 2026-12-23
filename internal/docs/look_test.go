package docs_test

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// A paragraph omni doc inserts looks like the paragraphs around it, as one
// typed into Word does: a bullet added under a list's items is a list item in
// that list, with their font and colour, and a typed "• " isn't drawn twice.

// cvDocx is a CV whose look is partly direct formatting: its bullets are List
// Paragraph with a list number, in a grey run colour, and its job titles are
// Heading2. ListBullet is a style whose list comes from the style itself.
func cvDocx() pkg {
	styles := xmlHead + `<w:styles ` + nsW + `>` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/><w:basedOn w:val="Normal"/><w:rPr><w:b/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="ListParagraph"><w:name w:val="List Paragraph"/><w:basedOn w:val="Normal"/><w:pPr><w:ind w:left="720"/></w:pPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="ListBullet"><w:name w:val="List Bullet"/><w:basedOn w:val="Normal"/><w:pPr><w:numPr><w:numId w:val="2"/></w:numPr></w:pPr></w:style>` +
		`</w:styles>`
	lvl := func(fmt string) string {
		return `<w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="` + fmt + `"/><w:lvlText w:val="•"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="720" w:hanging="360"/></w:pPr></w:lvl>`
	}
	numbering := xmlHead + `<w:numbering ` + nsW + `>` +
		`<w:abstractNum w:abstractNumId="0">` + lvl("bullet") + `</w:abstractNum>` +
		`<w:abstractNum w:abstractNumId="1">` + lvl("bullet") + `</w:abstractNum>` +
		`<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num><w:num w:numId="2"><w:abstractNumId w:val="1"/></w:num>` +
		`</w:numbering>`
	para := func(ppr, rpr, text string) string {
		return `<w:p><w:pPr>` + ppr + `</w:pPr><w:r><w:rPr>` + rpr + `</w:rPr><w:t xml:space="preserve">` + text + `</w:t></w:r></w:p>`
	}
	bullet := func(text string) string {
		return para(`<w:pStyle w:val="ListParagraph"/><w:numPr><w:ilvl w:val="0"/><w:numId w:val="1"/></w:numPr>`, `<w:rFonts w:ascii="Georgia" w:hAnsi="Georgia"/><w:color w:val="595959"/>`, text)
	}
	body := para(`<w:pStyle w:val="Heading2"/>`, `<w:color w:val="1F4E79"/>`, "Garden designer, Fernway") + // p1
		bullet("Designed twelve show gardens.") + // p2
		bullet("Trained four apprentices.") + // p3
		para(`<w:pStyle w:val="Heading2"/>`, `<w:color w:val="1F4E79"/>`, "Garden designer, Ashby") + // p4
		`<w:p><w:r><w:t xml:space="preserve">I am happiest with soil on my boots.</w:t></w:r></w:p>` + // p5
		para(`<w:pStyle w:val="ListBullet"/>`, ``, "Skills by style") + // p6
		`<w:p><w:r><w:rPr><w:i/></w:rPr><w:t>References available on request.</w:t></w:r></w:p>` + // p7
		`<w:sectPr><w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720" w:gutter="0"/></w:sectPr>`
	return pkg{
		{"[Content_Types].xml", types("word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml",
			"word/styles.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml",
			"word/numbering.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "word/document.xml"))},
		{"word/_rels/document.xml.rels", rels(rel("rId1", "styles", "styles.xml"), rel("rId2", "numbering", "numbering.xml"))},
		{"word/styles.xml", []byte(styles)},
		{"word/numbering.xml", []byte(numbering)},
		{"word/document.xml", []byte(xmlHead + `<w:document ` + nsW + `><w:body>` + body + `</w:body></w:document>`)},
	}
}

// paraXML is the paragraph of a Word part that holds text.
func paraXML(t *testing.T, part []byte, text string) string {
	t.Helper()
	for _, p := range regexp.MustCompile(`(?s)<w:p[ >].*?</w:p>`).FindAll(part, -1) {
		if strings.Contains(string(p), ">"+text+"<") {
			return string(p)
		}
	}
	t.Fatalf("no paragraph holds %q in %s", text, part)
	return ""
}

func TestAnInsertedBulletIsAnItemOfTheListAroundIt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	// The style by the name Word shows, two lines for two bullets.
	e := editDoc(t, "cv.docx", cvDocx().zip(t),
		`{"op":"insert","after":"p3","text":"Ran planting days.\nKept the nursery books.","style":"List Paragraph"}`)
	if e.after["p4"] != "Ran planting days." || e.after["p5"] != "Kept the nursery books." {
		t.Fatalf("the new paragraphs are %q and %q", e.after["p4"], e.after["p5"])
	}
	doc := e.partsAft["word/document.xml"]
	for _, text := range []string{"Ran planting days.", "Kept the nursery books."} {
		p := paraXML(t, doc, text)
		if !strings.Contains(p, `<w:numId w:val="1"/>`) {
			t.Errorf("%q isn't in the list: %s", text, p)
		}
		if !strings.Contains(p, `<w:color w:val="595959"/>`) || !strings.Contains(p, `Georgia`) {
			t.Errorf("%q hasn't the bullets' font and colour: %s", text, p)
		}
	}
}

// Lines inserted after a heading start its section: they take the looks of
// the paragraphs that were there, not the heading's. Testing caught a job's
// four lines all made headings, then a turn spent putting them right.
func TestLinesInsertedAfterAHeadingStartItsSection(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "cv.docx", cvDocx().zip(t), `{"op":"insert","after":"p1","text":"Kept bees.\nPruned roses."}`)
	doc := e.partsAft["word/document.xml"]
	for _, text := range []string{"Kept bees.", "Pruned roses."} {
		p := paraXML(t, doc, text)
		if strings.Contains(p, "Heading2") || !strings.Contains(p, `<w:numId w:val="1"/>`) || !strings.Contains(p, "Georgia") {
			t.Errorf("%q isn't like the items under the heading: %s", text, p)
		}
	}
}

func TestATypedBulletBecomesAListItemAndIsNotDrawnTwice(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	// After a heading, with no style: the text says it is a bullet, and the
	// nearest list item gives it its look.
	e := editDoc(t, "cv.docx", cvDocx().zip(t),
		`{"op":"insert","after":"p4","text":"• Replanted six parks.\n- Led volunteer days."}`)
	doc := e.partsAft["word/document.xml"]
	for _, text := range []string{"Replanted six parks.", "Led volunteer days."} {
		p := paraXML(t, doc, text)
		if !strings.Contains(p, `<w:numPr>`) || strings.Contains(p, `Heading2`) {
			t.Errorf("%q isn't a list item: %s", text, p)
		}
	}
	if strings.Contains(string(doc), "• Replanted") || strings.Contains(string(doc), "- Led") {
		t.Fatal("the typed bullets are still in the text")
	}
}

func TestAnInsertTakesTheLookOfTheParagraphItIsLike(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "cv.docx", cvDocx().zip(t),
		`{"op":"insert","after":"p5","text":"Garden designer, Willowmere","like":"p1"}`)
	p := paraXML(t, e.partsAft["word/document.xml"], "Garden designer, Willowmere")
	if !strings.Contains(p, `<w:pStyle w:val="Heading2"/>`) || !strings.Contains(p, `<w:color w:val="1F4E79"/>`) {
		t.Fatalf("the new title isn't like p1: %s", p)
	}
	// A style whose list is its own, named as Word shows it: the new item
	// stays in that style.
	e = editDoc(t, "cv.docx", cvDocx().zip(t), `{"op":"insert","after":"p6","text":"Pruning","style":"list bullet"}`)
	if p := paraXML(t, e.partsAft["word/document.xml"], "Pruning"); !strings.Contains(p, `ListBullet`) {
		t.Fatalf("the new item isn't in List Bullet: %s", p)
	}
}

// A paragraph's text is escaped in the file ("Fern &amp; Way"), and like finds
// it by the text a person reads there.
func TestAnInsertIsLikeAParagraphWhoseTextIsEscaped(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	for _, title := range []string{
		"Fern &amp; Way",
		"Beds &lt; 2 m",
		"Caf&#233; &#x26; bar",
		// The words "&lt;" themselves, escaped once: decoded once, not twice.
		"The &amp;lt; sign",
	} {
		t.Run(title, func(t *testing.T) {
			cv := cvDocx()
			for i := range cv {
				cv[i].data = bytes.Replace(cv[i].data, []byte("Garden designer, Fernway"), []byte(title), 1)
			}
			e := editDoc(t, "cv.docx", cv.zip(t), `{"op":"insert","after":"p5","text":"Garden designer, Willowmere","like":"p1"}`)
			p := paraXML(t, e.partsAft["word/document.xml"], "Garden designer, Willowmere")
			if !strings.Contains(p, `<w:pStyle w:val="Heading2"/>`) || !strings.Contains(p, `<w:color w:val="1F4E79"/>`) {
				t.Fatalf("the new title isn't like p1: %s", p)
			}
		})
	}
}

func TestATrackedInsertOfTwoLinesIsTwoTrackedParagraphsInTheList(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "cv.docx", cvDocx().zip(t),
		`{"op":"insert","after":"p3","text":"One.\nTwo.","style":"ListParagraph","tracked":true,"author":"Tamsin"}`)
	doc := e.partsAft["word/document.xml"]
	for _, text := range []string{"One.", "Two."} {
		p := paraXML(t, doc, text)
		if strings.Count(p, `w:author="Tamsin"`) < 2 || !strings.Contains(p, `<w:numId w:val="1"/>`) {
			t.Errorf("%q isn't a tracked list item: %s", text, p)
		}
	}
	if strings.ContainsAny(string(doc), "") {
		t.Fatal("a marker is left in the document")
	}
}

func TestAnUnknownStyleIsRefusedWithTheDocumentsStyles(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	path := put(t, r.project, "cv.docx", cvDocx().zip(t))
	v := view(t, svc, s, path)
	rep := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{"cv.docx"}, Hash: v.Hash,
		Edits: raws(`{"op":"insert","after":"p3","text":"x","style":"Bullet Point"}`)})
	for _, want := range []string{`no paragraph style "Bullet Point"`, `"heading 2"`, `"List Paragraph"`, `"like"`} {
		if !strings.Contains(rep.Error, want) {
			t.Errorf("the refusal doesn't say %s: %s", want, rep.Error)
		}
	}
}

func TestDeleteRemovesAParagraphAndAnEmptyingReplaceDoesToo(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "cv.docx", cvDocx().zip(t),
		`{"op":"delete","at":"p3"}`,
		`{"op":"replace","at":"p7","find":"References available on request.","with":""}`)
	doc := string(e.partsAft["word/document.xml"])
	if strings.Contains(doc, "Trained four apprentices.") || strings.Contains(doc, "References available") {
		t.Fatal("the paragraphs are still there")
	}
	if n := strings.Count(doc, "<w:p>") + strings.Count(doc, "<w:p "); n != 5 {
		t.Fatalf("the body has %d paragraphs, not 5: %s", n, doc)
	}
}
