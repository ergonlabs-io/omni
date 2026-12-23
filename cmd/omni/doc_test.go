package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestDocHelpFollowsTheCLIShape(t *testing.T) {
	t.Parallel()
	for _, section := range []string{"USAGE\n", "EXAMPLES\n", "EDITS\n", "FLAGS\n", "EXIT STATUS\n"} {
		if !strings.Contains(docHelp, section) {
			t.Errorf("omni doc --help has no %s", section)
		}
	}
	// Examples before flags, as 09-cli-design says.
	if strings.Index(docHelp, "EXAMPLES") > strings.Index(docHelp, "FLAGS") {
		t.Error("examples come after flags")
	}
	if !strings.Contains(docHelp, "python-docx, openpyxl or\npython-pptx") {
		t.Error("the help doesn't steer away from the python libraries")
	}
	if !strings.Contains(helpText(), "    doc ") {
		t.Error("omni --help doesn't list doc")
	}
	inv, err := ParseArgs([]string{"doc", "--help"})
	if err != nil || inv.Subcommand != "doc" || inv.Agent != "" {
		t.Fatalf("doc parsed as %+v, %v", inv, err)
	}
}

func TestDocArgs(t *testing.T) {
	t.Parallel()
	a, err := parseDocArgs([]string{"edit", "r.docx", "--hash", "sha256:ab", "--edit", `{"op":"replace","at":"p1","find":"a","with":"b"}`, "--edit={\"op\":\"insert\",\"after\":\"p1\",\"text\":\"x\"}", "--out", "o.docx", "--json"})
	if err != nil {
		t.Fatal(err)
	}
	if err := loadEdits(a, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	if a.Req.Verb != "edit" || a.Req.Hash != "sha256:ab" || len(a.Req.Edits) != 2 || a.Req.Out != "o.docx" || !a.Req.JSON || a.Req.Files[0] != "r.docx" {
		t.Fatalf("%+v", a.Req)
	}
	a, err = parseDocArgs([]string{"edit", "r.docx", "--hash", "h", "--edits", "-"})
	if err != nil {
		t.Fatal(err)
	}
	if err := loadEdits(a, strings.NewReader(`[{"op":"delete-slide","at":"s2"},{"op":"add-slide","after":"start"}]`)); err != nil || len(a.Req.Edits) != 2 {
		t.Fatalf("%v %d", err, len(a.Req.Edits))
	}
	a, err = parseDocArgs([]string{"new", "bills.xlsx", "--json"})
	if err != nil || a.Req.Verb != "new" || len(a.Req.Files) != 1 || !a.Req.JSON {
		t.Fatalf("new: %v %+v", err, a)
	}
	a, err = parseDocArgs([]string{"read", "paper.pdf", "--pages", "40-60", "--offset", "2"})
	if err != nil || len(a.Req.Pages) != 21 || a.Req.Pages[0] != 40 || a.Req.Offset != 2 {
		t.Fatalf("%v %+v", err, a.Req)
	}
	a, err = parseDocArgs([]string{"render", "d.pptx", "--pages", "1,3-5"})
	if err != nil || len(a.Req.Pages) != 4 || a.Req.Pages[3] != 5 {
		t.Fatalf("%v %v", err, a.Req.Pages)
	}
	a, err = parseDocArgs([]string{"look", "scan.pdf", "--pages", "2-3"})
	if err != nil || a.Req.Verb != "look" || len(a.Req.Pages) != 2 || a.Req.Files[0] != "scan.pdf" {
		t.Fatalf("%v %+v", err, a.Req)
	}
	for _, bad := range [][]string{
		{"look", "scan.pdf", "--json"},       // look shows pictures, not JSON
		{"look", "scan.pdf", "--out", "d"},   // nowhere to draw
		{"edit", "r.docx", "--edit", "{}"},   // no hash
		{"edit", "r.docx", "--hash", "h"},    // no edits
		{"read"},                             // no file
		{"read", "a.docx", "b.docx"},         // two
		{"diff", "a.docx"},                   // one
		{"read", "a.docx", "--hash", "h"},    // read takes no hash
		{"read", "a.docx", "--offset", "-1"}, // negative
		{"render", "a.pptx", "--pages", "0"}, // from 1
		{"open", "a.docx"},                   // no such verb
		{"read", "a.docx", "--json=yes"},     // a value
		{"edit", "r.docx", "--hash", "h", "--edits", "a", "--edits", "b"},
		{"edit", "r.docx", "--hash", "h", "--edit", "{}", "--replace=yes"}, // a value
		{"render", "a.pptx", "--replace"},                                  // render draws its own files
	} {
		if _, err := parseDocArgs(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	a, err = parseDocArgs([]string{"edit", "r.docx", "--hash", "h", "--edit", "{}", "--out", "o.docx", "--replace"})
	if err != nil || !a.Req.Replace || a.Req.Out != "o.docx" {
		t.Fatalf("%v %+v", err, a.Req)
	}
	a, _ = parseDocArgs([]string{"edit", "r.docx", "--hash", "h", "--edit", "[1,2"})
	if err := loadEdits(a, strings.NewReader("")); err == nil {
		t.Error("bad JSON was taken")
	}
}

func TestDocDiffTurnArgs(t *testing.T) {
	t.Parallel()
	for _, turn := range []string{"current", "turn_synthetic"} {
		a, err := parseDocArgs([]string{"diff", "--turn", turn, "--json"})
		if err != nil || a.Req.Turn != turn || !a.Req.JSON || len(a.Req.Files) != 0 {
			t.Fatalf("turn: %+v %v", a, err)
		}
	}
	for _, args := range [][]string{{"diff", "--turn", ""}, {"diff", "--turn", "current", "file.docx"}, {"read", "a.docx", "--turn", "current"}} {
		if _, err := parseDocArgs(args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

// The edits and their keys are written in three places: the table omni doc edit
// checks an edit against, its help, and the reference. The table is the contract,
// and the other two name everything in it.
func TestEveryEditAndKeyIsInTheHelpAndTheReference(t *testing.T) {
	t.Parallel()
	_, edits, ok := strings.Cut(docHelp, "\nEDITS\n")
	if !ok {
		t.Fatal("omni doc --help has no EDITS")
	}
	edits, _, _ = strings.Cut(edits, "\nFLAGS\n")
	page, err := os.ReadFile(filepath.Join("..", "..", "docs", "site", "src", "content", "docs", "reference", "omni-doc.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	for _, line := range strings.Split(string(page), "\n") {
		if cells := strings.Split(line, "|"); len(cells) >= 4 && strings.HasPrefix(strings.TrimSpace(cells[1]), "`") {
			rows[strings.Trim(strings.TrimSpace(cells[1]), "`")] = cells[2]
		}
	}
	table := docs.EditKeys()
	if len(table) == 0 {
		t.Fatal("no edits")
	}
	for op, keys := range table {
		if !strings.Contains(edits, `{"op":"`+op+`"`) {
			t.Errorf("omni doc --help shows no %s edit", op)
		}
		row, ok := rows[op]
		if !ok {
			t.Errorf("the reference has no row for %s", op)
		}
		for _, key := range keys {
			if !strings.Contains(edits, `"`+key+`"`) {
				t.Errorf("omni doc --help doesn't name %s's %q", op, key)
			}
			if ok && !strings.Contains(row, "`"+key+"`") {
				t.Errorf("the reference's row for %s doesn't name %q", op, key)
			}
		}
		if ok && len(keys) != strings.Count(row, "`")/2 {
			t.Errorf("the reference's row for %s names keys it doesn't take: %s", op, row)
		}
	}
}

// A call that fails before a session sees it says why in --json's envelope too,
// and exits as it does without --json.
func TestDocFailsInJSONBeforeASession(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		exit int
		kind string
	}{
		{[]string{"doc", "read", "report.docx", "--json"}, exitUnavailable, docwire.KindUnavailable},
		{[]string{"doc", "read", "--json"}, exitUsage, docwire.KindUsage},
		{[]string{"doc", "look", "scan.pdf", "--json"}, exitUsage, docwire.KindUsage},
		{[]string{"doc", "edit", "report.docx", "--hash", "sha256:ab", "--edit", "not json", "--json"}, exitUsage, docwire.KindUsage},
	} {
		stdout, stderr, err := omni(t, []string{docwire.DocFD + "="}, c.args...)
		var a docwire.JSONAnswer
		if jerr := json.Unmarshal([]byte(stdout), &a); jerr != nil {
			t.Errorf("%v printed %q: %v", c.args, stdout, jerr)
			continue
		}
		if exitCode(t, err) != c.exit || a.Version != docwire.JSONVersion || a.Verb != c.args[1] || a.Error == nil || a.Error.Kind != c.kind ||
			!strings.Contains(stderr, "omni: "+a.Error.Message) {
			t.Errorf("%v: exit %v, printed %q, said %q", c.args, err, stdout, stderr)
		}
		plain, _, err := omni(t, []string{docwire.DocFD + "="}, c.args[:len(c.args)-1]...)
		if plain != "" || (c.args[1] != "look" && exitCode(t, err) != c.exit) {
			t.Errorf("%v without --json: exit %v, printed %q", c.args, err, plain)
		}
	}
}

// omni doc help <kind> is a page for one kind of file: every edit that kind
// takes, with its keys, and what can't be done, short enough to read first.
func TestDocHelpForAKindOfFile(t *testing.T) {
	t.Parallel()
	for kind, ops := range docs.KindEdits() {
		page := docKindHelp[kind]
		if page == "" {
			t.Fatalf("no help for %s", kind)
		}
		if len(page) > 2600 {
			t.Errorf("the %s help is %d bytes", kind, len(page))
		}
		for _, op := range ops {
			if !strings.Contains(page, `{"op":"`+op+`"`) {
				t.Errorf("the %s help shows no %s edit", kind, op)
			}
			for _, key := range docs.EditKeys()[op] {
				// Only a Word document keeps tracked changes and their authors.
				if kind != "word" && (key == "tracked" || key == "author") {
					continue
				}
				if !strings.Contains(page, `"`+key+`"`) {
					t.Errorf("the %s help doesn't name %s's %q", kind, op, key)
				}
			}
		}
	}
	for _, page := range docKindHelp {
		if !strings.Contains(page, "CAN'T BE DONE") || !strings.Contains(page, "don't install anything") {
			t.Errorf("a help page doesn't say what can't be done: %s", page)
		}
		// Reading the help is not being refused (tools.DocHunt).
		if strings.Contains(strings.Join(strings.Fields(page), " "), tools.DocRefusedMarker) {
			t.Errorf("a help page reads as a refusal: %s", page)
		}
	}
	for args, want := range map[string]string{"help word": "word", "help pptx": "deck", "help Excel": "workbook", "help .pdf": "pdf", "help": ""} {
		a, err := parseDocArgs(strings.Fields(args))
		if err != nil || !a.Help || a.HelpFor != want {
			t.Errorf("%s: %+v %v", args, a, err)
		}
	}
	if _, err := parseDocArgs([]string{"help", "keynote"}); err == nil {
		t.Error("help took keynote")
	}
}

// A verb omni doc doesn't have is answered with the call that would work.
func TestDocVerbErrorsSayWhatToRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"Tamsin CV.docx"}, `omni doc needs a verb before the file. To see it: omni doc read "Tamsin CV.docx"`},
		{[]string{"open", "cv.docx"}, `there is no omni doc "open": use omni doc read`},
		{[]string{"update", "deck.pptx"}, `there is no omni doc "update": use omni doc edit`},
		{[]string{"convert", "a.docx"}, "use omni doc render"},
		{[]string{"frobnicate", "x"}, "the verbs are new, read, edit, render, look, diff and check"},
	} {
		_, err := parseDocArgs(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v", c.args, err)
		}
	}
}
