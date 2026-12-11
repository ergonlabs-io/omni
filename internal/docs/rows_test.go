package docs_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// linesXlsx is a price list with everything that points at its rows: on
// Prices, rows 2 to 9 of products under a bold header, with the name Data and
// a filter over them, a status list and a rule that no price is negative, two
// colour rules (one Excel's own extension), notes on B3, D6 and C7 with their
// note boxes, a box drawn over rows 4 to 6 and one that doesn't move, and a
// table in K1:L9. Dashboard sums the prices, charts them, and checks a cell
// against the products; Lists holds the statuses and is protected.
func linesXlsx() pkg {
	const (
		ctSheet = "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"
		nsX14   = "http://schemas.microsoft.com/office/spreadsheetml/2009/9/main"
		nsXM    = "http://schemas.microsoft.com/office/excel/2006/main"
		nsXDR   = "http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing"
		nsA     = "http://schemas.openxmlformats.org/drawingml/2006/main"
		nsC     = "http://schemas.openxmlformats.org/drawingml/2006/chart"
	)
	var rows strings.Builder
	rows.WriteString(`<row r="1"><c r="A1" s="1" t="inlineStr"><is><t>SKU</t></is></c><c r="B1" s="1" t="inlineStr"><is><t>Price</t></is></c><c r="C1" s="1" t="inlineStr"><is><t>Double</t></is></c><c r="D1" s="1" t="inlineStr"><is><t>Status</t></is></c>` +
		`<c r="K1" t="inlineStr"><is><t>Key</t></is></c><c r="L1" t="inlineStr"><is><t>Value</t></is></c></row>`)
	for r := 2; r <= 9; r++ {
		n := itoa(r)
		rows.WriteString(`<row r="` + n + `"><c r="A` + n + `" t="inlineStr"><is><t>P-` + n + `</t></is></c><c r="B` + n + `" s="2"><v>` + itoa(r*10) + `</v></c>` +
			`<c r="C` + n + `" s="2"><f>B` + n + `*2</f><v>` + itoa(r*20) + `</v></c><c r="D` + n + `" t="inlineStr"><is><t>Active</t></is></c>` +
			`<c r="K` + n + `"><v>` + n + `</v></c><c r="L` + n + `"><v>1</v></c></row>`)
	}
	prices := xmlHead + `<worksheet xmlns="` + nsS + `" xmlns:r="` + nsRel + `" xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006" xmlns:x14="` + nsX14 + `" xmlns:xm="` + nsXM + `">` +
		`<sheetData>` + rows.String() + `</sheetData>` +
		`<autoFilter ref="A1:D9"/>` +
		`<conditionalFormatting sqref="C2:C9"><cfRule type="cellIs" dxfId="0" priority="1" operator="greaterThan"><formula>150</formula></cfRule></conditionalFormatting>` +
		`<conditionalFormatting sqref="B5:B9"><cfRule type="expression" dxfId="0" priority="2"><formula>B5&lt;$B$2</formula></cfRule></conditionalFormatting>` +
		`<dataValidations count="2"><dataValidation type="list" allowBlank="1" sqref="D2:D9"><formula1>Lists!$A$1:$A$3</formula1></dataValidation>` +
		`<dataValidation type="custom" sqref="B2:B9"><formula1>B2&gt;=0</formula1></dataValidation></dataValidations>` +
		`<drawing r:id="rId2"/><legacyDrawing r:id="rId3"/><tableParts count="1"><tablePart r:id="rId4"/></tableParts>` +
		`<extLst><ext uri="{78C0D931-6437-407d-A8EE-F0AAD7539E65}"><x14:conditionalFormattings><x14:conditionalFormatting>` +
		`<x14:cfRule type="cellIs" priority="3" operator="lessThan" id="{00000000-0000-0000-0000-000000000001}"><xm:f>Prices!$B$9</xm:f><x14:dxf/></x14:cfRule>` +
		`<xm:sqref>B6:B9</xm:sqref></x14:conditionalFormatting></x14:conditionalFormattings></ext></extLst></worksheet>`
	note := func(row, col int) string {
		return `<v:shape type="#_x0000_t202" style="position:absolute;visibility:hidden"><x:ClientData ObjectType="Note"><x:MoveWithCells/>` +
			`<x:Anchor>` + itoa(col+1) + `, 15, ` + itoa(row) + `, 2, ` + itoa(col+3) + `, 15, ` + itoa(row+4) + `, 4</x:Anchor><x:Row>` + itoa(row) + `</x:Row><x:Column>` + itoa(col) + `</x:Column></x:ClientData></v:shape>`
	}
	vml := `<xml xmlns:v="urn:schemas-microsoft-com:vml" xmlns:o="urn:schemas-microsoft-com:office:office" xmlns:x="urn:schemas-microsoft-com:office:excel">` +
		`<v:shapetype id="_x0000_t202" coordsize="21600,21600" o:spt="202" path="m,l,21600r21600,l21600,xe"/>` +
		note(2, 1) + note(5, 3) + note(6, 2) + `</xml>`
	comments := xmlHead + `<comments xmlns="` + nsS + `"><authors><author>Pricing</author></authors><commentList>` +
		`<comment ref="B3" authorId="0"><text><t>Note on P-3</t></text></comment>` +
		`<comment ref="D6" authorId="0"><text><t>Note on P-6</t></text></comment>` +
		`<comment ref="C7" authorId="0"><text><t>Note on P-7</t></text></comment></commentList></comments>`
	box := func(editAs string, id, c1, r1, c2, r2 int) string {
		return `<xdr:twoCellAnchor editAs="` + editAs + `"><xdr:from><xdr:col>` + itoa(c1) + `</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>` + itoa(r1) + `</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from>` +
			`<xdr:to><xdr:col>` + itoa(c2) + `</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>` + itoa(r2) + `</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to>` +
			`<xdr:sp macro="" textlink=""><xdr:nvSpPr><xdr:cNvPr id="` + itoa(id) + `" name="Box ` + itoa(id) + `"/><xdr:cNvSpPr/></xdr:nvSpPr><xdr:spPr><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></xdr:spPr></xdr:sp><xdr:clientData/></xdr:twoCellAnchor>`
	}
	drawing := xmlHead + `<xdr:wsDr xmlns:xdr="` + nsXDR + `" xmlns:a="` + nsA + `">` + box("twoCell", 2, 5, 3, 7, 5) + box("absolute", 3, 5, 10, 7, 12) + `</xdr:wsDr>`
	table := xmlHead + `<table xmlns="` + nsS + `" id="1" name="Keys" displayName="Keys" ref="K1:L9"><autoFilter ref="K1:L9"/><tableColumns count="2"><tableColumn id="1" name="Key"/><tableColumn id="2" name="Value"/></tableColumns><tableStyleInfo name="TableStyleMedium2" showRowStripes="1"/></table>`
	dashboard := xmlHead + `<worksheet xmlns="` + nsS + `" xmlns:r="` + nsRel + `"><sheetData>` +
		`<row r="1"><c r="A1" t="inlineStr"><is><t>Total</t></is></c><c r="B1"><f>SUM(Prices!B2:B9)</f><v>440</v></c></row>` +
		`<row r="2"><c r="A2" t="inlineStr"><is><t>Pick</t></is></c><c r="B2" t="inlineStr"><is><t>P-2</t></is></c></row>` +
		`</sheetData><dataValidations count="1"><dataValidation type="list" sqref="B2"><formula1>Prices!$A$2:$A$9</formula1></dataValidation></dataValidations>` +
		`<drawing r:id="rId1"/></worksheet>`
	chartDrawing := xmlHead + `<xdr:wsDr xmlns:xdr="` + nsXDR + `" xmlns:a="` + nsA + `" xmlns:r="` + nsRel + `"><xdr:twoCellAnchor><xdr:from><xdr:col>0</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>3</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from>` +
		`<xdr:to><xdr:col>6</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>15</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to><xdr:graphicFrame macro=""><xdr:nvGraphicFramePr><xdr:cNvPr id="2" name="Chart 1"/><xdr:cNvGraphicFramePr/></xdr:nvGraphicFramePr>` +
		`<xdr:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/></xdr:xfrm><a:graphic><a:graphicData uri="` + nsC + `"><c:chart xmlns:c="` + nsC + `" r:id="rId1"/></a:graphicData></a:graphic></xdr:graphicFrame><xdr:clientData/></xdr:twoCellAnchor></xdr:wsDr>`
	chart := xmlHead + `<c:chartSpace xmlns:c="` + nsC + `" xmlns:a="` + nsA + `" xmlns:r="` + nsRel + `"><c:chart><c:plotArea><c:layout/><c:barChart><c:barDir val="col"/><c:grouping val="clustered"/>` +
		`<c:ser><c:idx val="0"/><c:order val="0"/><c:cat><c:strRef><c:f>Prices!$A$2:$A$9</c:f></c:strRef></c:cat><c:val><c:numRef><c:f>Prices!$B$2:$B$9</c:f></c:numRef></c:val></c:ser>` +
		`<c:axId val="1"/><c:axId val="2"/></c:barChart><c:catAx><c:axId val="1"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="b"/><c:crossAx val="2"/></c:catAx>` +
		`<c:valAx><c:axId val="2"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="l"/><c:crossAx val="1"/></c:valAx></c:plotArea></c:chart></c:chartSpace>`
	lists := xmlHead + `<worksheet xmlns="` + nsS + `"><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>Active</t></is></c></row><row r="2"><c r="A2" t="inlineStr"><is><t>Hold</t></is></c></row>` +
		`<row r="3"><c r="A3" t="inlineStr"><is><t>Retired</t></is></c></row></sheetData><sheetProtection sheet="1"/></worksheet>`
	return pkg{
		{"[Content_Types].xml", types("xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml",
			"xl/worksheets/sheet1.xml", ctSheet, "xl/worksheets/sheet2.xml", ctSheet, "xl/worksheets/sheet3.xml", ctSheet,
			"xl/styles.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml",
			"xl/comments1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.comments+xml",
			"xl/drawings/vmlDrawing1.vml", "application/vnd.openxmlformats-officedocument.vmlDrawing",
			"xl/drawings/drawing1.xml", "application/vnd.openxmlformats-officedocument.drawing+xml",
			"xl/drawings/drawing2.xml", "application/vnd.openxmlformats-officedocument.drawing+xml",
			"xl/charts/chart1.xml", "application/vnd.openxmlformats-officedocument.drawingml.chart+xml",
			"xl/tables/table1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.table+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "xl/workbook.xml"))},
		{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "worksheets/sheet1.xml"), rel("rId2", "worksheet", "worksheets/sheet2.xml"),
			rel("rId3", "worksheet", "worksheets/sheet3.xml"), rel("rId4", "styles", "styles.xml"))},
		{"xl/workbook.xml", []byte(xmlHead + `<workbook xmlns="` + nsS + `" xmlns:r="` + nsRel + `"><sheets><sheet name="Prices" sheetId="1" r:id="rId1"/><sheet name="Dashboard" sheetId="2" r:id="rId2"/><sheet name="Lists" sheetId="3" r:id="rId3"/></sheets>` +
			`<definedNames><definedName name="_xlnm._FilterDatabase" localSheetId="0" hidden="1">Prices!$A$1:$D$9</definedName><definedName name="Data">Prices!$A$2:$D$9</definedName></definedNames></workbook>`)},
		// Style 1 is bold; style 2 has two decimals.
		{"xl/styles.xml", []byte(xmlHead + `<styleSheet xmlns="` + nsS + `"><numFmts count="1"><numFmt numFmtId="164" formatCode="0.00"/></numFmts>` +
			`<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>` +
			`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills><borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
			`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
			`<cellXfs count="3"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/><xf numFmtId="164" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/></cellXfs>` +
			`<dxfs count="1"><dxf><font><color rgb="FF9C0006"/></font></dxf></dxfs></styleSheet>`)},
		{"xl/worksheets/sheet1.xml", []byte(prices)},
		{"xl/worksheets/_rels/sheet1.xml.rels", rels(rel("rId1", "comments", "../comments1.xml"), rel("rId2", "drawing", "../drawings/drawing1.xml"),
			rel("rId3", "vmlDrawing", "../drawings/vmlDrawing1.vml"), rel("rId4", "table", "../tables/table1.xml"))},
		{"xl/comments1.xml", []byte(comments)},
		{"xl/drawings/vmlDrawing1.vml", []byte(vml)},
		{"xl/drawings/drawing1.xml", []byte(drawing)},
		{"xl/tables/table1.xml", []byte(table)},
		{"xl/worksheets/sheet2.xml", []byte(dashboard)},
		{"xl/worksheets/_rels/sheet2.xml.rels", rels(rel("rId1", "drawing", "../drawings/drawing2.xml"))},
		{"xl/drawings/drawing2.xml", []byte(chartDrawing)},
		{"xl/drawings/_rels/drawing2.xml.rels", rels(rel("rId1", "chart", "../charts/chart1.xml"))},
		{"xl/charts/chart1.xml", []byte(chart)},
		{"xl/worksheets/sheet3.xml", []byte(lists)},
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// attrsOf is every value of attr on the elements named tag in a part, in order.
func attrsOf(part []byte, tag, attr string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`<`+tag+`\b[^>]*\s`+attr+`="([^"]*)"`).FindAllSubmatch(part, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

// textsOf is the text of every element named tag in a part, in order.
func textsOf(part []byte, tag string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`<`+tag+`>([^<]*)</`+tag+`>`).FindAllSubmatch(part, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

func same(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// Rows inserted in the middle of a range and a row deleted below them take
// everything that points at the rows along, as Excel does: the names, filter
// and formulas (the engine's package), and the rules, validation, comments,
// note boxes, drawings and table (omni). The new rows look like the row above.
func TestEditInsertsAndDeletesRows(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	// Rows 5 and 6 are new, and the view's row 7 (P-7, now row 9) goes.
	e := editDoc(t, "prices.xlsx", linesXlsx().zip(t),
		`{"op":"set","at":"Prices!B2","value":25}`,
		`{"op":"insert-rows","at":"Prices!5:6"}`,
		`{"op":"delete-rows","at":"Prices!7"}`)
	for _, want := range []string{"insert-rows at Prices!5:6: 2 changes\n", "delete-rows at Prices!7: 1 change\n"} {
		if !strings.Contains(e.reply.Stdout, want) {
			t.Errorf("the reply doesn't say %q: %s", want, e.reply.Stdout)
		}
	}
	p, d := e.partsAft["xl/worksheets/sheet1.xml"], e.partsAft["xl/worksheets/sheet2.xml"]
	// The products, in order, with P-7 gone and two empty rows after P-4.
	var skus []string
	for r := 2; r <= 10; r++ {
		m := regexp.MustCompile(`<c r="A` + itoa(r) + `"[^>]*>(.*?)</c>`).FindSubmatch(p)
		sku := ""
		if m != nil {
			sku = regexp.MustCompile(`<t[^>]*>([^<]*)</t>`).FindString(string(m[1]))
			sku = regexp.MustCompile(`<[^>]+>`).ReplaceAllString(sku, "")
		}
		skus = append(skus, sku)
	}
	same(t, "products", skus, "P-2", "P-3", "P-4", "", "", "P-5", "P-6", "P-8", "P-9")
	// The new rows are formatted as row 4: two decimals in B and C.
	for _, ref := range []string{"B5", "C6"} {
		if f, _ := cellFormat(t, e.partsAft, "xl/worksheets/sheet1.xml", ref); f != "0.00" {
			t.Errorf("Prices!%s has format %q, want row 4's 0.00", ref, f)
		}
	}
	// The engine's package: names, the filter, formulas here and on Dashboard, the chart.
	wb := e.partsAft["xl/workbook.xml"]
	if !strings.Contains(string(wb), "Prices!$A$2:$D$10</definedName>") {
		t.Errorf("Data doesn't cover the rows: %s", wb)
	}
	same(t, "filter", attrsOf(p, "autoFilter", "ref"), "A1:D10")
	if c := cellXML(t, p, "C8"); !strings.Contains(c, "<f>B8*2</f>") {
		t.Errorf("P-6's formula didn't move with it: %s", c)
	}
	if c := cellXML(t, d, "B1"); !strings.Contains(c, "SUM(Prices!B2:B10)") {
		t.Errorf("Dashboard's total doesn't cover the rows: %s", c)
	}
	same(t, "chart", textsOf(e.partsAft["xl/charts/chart1.xml"], "c:f"), "Prices!$A$2:$A$10", "Prices!$B$2:$B$10")
	// Data validation: the status list and the rule cover the rows; the
	// Dashboard's list of products, on another sheet, does too.
	same(t, "validation", attrsOf(p, "dataValidation", "sqref"), "D2:D10", "B2:B10")
	same(t, "validation formulas", textsOf(p, "formula1"), "Lists!$A$1:$A$3", "B2&gt;=0")
	same(t, "Dashboard's validation", textsOf(d, "formula1"), "Prices!$A$2:$A$10")
	// Conditional formats: ranges, and the relative reference of the expression.
	same(t, "colour rules", attrsOf(p, "conditionalFormatting", "sqref"), "C2:C10", "B7:B10")
	same(t, "colour rule formulas", textsOf(p, "formula"), "150", "B7&lt;$B$2")
	same(t, "x14 colour rule", textsOf(p, "xm:sqref"), "B8:B10")
	same(t, "x14 colour rule formula", textsOf(p, "xm:f"), "Prices!$B$10")
	// Comments: P-3's stays, P-6's moves with it, P-7's goes with its row.
	same(t, "comments", attrsOf(e.partsAft["xl/comments1.xml"], "comment", "ref"), "B3", "D8")
	vml := e.partsAft["xl/drawings/vmlDrawing1.vml"]
	same(t, "note rows", textsOf(vml, "x:Row"), "2", "7")
	same(t, "note boxes", textsOf(vml, "x:Anchor"), "2, 15, 2, 2, 4, 15, 6, 4", "4, 15, 7, 2, 6, 15, 11, 4")
	// The box over rows 4 to 6 stretches over the new rows; the absolute one stays.
	same(t, "drawing rows", textsOf(e.partsAft["xl/drawings/drawing1.xml"], "xdr:row"), "3", "7", "10", "12")
	// The table grows with the rows inserted in it.
	same(t, "table", attrsOf(e.partsAft["xl/tables/table1.xml"], "table", "ref"), "K1:L10")
	same(t, "table filter", attrsOf(e.partsAft["xl/tables/table1.xml"], "autoFilter", "ref"), "K1:L10")
	everyFormulaCached(t, e.partsAft)
	if got := cached(t, d, "B1"); got != "375" {
		t.Errorf("Dashboard's total is %s, want 375", got)
	}
}

// Columns move what points at them the same way: a column inserted before C
// and the view's column D deleted.
func TestEditInsertsAndDeletesColumns(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	e := editDoc(t, "prices.xlsx", linesXlsx().zip(t),
		`{"op":"insert-columns","at":"Prices!C"}`,
		`{"op":"delete-columns","at":"Prices!D"}`)
	p := e.partsAft["xl/worksheets/sheet1.xml"]
	// B keeps the prices, C is new and formatted as B, D holds the doubles.
	if f, _ := cellFormat(t, e.partsAft, "xl/worksheets/sheet1.xml", "C4"); f != "0.00" {
		t.Errorf("Prices!C4 has format %q, want column B's 0.00", f)
	}
	if c := cellXML(t, p, "D4"); !strings.Contains(c, "<f>B4*2</f>") {
		t.Errorf("the doubles didn't move to D: %s", c)
	}
	same(t, "validation", attrsOf(p, "dataValidation", "sqref"), "B2:B9")
	same(t, "colour rules", attrsOf(p, "conditionalFormatting", "sqref"), "D2:D9", "B5:B9")
	same(t, "comments", attrsOf(e.partsAft["xl/comments1.xml"], "comment", "ref"), "B3", "D7")
	same(t, "note columns", textsOf(e.partsAft["xl/drawings/vmlDrawing1.vml"], "x:Column"), "1", "3")
	same(t, "drawing columns", textsOf(e.partsAft["xl/drawings/drawing1.xml"], "xdr:col"), "5", "7", "5", "7")
	same(t, "table", attrsOf(e.partsAft["xl/tables/table1.xml"], "table", "ref"), "K1:L9")
	same(t, "chart", textsOf(e.partsAft["xl/charts/chart1.xml"], "c:f"), "Prices!$A$2:$A$9", "Prices!$B$2:$B$9")
	everyFormulaCached(t, e.partsAft)
}

// What Excel refuses, omni refuses before the engine runs, and so it refuses
// what it can't renumber.
func TestEditRefusesRowsAndColumnsItCantMove(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the document engine")
	}
	r := newRig(t)
	svc, s := newService(t, r, true)
	data := linesXlsx().zip(t)
	path := put(t, r.project, "prices.xlsx", data)
	v := view(t, svc, s, path)
	for _, c := range []struct {
		edits []string
		say   string
	}{
		{[]string{`{"op":"insert-rows","at":"Lists!2"}`}, "Lists is protected against having its rows inserted"},
		{[]string{`{"op":"delete-columns","at":"Lists!B"}`}, "Lists is protected against having its columns deleted"},
		{[]string{`{"op":"insert-columns","at":"Prices!L"}`}, "cuts through the table Keys"},
		{[]string{`{"op":"delete-columns","at":"Prices!K"}`}, "cuts through the table Keys"},
		{[]string{`{"op":"delete-rows","at":"Prices!1"}`}, "the header, totals or every row of the table Keys"},
		{[]string{`{"op":"delete-rows","at":"Prices!2:9"}`}, "the header, totals or every row of the table Keys"},
		{[]string{`{"op":"insert-rows","at":"Nowhere!2"}`}, "no worksheet named"},
		{[]string{`{"op":"insert-rows","at":"Prices!5"}`, `{"op":"set","at":"Prices!B5","value":1}`}, "set and format can't follow a row or column edit"},
		{[]string{`{"op":"insert-rows","at":"Prices!5:6"}`, `{"op":"delete-rows","at":"Prices!4:5"}`}, "an earlier edit of this call inserted or deleted"},
		{[]string{`{"op":"delete-rows","at":"Prices!5"}`, `{"op":"insert-rows","at":"Prices!5"}`}, "an earlier edit of this call inserted or deleted"},
		{[]string{`{"op":"insert-rows","at":"Prices!C"}`}, "insert-rows takes rows such as"},
		{[]string{`{"op":"delete-columns","at":"Prices!3"}`}, "delete-columns takes columns such as"},
		{[]string{`{"op":"delete-rows","at":"Prices!7:5"}`}, "backwards"},
		{[]string{`{"op":"insert-rows","at":"5"}`}, "isn't rows on a sheet"},
		{[]string{`{"op":"insert-rows","at":"Prices!1048577"}`}, "past the last of a sheet's rows"},
	} {
		reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{path}, Hash: v.Hash, Edits: raws(c.edits...)})
		if reply.Exit == 0 || !strings.Contains(reply.Error, c.say) {
			t.Errorf("%v: exit %d, %q; want it to say %q", c.edits, reply.Exit, reply.Error, c.say)
		}
	}
	if got := parts(t, path); string(got["xl/worksheets/sheet1.xml"]) != string(linesXlsx().get("xl/worksheets/sheet1.xml")) {
		t.Fatal("a refused edit changed the file")
	}
	_ = docs.EditKeys
}
