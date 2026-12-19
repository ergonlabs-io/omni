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
	Head(&b, r, strings.Repeat("W", longestName), "", true, longestWhy, short)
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
