package docs

import (
	"strings"
	"testing"
)

func TestMoveFormulaMovesWhatPointsAtTheRows(t *testing.T) {
	ins := lineShift{sheet: "Prices", at: 5, n: 2}            // two rows at 5
	del := lineShift{sheet: "Prices", at: 5, n: 2, del: true} // rows 5 and 6 go
	col := lineShift{sheet: "Prices", cols: true, at: 3, n: 1}
	for _, c := range []struct {
		s         lineShift
		own, f, w string
	}{
		{ins, "Prices", "B5<$B$2", "B7<$B$2"},
		{ins, "Prices", "SUM(B2:B9)+$A$4", "SUM(B2:B11)+$A$4"},
		{ins, "Prices", "SUM(B5:B9)", "SUM(B7:B11)"},
		{ins, "Prices", "SUM(A:A)+SUM(4:6)", "SUM(A:A)+SUM(4:8)"},
		{ins, "Dashboard", "B9", "B9"},
		{ins, "Dashboard", "Prices!$A$2:$A$9", "Prices!$A$2:$A$11"},
		{ins, "Dashboard", "prices!B9", "prices!B11"},
		{ins, "Dashboard", "'Prices'!B9&\"B9\"", "'Prices'!B11&\"B9\""},
		{ins, "Dashboard", "Other!B9+[1]Prices!B9+Prices:Lists!B9", "Other!B9+[1]Prices!B9+Prices:Lists!B9"},
		{ins, "Prices", "Keys[Value]+LOG10(B9)+StatusList", "Keys[Value]+LOG10(B11)+StatusList"},
		{ins, "Prices", "0.45+1E5", "0.45+1E5"},
		{del, "Prices", "B6+B7+SUM(B2:B9)+SUM(B5:B6)", "#REF!+B5+SUM(B2:B7)+SUM(#REF!)"},
		{del, "Dashboard", "Prices!$B$5", "Prices!#REF!"},
		{col, "Prices", "$C$2+B2+SUM(A1:D1)+SUM(2:2)", "$D$2+B2+SUM(A1:E1)+SUM(2:2)"},
		{lineShift{sheet: "My 'Q' Sheet", at: 1, n: 1}, "Other", "'My ''Q'' Sheet'!A1", "'My ''Q'' Sheet'!A2"},
	} {
		if got := moveFormula(c.f, c.own, c.s); got != c.w {
			t.Errorf("%s on %s through %+v: %s, want %s", c.f, c.own, c.s, got, c.w)
		}
	}
}

