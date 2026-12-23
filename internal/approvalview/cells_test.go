package approvalview

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/describe"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// museumRows are the cells of a web job's workbook, as an agent wrote them in one edit:
// a header and a row for each of three museums.
var museumRows = [][]string{
	{"Museum", "Address", "Monday-Thursday", "Friday", "Saturday-Sunday", "Closed", "Notes", "Source", "Checked"},
	{"National Gallery", "Trafalgar Square, London WC2N 5DN", "10:00-18:00", "10:00-21:00", "10:00-18:00", "24-26 December and 1 January", "Free general admission", "https://www.nationalgallery.org.uk/visiting/plan-your-visit", "2026-12-18"},
	{"V&A (South Kensington)", "Cromwell Road, London SW7 2RL", "10:00-17:45", "10:00-22:00", "10:00-17:45", "Not stated on website", "On Fridays some galleries close after 17:45; galleries begin clearing 30 minutes before closing", "https://www.vam.ac.uk/visit", "2026-12-18"},
	{"Science Museum", "Exhibition Road, London SW7 2DD", "10:00-18:00", "10:00-18:00", "10:00-18:00", "24-26 December", "Last entry 17:15; galleries start to close 30 minutes before closing", "https://www.sciencemuseum.org.uk/visit", "2026-12-18"},
}

// museumAsk is the call as the session asked about it, a cd first and ask_person,
// for the header and the first museum, in one set. museumAskOf is the same for any
// of the rows, from the sheet's row first.
func museumAsk(t *testing.T, preview bool) event.ApprovalRequest {
	t.Helper()
	return museumAskOf(t, preview, museumRows[:2], 1)
}

// museumAskOf is one set of rows, as the agent writes it. With preview, it carries
// the change omni worked out, as the loop's preview of a plain omni doc edit does.
func museumAskOf(t *testing.T, preview bool, rows [][]string, first int) event.ApprovalRequest {
	t.Helper()
	at := fmt.Sprintf("Sheet1!A%d:%c%d", first, 'A'+len(rows[0])-1, first+len(rows)-1)
	edit, _ := json.Marshal(map[string]any{"op": "set", "at": at, "values": rows})
	command := `cd /Users/someone/omni-qa-x127 && omni doc edit "museum hours.xlsx" --hash "sha256:aff16a67c0f73aaacb3952e61484d1285ce8b8af90df2ec5199936c738292b19" --edit '` + string(edit) + `'`
	raw, _ := json.Marshal(map[string]any{"command": command, "ask_person": true})
	r := event.ApprovalRequest{
		Subject: event.Subject{Type: "tool", Tool: "bash", Command: string(raw), Unasked: 3},
		Title:   "Allow omni to run this command?", ReasonCode: event.ReasonPolicy,
		Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	if preview {
		d := &event.DocumentPreview{Path: "museum hours.xlsx", Before: "sha256:a", After: "sha256:b"}
		for i, row := range rows {
			for j, v := range row {
				d.Cells = append(d.Cells, event.DocumentCell{Sheet: "Sheet1", Cell: fmt.Sprintf("%c%d", 'A'+j, first+i), After: &event.CellValue{Kind: event.CellText, Value: v}})
			}
		}
		d.Changes = len(d.Cells)
		d.Patch = strings.Repeat("@@ added cell; after sheet \"Sheet1\" @@\n+ Sheet1!1:1 (A1) A1 x\n", d.Changes)
		r.Subject.Document = d
		r.Subject.Unasked = 0
	}
	return r
}

func dialog(t *testing.T, r event.ApprovalRequest, short bool) string {
	t.Helper()
	var b strings.Builder
	Head(&b, r, longestSession, true, longestWhy, short)
	if err := Body(&b, r, short); err != nil {
		t.Fatal(err)
	}
	if err := Rest(&b, r); err != nil {
		t.Fatal(err)
	}
	Tail(&b, r, event.AllowOnce)
	return Visible(b.String())
}

// The museum job's edits were refused as too long to show: the dialog showed the
// command, and the command is long, so the agent wrote a row at a time, each asked
// as a command nobody could put in plain words. Previewed, the dialog shows the cells
// as a table, every value whole and marked, says in plain words what it does, and
// leaves out the command, which a yes doesn't run. The whole table fits in one ask,
// with as many columns as a web job writes, notes and all.
func TestATableIsAskedAboutAsItsCells(t *testing.T) {
	if raw, previewed := dialog(t, museumAsk(t, false), false), dialog(t, museumAsk(t, true), false); personprompt.Rows(previewed) >= personprompt.Rows(raw) {
		t.Errorf("the table takes %d rows, the command it came as %d", personprompt.Rows(previewed), personprompt.Rows(raw))
	}
	r := museumAsk(t, true)
	if !Fits(r, true) {
		t.Fatalf("the previewed table doesn't fit:\n%s", dialog(t, r, true))
	}
	got := dialog(t, r, false)
	if personprompt.Check(got) != nil {
		got = dialog(t, r, true)
	}
	t.Logf("%d rows:\n%s", personprompt.Rows(got), got)
	for _, want := range []string{
		"Fill in 18 cells across 2 rows of “museum hours.xlsx”",
		"A yes saves exactly the change below. The command itself isn't run.",
		"document: edits «museum hours.xlsx», 18 cells filled in",
		"in the sheet «Sheet1»:",
		"row 1: A «Museum», B «Address», C «Monday-Thursday»",
		"row 2: A «National Gallery»",
		"H «https://www.nationalgallery.org.uk/visiting/plan-your-visit», I «2026-12-18»",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the dialog doesn't say %q", want)
		}
	}
	for _, not := range []string{"omni doc edit", "--hash", "can't say", "unasked", "files that steps"} {
		if strings.Contains(got, not) {
			t.Errorf("the dialog says %q", not)
		}
	}
	if line, ok := describe.Step(r); !ok || line != "Fill in 18 cells across 2 rows of “museum hours.xlsx”" {
		t.Errorf("the card's line is %q %v", line, ok)
	}

	for name, rows := range map[string][][]string{"9 columns": museumRows, "11 columns": museumRows11()} {
		if whole := museumAskOf(t, true, rows, 1); !Fits(whole, true) {
			t.Errorf("the whole table of %s doesn't fit:\n%s", name, dialog(t, whole, true))
		}
	}
}

