package approvalview

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// Prose draws web text's dashes, curly quotes and ellipsis as themselves, and nothing
// else: look-alikes for the ASCII a person relies on, the dialog's own quote marks,
// spaces other than the plain one and hidden characters stay escaped as Mark escapes
// them.
func TestProseDrawsOnlyItsFewMarks(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"10:00\u201318:00", "«10:00\u201318:00»"},
		{"Gallery\u2019s \u2018best\u2019 \u2014 \u201cfree\u201d", "«Gallery\u2019s \u2018best\u2019 \u2014 \u201cfree\u201d»"},
		{"wait\u2026 then", "«wait\u2026 then»"},
		// Not these: the dialog's own quote marks, a minus, hyphens, a modifier
		// apostrophe, a prime, a no-break space, Cyrillic and Greek look-alikes, zero
		// width, a direction change, a soft hyphen.
		{"a«b»c", `«a\u00abb\u00bbc»`},
		{"\u2212\u2010\u2011\u02bc\u2032", `«\u2212\u2010\u2011\u02bc\u2032»`},
		{"10\u00a0am", `«10\u00a0am»`},
		{"p\u0430ypal \u03bf", `«p\u0430ypal \u03bf»`},
		{"a\u200bb\u202ec\u00add", `«a\u200bb\u202ec\u00add»`},
		// An ellipsis at the end would read as omni cutting the value.
		{"and more\u2026", `«and more\u2026»`},
		{"and more\u2026 x", "«and more\u2026 x»"},
		// A dash before a digit at the start would read as a minus sign; the whole
		// value is then as Mark shows it.
		{"\u20135 \u2019", `«\u20135 \u2019»`},
		{"\u2014 5", "«\u2014 5»"},
		// As Mark: a plain " stays, a backslash doubles, runs of spaces are counted.
		{`say "hi" \u2019`, `«say "hi" \\u2019»`},
		{"a   b", `«a\u{20*3}b»`},
	} {
		got := MarkProse(c.in)
		if got != c.want {
			t.Errorf("MarkProse(%q) = %s, want %s", c.in, got, c.want)
		}
		if err := personprompt.Check(Visible(got)); err != nil {
			t.Errorf("MarkProse(%q) can't be shown: %v", c.in, err)
		}
		if strings.Count(got, "«") != 1 || strings.Count(got, "»") != 1 {
			t.Errorf("MarkProse(%q) = %s: more than one quote", c.in, got)
		}
	}
	if Mark("10:00\u201318:00") != `«10:00\u201318:00»` {
		t.Error("Mark itself changed")
	}
}

// A table's text cells are prose, unless they start as a spreadsheet reads a formula; a
// formula, a number and a sheet's name stay as Mark shows them; and a change that swaps
// a dash or quote for its ASCII look-alike, alone or with other changes, is shown
// strictly on both sides, so the swap can't pass unseen.
func TestATablesTextReadsAsWritten(t *testing.T) {
	text := func(v string) *event.CellValue { return &event.CellValue{Kind: event.CellText, Value: v} }
	d := event.DocumentPreview{Path: "t.xlsx", Changes: 10, Cells: []event.DocumentCell{
		{Sheet: "Hours \u2013 2026", Cell: "A2", After: text("10:00\u201318:00")},
		{Sheet: "Hours \u2013 2026", Cell: "B2", Before: text("Gallery's"), After: text("Gallery\u2019s")},
		{Sheet: "Hours \u2013 2026", Cell: "C2", Before: text("Gallery's"), After: text("Museum\u2019s")},
		{Sheet: "Hours \u2013 2026", Cell: "D2", After: text("+cmd|\u2019 /C calc\u2019!A0")},
		{Sheet: "Hours \u2013 2026", Cell: "E2", After: text("-\u2019x\u2019")},
		{Sheet: "Hours \u2013 2026", Cell: "F2", After: &event.CellValue{Kind: event.CellFormula, Value: "=A1&\u201cx\u201d"}},
		{Sheet: "Hours \u2013 2026", Cell: "G2", After: text("\u20135")},
		{Sheet: "Hours \u2013 2026", Cell: "H2", Before: text("open\u2026"), After: text("open")},
		{Sheet: "Hours \u2013 2026", Cell: "I2", Before: text("AB-123 old"), After: text("AB\u2013123 new")},
		{Sheet: "Hours \u2013 2026", Cell: "J2", Before: text("it\u2019s 9\u201310"), After: text("it\u2019s 10\u201311")},
	}}
	var b strings.Builder
	if !DocumentDialog(&b, d) {
		t.Fatal("not whole")
	}
	got := Visible(b.String())
	want := "document: edits «t.xlsx», 5 cells filled in, 5 cells changed\n" +
		`in the sheet «Hours \u2013 2026»:` + "\n" +
		"row 2: A «10:00\u201318:00», " +
		`B «Gallery's» → «Gallery\u2019s», ` +
		`C «Gallery's» → «Museum\u2019s», ` +
		`D «+cmd|\u2019 /C calc\u2019!A0», ` +
		`E «-\u2019x\u2019», ` +
		`F the formula «=A1&\u201cx\u201d», ` +
		`G «\u20135», ` +
		`H «open\u2026» → «open», ` +
		`I «AB-123 old» → «AB\u2013123 new», ` +
		"J «it\u2019s 9\u201310» → «it\u2019s 10\u201311»" + "\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if err := personprompt.Check(got); err != nil {
		t.Fatal(err)
	}
}

// The agent's reason and a session's first message are prose; the step itself is not.
func TestTheAgentsWordsAndTheFirstMessageAreProse(t *testing.T) {
	if got := SessionWords(Session{Prompt: "Find this week\u2019s hours \u2014 three museums"}); got != "In the session whose first message begins «Find this week\u2019s hours \u2014 three museums»." {
		t.Errorf("session line: %s", got)
	}
	if got := SessionWords(Session{Name: "Hours \u2013 2026"}); got != `In the session «Hours \u2013 2026».` {
		t.Errorf("a name stays as Mark shows it: %s", got)
	}
	r := event.ApprovalRequest{Justification: "It\u2019s the museum\u2019s page \u2014 nothing else"}
	r.Subject.Tool = "bash"
	r.Subject.Command = "echo \u2018a; rm -rf ~\u2019"
	var b strings.Builder
	if err := Body(&b, r, false); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if !strings.Contains(got, "the agent says: «It\u2019s the museum\u2019s page \u2014 nothing else»\n") {
		t.Errorf("agent's words not prose:\n%s", got)
	}
	if strings.Contains(got, "\u2018a; rm") {
		t.Errorf("a command drew a curly quote as itself:\n%s", got)
	}
}
