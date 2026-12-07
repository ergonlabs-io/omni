package main

import (
	"strings"
	"testing"
)

func TestDocHelpFollowsTheCLIShape(t *testing.T) {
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