// museumRows11 is museumRows with two more columns of long words, as the agent wrote
// them in a live drive of the museum job.
func museumRows11() [][]string {
	var out [][]string
	for i, r := range museumRows {
		row := append([]string{}, r...)
		if i == 0 {
			row = append(row, "Last entry", "Accessibility")
		} else {
			row = append(row, "45 minutes before closing", "Step-free access via the main entrance; wheelchairs available to borrow free of charge at the cloakroom")
		}
		out = append(out, row)
	}
	return out
}

// Values are the page's words: each is marked whole, a text that reads as a number
// or a formula is told from one, a sheet's name is marked, and what would draw as
// nothing is shown.
func TestATablesValuesAreShownAsValues(t *testing.T) {
	d := event.DocumentPreview{Path: "t.xlsx", Changes: 6, Cells: []event.DocumentCell{
		{Sheet: "Sheet1 row 9: A «x»", Cell: "A2", After: &event.CellValue{Kind: event.CellText, Value: "=SUM(A1)"}},
		{Sheet: "Sheet1 row 9: A «x»", Cell: "B2", After: &event.CellValue{Kind: event.CellFormula, Value: "=SUM(A1)"}},
		{Sheet: "Sheet1 row 9: A «x»", Cell: "C2", After: &event.CellValue{Kind: event.CellNumber, Value: "5"}},
		{Sheet: "Sheet1 row 9: A «x»", Cell: "D2", After: &event.CellValue{Kind: event.CellText, Value: "a»\n, E2 «b\u202e"}},
		{Sheet: "Sheet1 row 9: A «x»", Cell: "E2", Before: &event.CellValue{Kind: event.CellText, Value: "old"}, After: &event.CellValue{Kind: "date", Value: "2026-12-18"}},
		{Sheet: "Sheet1 row 9: A «x»", Cell: "F2", Before: &event.CellValue{Kind: event.CellBool, Value: "TRUE"}},
	}}
	var b strings.Builder
	if !DocumentDialog(&b, d) {
		t.Fatal("not whole")
	}
	got := Visible(b.String())
	want := "document: edits «t.xlsx», 4 cells filled in, 1 cell changed, 1 cell emptied\n" +
		"in the sheet «Sheet1 row 9: A \\u00abx\\u00bb»:\n" +
		`row 2: A «=SUM(A1)», B the formula «=SUM(A1)», C the number «5», D «a\u00bb\n, E2 \u00abb\u202e», E «old» → «2026-12-18» («date»), F the true-or-false «TRUE» → empty` + "\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if personprompt.Check(got) != nil {
		t.Fatal("the table can't be shown")
	}
}

// A change that isn't all cells, or that was cut, is the patch as ever, and one cut
// short is never asked: Fits refuses it before anyone is shown it, as the dialog would.
func TestADocumentThatCantBeShownWholeDoesntFit(t *testing.T) {
	r := museumAsk(t, true)
	r.Subject.Document.Cut = true
	if Fits(r, true) {
		t.Error("a cut change fits")
	}
	r = museumAsk(t, true)
	r.Subject.Document.Cells = nil
	if Fits(r, true) {
		t.Error("72 lines of patch fit")
	}
	r = museumAsk(t, true)
	r.Subject.Document.Changes++
	var b strings.Builder
	DocumentDialog(&b, *r.Subject.Document)
	if !strings.Contains(b.String(), "|") || strings.Contains(b.String(), "row 1:") {
		t.Errorf("cells that aren't the whole change were shown as it:\n%s", b.String())
	}
}

