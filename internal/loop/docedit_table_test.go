package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/approvalview"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// tableDocs previews a set as docs.Service does, with the cells it fills in, over a
// file that keeps what each yes saved.
type tableDocs struct{ fileDocs }

func (d *tableDocs) PreviewEdit(_ context.Context, req docwire.CLIRequest, _ tools.Env) (tools.EditPreview, error) {
	path := filepath.Join(req.Cwd, req.Files[0])
	before, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cells []event.DocumentCell
	for _, raw := range req.Edits {
		var e struct {
			At     string
			Values [][]string
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		var first int
		if _, err := fmt.Sscanf(e.At, "Sheet1!A%d:", &first); err != nil {
			return nil, err
		}
		for i, row := range e.Values {
			for j, v := range row {
				cells = append(cells, event.DocumentCell{Sheet: "Sheet1", Cell: fmt.Sprintf("%c%d", 'A'+j, first+i), After: &event.CellValue{Kind: event.CellText, Value: v}})
			}
		}
	}
	after := append([]byte{}, before...)
	for _, c := range cells {
		after = append(after, c.Cell+"="+c.After.Value+"\n"...)
	}
	return &filePreview{d: &d.fileDocs, name: req.Files[0], path: path, before: before, after: after, cells: cells}, nil
}

// hours is a web job's table as an agent wrote it: a header, then a row of twelve cells,
// long notes among them, for each of n museums, three real ones over and over.
func hours(n int) [][]string {
	day := func(h string) []string { return []string{h, h, h, h} }
	museum := func(name, where, week, friday, closed, notes, source string) []string {
		row := append([]string{name, where}, day(week)...)
		return append(row, friday, week, week, closed, notes, source)
	}
	museums := [][]string{
		museum("National Gallery", "Trafalgar Square, London WC2N 5DN", "10:00\u201318:00", "10:00\u201321:00", "24, 25 and 26 December; 1 January",
			"Open daily. Friday lates until 21:00. Christmas 2026: extended hours 10:00\u201319:00 on 27\u201330 December and 2\u20133 January; closes at 18:00 on Thursday 31 December.",
			"https://www.nationalgallery.org.uk/visiting/plan-your-visit"),
		museum("V&A (V&A South Kensington)", "Cromwell Road, London SW7 2RL", "10:00\u201317:45", "10:00\u201322:00", "24, 25 and 26 December",
			"Some galleries close after 17:45 on Fridays. Galleries start clearing 30 minutes before closing. Early closing at 17:45 on Friday 1 January 2027.",
			"https://www.vam.ac.uk/south-kensington/visit"),
		museum("Science Museum", "Exhibition Road, London SW7 2DD", "10:00\u201318:00", "10:00\u201318:00", "24, 25 and 26 December",
			"Last entry 17:15. Galleries start to close 30 minutes before the museum closes.",
			"https://www.sciencemuseum.org.uk/visit"),
	}
	rows := [][]string{{"Museum", "Location", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday", "Closed days", "Notes", "Source (official website)"}}
	for i := range n {
		rows = append(rows, museums[i%len(museums)])
	}
	return rows
}

func setRows(t *testing.T, rows [][]string, first, last int) string {
	t.Helper()
	edit, err := json.Marshal(map[string]any{"op": "set", "at": fmt.Sprintf("Sheet1!A%d:L%d", first, last), "values": rows[first-1 : last]})
	if err != nil {
		t.Fatal(err)
	}
	return bashInput(t, "omni doc edit table.xlsx --hash sha256:aaa --edit '"+string(edit)+"'")
}

// allowAll says yes to every question until the turn ends, and returns them.
func (b *bench) allowAll() []event.ApprovalRequest {
	b.t.Helper()
	n := 0
	for {
		b.waitFor("a question or the turn's end", func(entries []event.Entry) bool {
			return len(requestsOn(entries)) > n || len(ends(entries)) > 0
		})
		asked := requestsOn(b.entries())
		if len(asked) == n {
			return asked
		}
		b.decide(asked[n].ApprovalID, event.AllowOnce)
		n++
	}
}

func tableBench(t *testing.T, calls ...string) (*bench, []event.ApprovalRequest) {
	t.Helper()
	var script []replaybackend.Exchange
	for i, input := range calls {
		script = append(script, reply(call(fmt.Sprintf("c%d", i), "bash", input)))
	}
	b := newBench(t, append(script, reply(text("done")))...)
	b.gate = true
	b.taint()
	b.file("table.xlsx", "")
	s := b.session()
	s.cfg.Documents = &tableDocs{}
	stop := b.start(s)
	b.say("go")
	asked := b.allowAll()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	return b, asked
}

// A table of three museums and a column for each day, in a session that has read web
// pages, is one question, and what is saved is every cell it showed. Before, it was
// refused, and the agent wrote it to scratch files, each of them asked about.
func TestASmallTableFromTheWebIsOneQuestion(t *testing.T) {
	t.Parallel()
	rows := hours(3)
	b, asked := tableBench(t, setRows(t, rows, 1, 4))
	if len(asked) != 1 {
		t.Fatalf("asked %d times:\n%s", len(asked), dump(b.entries()))
	}
	if d := asked[0].Subject.Document; d == nil || len(d.Cells) != 48 || !approvalview.Fits(asked[0], true) {
		t.Fatalf("the question doesn't show the table: %+v", asked[0].Subject)
	}
	saved := b.content("table.xlsx")
	if strings.Count(saved, "\n") != 48 {
		t.Fatalf("saved:\n%s", saved)
	}
}

// A table too big for one question goes back with the rows that fit, and doing just
// that asks once for each part and is never refused again. Each yes saves its own part.
func TestABigTableIsAskedInThePartsItWasTold(t *testing.T) {
	t.Parallel()
	rows := hours(8)
	b, asked := tableBench(t, setRows(t, rows, 1, 9))
	if len(asked) != 0 || b.content("table.xlsx") != "" {
		t.Fatalf("asked %d times, saved %q", len(asked), b.content("table.xlsx"))
	}
	told := string(finalCall(t, b.entries(), "c0").RawOutput)
	for _, want := range []string{"nothing was changed", "Don't write the rows to scratch files", "--edit '"} {
		if !strings.Contains(told, want) {
			t.Errorf("the agent isn't told %q: %s", want, told)
		}
	}
	var parts []string
	for _, m := range regexp.MustCompile(`rows? (\d+)(?: to (\d+))? of the sheet`).FindAllStringSubmatch(told, -1) {
		var first, last int
		fmt.Sscan(m[1], &first)
		if last = first; m[2] != "" {
			fmt.Sscan(m[2], &last)
		}
		parts = append(parts, setRows(t, rows, first, last))
	}
	if len(parts) < 2 || len(parts) > 4 {
		t.Fatalf("%d parts: %s", len(parts), told)
	}
	b, asked = tableBench(t, parts...)
	if len(asked) != len(parts) {
		t.Fatalf("%d parts, asked %d times:\n%s", len(parts), len(asked), dump(b.entries()))
	}
	if n := strings.Count(b.content("table.xlsx"), "\n"); n != 9*12 {
		t.Fatalf("saved %d cells", n)
	}
}

// What can't be asked about in any split says so, and a file of edits, or an edit omni
// can't read, is steered to the workbook rather than to more, smaller files.
func TestWhatIsTooLongIsntSentToScratchFiles(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("words of a long note ", 400)
	file, err := json.Marshal(map[string]string{"path": "edits.json", "old_str": "", "new_str": long})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		tool, input string
		want, not   string
	}{
		"one cell":     {"bash", setRows(t, [][]string{{"a", long}}, 1, 1), `B1 of the sheet \"Sheet1\" is too long to show even by itself`, "edits instead"},
		"a file":       {"edit", string(file), "Never write pieces to join afterwards", "each a short command"},
		"not readable": {"bash", bashInput(t, "omni doc edit table.xlsx --hash sha256:aaa --edit '{}' && echo "+strings.Repeat("word ", 1000)), "Run it as one plain omni doc edit", "each a short command"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, reply(call("c0", c.tool, c.input)), reply(text("done")))
			b.gate = true
			b.taint()
			b.file("table.xlsx", "")
			s := b.session()
			s.cfg.Documents = &tableDocs{}
			stop := b.start(s)
			b.say("go")
			if asked := b.allowAll(); len(asked) != 0 {
				t.Fatalf("asked: %+v", asked)
			}
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if got := string(finalCall(t, b.entries(), "c0").RawOutput); !strings.Contains(got, c.want) || strings.Contains(got, c.not) {
				t.Fatalf("%s", got)
			}
		})
	}
}