func TestMoveSqrefShrinksAndDrops(t *testing.T) {
	del := lineShift{sheet: "S", at: 5, n: 3, del: true}
	for in, want := range map[string]string{
		"D2:D25":         "D2:D22",
		"D5:D7":          "",
		"D6 D2:D3 B4:B9": "D2:D3 B4:B6",
		"A:A":            "A:A",
	} {
		if got := moveSqref(in, del); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	ins := lineShift{sheet: "S", at: 26, n: 2}
	if got := moveSqref("D2:D25 D26", ins); got != "D2:D25 D28" {
		t.Errorf("an insertion just below a range: %q", got)
	}
}

// A row or column edit names the view's places; the ones after another on the
// same sheet are renumbered through it.
func TestLineEditRenumbersThroughTheEditsBeforeIt(t *testing.T) {
	var done []Edit
	add := func(op, at string) Edit {
		t.Helper()
		e, err := lineEdit(op, at, done)
		if err != nil {
			t.Fatalf("%s %s: %v", op, at, err)
		}
		done = append(done, e)
		return e
	}
	if e := add("insert-rows", "Prices!10:12"); e.Index != 10 || e.Count != 3 || e.Range != "10:12" {
		t.Fatalf("%+v", e)
	}
	if e := add("delete-rows", "Prices!$15"); e.Index != 18 || e.Count != 1 || e.Op != DeleteRows {
		t.Fatalf("%+v", e)
	}
	if e := add("insert-rows", "Prices!4"); e.Index != 4 {
		t.Fatalf("%+v", e)
	}
	if e := add("delete-rows", "Other!15"); e.Index != 15 {
		t.Fatalf("another sheet: %+v", e)
	}
	if e := add("insert-columns", "'Prices'!b:c"); e.Index != 2 || e.Count != 2 || e.Sheet != "Prices" || e.Range != "B:C" {
		t.Fatalf("columns: %+v", e)
	}
	// The view's row 20 is past the three inserted at 10, the one at 4 and the
	// one deleted at 15.
	if e := add("delete-rows", "Prices!20"); e.Index != 23 {
		t.Fatalf("%+v", e)
	}
	for _, c := range []struct{ op, at string }{{"delete-rows", "Prices!15"}, {"delete-rows", "Prices!9:10"}, {"insert-rows", "Prices!20"}} {
		if _, err := lineEdit(c.op, c.at, done); err == nil || !strings.Contains(err.Error(), "earlier edit") {
			t.Errorf("%s %s: %v", c.op, c.at, err)
		}
	}
}

func TestMoveCommentsAndDrawingsOnAColumnEdit(t *testing.T) {
	s := lineShift{sheet: "S", cols: true, at: 2, n: 1, del: true} // column B goes
	threaded := []byte(`<ThreadedComments><threadedComment ref="B2" id="{1}"><text>a</text></threadedComment><threadedComment ref="C2" id="{2}"/><threadedComment ref="A9" id="{3}"><text>c</text></threadedComment></ThreadedComments>`)
	got := string(moveComments(threaded, s, threadedEl))
	if strings.Contains(got, `{1}`) || !strings.Contains(got, `<threadedComment ref="B2" id="{2}"/>`) || !strings.Contains(got, `ref="A9"`) {
		t.Errorf("threaded comments: %s", got)
	}
	// A one-cell drawing keeps its size; an absolute one doesn't move.
	drawing := []byte(`<xdr:wsDr><xdr:twoCellAnchor editAs="oneCell"><xdr:from><xdr:col>3</xdr:col><xdr:colOff>10</xdr:colOff><xdr:row>0</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from><xdr:to><xdr:col>5</xdr:col><xdr:colOff>7</xdr:colOff><xdr:row>2</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to></xdr:twoCellAnchor>` +
		`<xdr:oneCellAnchor><xdr:from><xdr:col>1</xdr:col><xdr:colOff>99</xdr:colOff><xdr:row>4</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from><xdr:ext cx="1" cy="1"/></xdr:oneCellAnchor>` +
		`<xdr:absoluteAnchor><xdr:pos x="0" y="0"/></xdr:absoluteAnchor></xdr:wsDr>`)
	want := `<xdr:wsDr><xdr:twoCellAnchor editAs="oneCell"><xdr:from><xdr:col>2</xdr:col><xdr:colOff>10</xdr:colOff><xdr:row>0</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from><xdr:to><xdr:col>4</xdr:col><xdr:colOff>7</xdr:colOff><xdr:row>2</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to></xdr:twoCellAnchor>` +
		`<xdr:oneCellAnchor><xdr:from><xdr:col>1</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>4</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from><xdr:ext cx="1" cy="1"/></xdr:oneCellAnchor>` +
		`<xdr:absoluteAnchor><xdr:pos x="0" y="0"/></xdr:absoluteAnchor></xdr:wsDr>`
	if got := string(moveDrawing(drawing, s)); got != want {
		t.Errorf("drawing:\n%s\nwant\n%s", got, want)
	}
}

// A rule whose every cell goes is removed, and a validation list left empty
// goes with its last rule, as does an extension left with nothing in it.
func TestMoveRulesDropsWhatHasNoCellsLeft(t *testing.T) {
	s := lineShift{sheet: "S", at: 2, n: 3, del: true}
	x := []byte(`<worksheet><sheetData/><conditionalFormatting sqref="A2:A4"><cfRule type="expression" priority="1"><formula>A2&gt;0</formula></cfRule></conditionalFormatting>` +
		`<dataValidations count="1"><dataValidation type="whole" sqref="B3"><formula1>0</formula1></dataValidation></dataValidations>` +
		`<extLst><ext uri="{78C0D931-6437-407d-A8EE-F0AAD7539E65}"><x14:conditionalFormattings><x14:conditionalFormatting><x14:cfRule type="expression"><xm:f>A2</xm:f></x14:cfRule><xm:sqref>A3</xm:sqref></x14:conditionalFormatting></x14:conditionalFormattings></ext></extLst></worksheet>`)
	if got := string(moveRules(x, "S", s)); got != `<worksheet><sheetData/></worksheet>` {
		t.Errorf("%s", got)
	}
}