// The command is left out only of a plain previewed bash edit: one that also asks for
// access or sites, or a script's edit step, shows all of what it runs.
func TestOnlyAPlainPreviewedEditLeavesItsCommandOut(t *testing.T) {
	plain := museumAsk(t, true)
	if !Previewed(plain) {
		t.Fatal("the museum edit isn't previewed")
	}
	for name, change := range map[string]func(*event.Subject){
		"escalated": func(s *event.Subject) { s.Escalation = "network" },
		"hosts":     func(s *event.Subject) { s.Hosts = []string{"example.com:443"} },
		"a script":  func(s *event.Subject) { s.Tool = "mcp_script" },
		"a step":    func(s *event.Subject) { s.Action = &event.Action{} },
		// A change the preview couldn't put as cells, a format say, is in the command.
		"no cells":        func(s *event.Subject) { s.Document.Cells = nil },
		"no change":       func(s *event.Subject) { s.Document.Cells, s.Document.Changes = nil, 0 },
		"more than cells": func(s *event.Subject) { s.Document.Changes++ },
		"cut":             func(s *event.Subject) { s.Document.Cut = true },
		"omitted":         func(s *event.Subject) { s.Document.Omitted = 1 },
	} {
		r := museumAsk(t, true)
		change(&r.Subject)
		if Previewed(r) {
			t.Errorf("%s: previewed", name)
		}
		var b strings.Builder
		if err := Body(&b, r, false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), "omni doc edit") {
			t.Errorf("%s: the command isn't shown", name)
		}
	}
}

