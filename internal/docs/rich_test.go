package docs_test

import (
	"fmt"
	"strings"
)

// Richer documents than fixtures_test.go's, made from nothing, for the edit
// tests: styles, runs with different formatting in one paragraph, a table, a
// footer, a second sheet, several shapes on a slide. No real person's file.

const nsS = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"

func wordStyles() []byte {
	style := func(id, name, rpr string) string {
		return `<w:style w:type="paragraph" w:styleId="` + id + `"><w:name w:val="` + name + `"/><w:basedOn w:val="Normal"/><w:qFormat/><w:rPr>` + rpr + `</w:rPr></w:style>`
	}
	return []byte(xmlHead + `<w:styles ` + nsW + `>` +
		`<w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri"/><w:sz w:val="22"/></w:rPr></w:rPrDefault></w:docDefaults>` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:qFormat/></w:style>` +
		style("Heading1", "heading 1", `<w:b/><w:sz w:val="32"/>`) +
		style("Heading2", "heading 2", `<w:b/><w:i/><w:sz w:val="26"/>`) +
		`</w:styles>`)
}

// The body's paragraphs, by the view's anchors:
//
//	p1 Heading1 "Quarterly report"
//	p2 "Revenue grew in " + bold red "2025" + " across every region."
//	p3 "The 2025 plan stays as it is."
//	p4 in a table: "Cell one"
//	p5 in a table: "Cell two 2025"
//	p6 "Closing words."
const (
	wordP2 = "Revenue grew in 2025 across every region."
	wordP3 = "The 2025 plan stays as it is."
)

func richDocx() pkg {
	p := func(text string) string { return `<w:p><w:r><w:t xml:space="preserve">` + text + `</w:t></w:r></w:p>` }
	cell := func(text string) string {
		return `<w:tc><w:tcPr><w:tcW w:w="4500" w:type="dxa"/></w:tcPr>` + p(text) + `</w:tc>`
	}
	body := `<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Quarterly report</w:t></w:r></w:p>` +
		`<w:p><w:r><w:rPr><w:i/></w:rPr><w:t xml:space="preserve">Revenue grew in </w:t></w:r>` +
		`<w:r><w:rPr><w:b/><w:color w:val="C00000"/></w:rPr><w:t>2025</w:t></w:r>` +
		`<w:r><w:rPr><w:i/></w:rPr><w:t xml:space="preserve"> across every region.</w:t></w:r></w:p>` +
		p(wordP3) +
		`<w:tbl><w:tblPr><w:tblW w:w="9000" w:type="dxa"/></w:tblPr><w:tblGrid><w:gridCol w:w="4500"/><w:gridCol w:w="4500"/></w:tblGrid>` +
		`<w:tr>` + cell("Cell one") + cell("Cell two 2025") + `</w:tr></w:tbl>` +
		p("Closing words.") +
		`<w:sectPr><w:footerReference w:type="default" r:id="rId3"/><w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720" w:gutter="0"/></w:sectPr>`
	return pkg{
		{"[Content_Types].xml", types("word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml",
			"word/styles.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml",
			"word/settings.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.settings+xml",
			"word/footer1.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.footer+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "word/document.xml"))},
		{"word/_rels/document.xml.rels", rels(rel("rId1", "styles", "styles.xml"), rel("rId2", "settings", "settings.xml"), rel("rId3", "footer", "footer1.xml"))},
		{"word/styles.xml", wordStyles()},
		{"word/settings.xml", []byte(xmlHead + `<w:settings ` + nsW + `><w:zoom w:percent="100"/></w:settings>`)},
		{"word/footer1.xml", []byte(xmlHead + `<w:ftr ` + nsW + `><w:p><w:r><w:t>Footer 2025 text</w:t></w:r></w:p></w:ftr>`)},
		{"word/document.xml", []byte(xmlHead + `<w:document ` + nsW + `><w:body>` + body + `</w:body></w:document>`)},
	}
}

// richXlsx has two sheets. Inputs!B1:B3 are 10, 20, 30; Inputs!B4 sums them and
// B5 doubles B4, with the values Excel would have cached; Notes!A1 is text that
// says 60 is the total, and Notes!A2 takes Inputs!B4.
func richXlsx() pkg {
	ws := func(rows string) []byte {
		return []byte(xmlHead + `<worksheet xmlns="` + nsS + `"><sheetData>` + rows + `</sheetData></worksheet>`)
	}
	return pkg{
		{"[Content_Types].xml", types("xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml",
			"xl/worksheets/sheet1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml",
			"xl/worksheets/sheet2.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml",
			"xl/styles.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "xl/workbook.xml"))},
		{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "worksheets/sheet1.xml"), rel("rId2", "worksheet", "worksheets/sheet2.xml"), rel("rId3", "styles", "styles.xml"))},
		{"xl/workbook.xml", []byte(xmlHead + `<workbook xmlns="` + nsS + `" xmlns:r="` + nsRel + `"><sheets><sheet name="Inputs" sheetId="1" r:id="rId1"/><sheet name="Notes" sheetId="2" r:id="rId2"/></sheets></workbook>`)},
		// Style 1 is bold with a number format of two decimals.
		{"xl/styles.xml", []byte(xmlHead + `<styleSheet xmlns="` + nsS + `"><numFmts count="1"><numFmt numFmtId="164" formatCode="0.00"/></numFmts>` +
			`<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>` +
			`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills><borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
			`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
			`<cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="164" fontId="1" fillId="0" borderId="0" xfId="0" applyNumberFormat="1" applyFont="1"/></cellXfs></styleSheet>`)},
		{"xl/worksheets/sheet1.xml", ws(
			`<row r="1"><c r="A1" t="inlineStr"><is><t>North</t></is></c><c r="B1" s="1"><v>10</v></c></row>` +
				`<row r="2"><c r="A2" t="inlineStr"><is><t>South</t></is></c><c r="B2" s="1"><v>20</v></c></row>` +
				`<row r="3"><c r="A3" t="inlineStr"><is><t>West</t></is></c><c r="B3" s="1"><v>30</v></c></row>` +
				`<row r="4"><c r="A4" t="inlineStr"><is><t>Total</t></is></c><c r="B4" s="1"><f>SUM(B1:B3)</f><v>60</v></c></row>` +
				`<row r="5"><c r="A5" t="inlineStr"><is><t>Double</t></is></c><c r="B5"><f>B4*2</f><v>120</v></c></row>`)},
		{"xl/worksheets/sheet2.xml", ws(
			`<row r="1"><c r="A1" t="inlineStr"><is><t>The total was 60</t></is></c></row>` +
				`<row r="2"><c r="A2"><f>Inputs!B4</f><v>60</v></c></row>`)},
	}
}

// richPptx has three slides, each with a title (id 2) and a body (id 3) whose
// runs are formatted; the body of slide 2 says "Budget 2025" in bold.
func richPptx() pkg {
	base := pptxParts()
	const p = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="` + nsRel + `" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`
	const tree = `<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`
	slide := func(title, body string) []byte {
		return []byte(xmlHead + `<p:sld ` + p + `><p:cSld><p:spTree>` + tree +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title 1"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="274638"/><a:ext cx="8229600" cy="1143000"/></a:xfrm></p:spPr>` +
			`<p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="4000"/><a:t>` + title + `</a:t></a:r></a:p></p:txBody></p:sp>` +
			`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Body 2"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="1600200"/><a:ext cx="8229600" cy="4525963"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr>` +
			`<p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="2400" b="1"><a:solidFill><a:srgbClr val="C00000"/></a:solidFill></a:rPr><a:t>` + body + `</a:t></a:r></a:p></p:txBody></p:sp>` +
			`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	}
	out := pkg{}
	for _, x := range base {
		switch x.name {
		case "[Content_Types].xml":
			x.data = []byte(strings.Replace(string(x.data), `<Override PartName="/ppt/slides/slide2.xml"`,
				`<Override PartName="/ppt/slides/slide3.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/><Override PartName="/ppt/slides/slide2.xml"`, 1))
		case "ppt/presentation.xml":
			x.data = []byte(strings.Replace(string(x.data), `<p:sldId id="257" r:id="rId4"/>`, `<p:sldId id="257" r:id="rId4"/><p:sldId id="258" r:id="rId5"/>`, 1))
		case "ppt/_rels/presentation.xml.rels":
			x.data = []byte(strings.Replace(string(x.data), `</Relationships>`, rel("rId5", "slide", "slides/slide3.xml")+`</Relationships>`, 1))
		case "ppt/slides/slide1.xml":
			x.data = slide("Opening", "Welcome to the review")
		case "ppt/slides/slide2.xml":
			x.data = slide("Plans", "Budget 2025")
		}
		out = append(out, x)
	}
	out = append(out, part{"ppt/slides/slide3.xml", slide("Closing", "Questions about 2025")},
		part{"ppt/slides/_rels/slide3.xml.rels", rels(rel("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"))})
	return out
}

var _ = fmt.Sprintf