// museumRows12 is a web job's table of four rows of twelve cells: a column for each day,
// long notes and a source. One row over what a dialog holds, it was once refused, split
// into scratch files, joined, and refused again.
var museumRows12 = [][]string{
	{"Museum", "Location", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday", "Closed days", "Notes", "Source (official website)"},
	{"National Gallery", "Trafalgar Square, London WC2N 5DN", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201321:00", "10:00\u201318:00", "10:00\u201318:00", "24, 25 and 26 December; 1 January", "Open daily. Friday lates until 21:00. Christmas 2026: extended hours 10:00\u201319:00 on 27\u201330 December and 2\u20133 January; closes at 18:00 on Thursday 31 December.", "https://www.nationalgallery.org.uk/visiting/plan-your-visit"},
	{"V&A (V&A South Kensington)", "Cromwell Road, London SW7 2RL", "10:00\u201317:45", "10:00\u201317:45", "10:00\u201317:45", "10:00\u201317:45", "10:00\u201322:00", "10:00\u201317:45", "10:00\u201317:45", "24, 25 and 26 December", "Some galleries close after 17:45 on Fridays. Galleries start clearing 30 minutes before closing. Early closing at 17:45 on Friday 1 January 2027.", "https://www.vam.ac.uk/south-kensington/visit"},
	{"Science Museum", "Exhibition Road, London SW7 2DD", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201318:00", "10:00\u201318:00", "24, 25 and 26 December", "Last entry 17:15. Galleries start to close 30 minutes before the museum closes.", "https://www.sciencemuseum.org.uk/visit"},
}

// The whole table fits one ask, with every cell named and every value there.
func TestAWeekOfHoursFitsInOneAsk(t *testing.T) {
	r := museumAskOf(t, true, museumRows12, 1)
	if !Fits(r, true) {
		t.Fatalf("the table doesn't fit:\n%s", dialog(t, r, true))
	}
	got := dialog(t, r, true)
	for _, want := range []string{
		"48 cells filled in",
		"C to F each «10:00\u201318:00», G «10:00\u201321:00», H to I each «10:00\u201318:00», J «24, 25 and 26 December; 1 January»",
		"C to I each «10:00\u201318:00»",
		"L «https://www.sciencemuseum.org.uk/visit»",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the dialog doesn't say %q:\n%s", want, got)
		}
	}
	if parts, tooLong := Split(r, true); len(parts) != 1 || tooLong != "" {
		t.Errorf("a table that fits is split: %q %q", parts, tooLong)
	}
}

// Cells are said together only when they are side by side in one row, all filled in
// from empty, with one value of one kind; and a value that spells out a run of cells is
// still inside its marks.
func TestOnlyTheSameValueSideBySideIsSaidOnce(t *testing.T) {
	text := func(v string) *event.CellValue { return &event.CellValue{Kind: event.CellText, Value: v} }
	num := func(v string) *event.CellValue { return &event.CellValue{Kind: event.CellNumber, Value: v} }
	cell := func(sheet, name string, before, after *event.CellValue) event.DocumentCell {
		return event.DocumentCell{Sheet: sheet, Cell: name, Before: before, After: after}
	}
	d := event.DocumentPreview{Path: "t.xlsx", Cells: []event.DocumentCell{
		cell("S", "A1", nil, text("5")), cell("S", "B1", nil, num("5")), cell("S", "C1", nil, num("5")), // kinds differ
		cell("S", "E1", nil, num("5")), // not beside C
		cell("S", "Z2", nil, text("x")), cell("S", "AA2", nil, text("x")), cell("S", "AB2", nil, text("X")),
		cell("S", "A3", text("old"), text("n")), cell("S", "B3", text("old"), text("n")), cell("S", "C3", nil, text("n")), // changed
		cell("S", "A4", text("n"), nil), cell("S", "B4", text("n"), nil), // emptied
		cell("S", "A5", nil, text("a\u200b")), cell("S", "B5", nil, text("a")), // look the same
		cell("S", "C5", nil, text("\u0430")), cell("S", "D5", nil, text("\u0430")),
		cell("S", "A6", nil, text("y», B to Z each «y")), cell("S", "B6", nil, text("y")),
		cell("T", "C6", nil, text("y")), // another sheet
	}}
	d.Changes = len(d.Cells)
	var b strings.Builder
	if !DocumentDialog(&b, d) {
		t.Fatal("not whole")
	}
	want := "document: edits «t.xlsx», 15 cells filled in, 2 cells changed, 2 cells emptied\n" +
		"in the sheet «S»:\n" +
		"row 1: A «5», B to C each the number «5», E the number «5»\n" +
		"row 2: Z to AA each «x», AB «X»\n" +
		"row 3: A «old» → «n», B «old» → «n», C «n»\n" +
		"row 4: A «n» → empty, B «n» → empty\n" +
		`row 5: A «a\u200b», B «a», C to D each «\u0430»` + "\n" +
		`row 6: A «y\u00bb, B to Z each \u00aby», B «y»` + "\n" +
		"in the sheet «T»:\n" +
		"row 6: C «y»\n"
	if got := Visible(b.String()); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// A table too long for the dialog comes back as parts that fit, each by the dialog's own
// measure, covering every cell once and in order. A cell too long by itself has no split.
func TestATableTooLongIsSplitIntoPartsThatFit(t *testing.T) {
	big := append([][]string{}, museumRows12...)
	for i := range 5 {
		row := append([]string{}, museumRows12[1+i%3]...)
		row[0] = fmt.Sprintf("Museum %d", i)
		big = append(big, row)
	}
	r := museumAskOf(t, true, big, 1)
	if Fits(r, true) {
		t.Fatal("nine wide rows fit")
	}
	parts, tooLong := Split(r, true)
	if tooLong != "" || len(parts) < 2 || len(parts) > 4 {
		t.Fatalf("%q %q", parts, tooLong)
	}
	next := 1
	for _, p := range parts {
		var a, b int
		if _, err := fmt.Sscanf(p, `rows %d to %d of the sheet "Sheet1"`, &a, &b); err != nil {
			if _, err := fmt.Sscanf(p, `row %d of the sheet "Sheet1"`, &a); err != nil {
				t.Fatalf("%q: %v", p, err)
			}
			b = a
		}
		if a != next || !Fits(museumAskOf(t, true, big[a-1:b], a), true) {
			t.Errorf("%q: starts at %d, not %d, or doesn't fit", p, a, next)
		}
		next = b + 1
	}
	if next != len(big)+1 {
		t.Errorf("the parts stop before row %d: %q", next, parts)
	}

	// One row too long for a dialog is split by its cells.
	wide := []string{}
	for i := range 8 {
		wide = append(wide, fmt.Sprintf("%d ", i)+strings.Repeat("words of a long note ", 20))
	}
	parts, tooLong = Split(museumAskOf(t, true, [][]string{wide}, 3), true)
	if tooLong != "" || len(parts) < 2 || !strings.HasPrefix(parts[0], "A3 to ") || !strings.HasSuffix(parts[len(parts)-1], ` to H3 of the sheet "Sheet1"`) {
		t.Errorf("%q %q", parts, tooLong)
	}

	parts, tooLong = Split(museumAskOf(t, true, [][]string{{"a", strings.Repeat("words of a long note ", 400)}}, 1), true)
	if parts != nil || tooLong != `B1 of the sheet "Sheet1"` {
		t.Errorf("%q %q", parts, tooLong)
	}
	if parts, tooLong := Split(museumAskOf(t, false, big, 1), true); parts != nil || tooLong != "" {
		t.Errorf("a command with no change was split: %q %q", parts, tooLong)
	}
}
