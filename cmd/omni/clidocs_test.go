package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every command `omni --help` lists has a row in the docs site's CLI reference, so a
// new command can't ship undocumented.
func TestCLIReferenceHasEveryHelpCommand(t *testing.T) {
	t.Setenv(experimentalEnv, "")
	_, list, ok := strings.Cut(helpText(), "\nSUBCOMMANDS\n")
	list, _, ok2 := strings.Cut(list, "\nFLAGS\n")
	if !ok || !ok2 {
		t.Fatal("omni --help no longer has SUBCOMMANDS followed by FLAGS")
	}
	// A command's line is indented by four spaces and its name is padded from its
	// summary by at least two; headings and prose aren't.
	commands := regexp.MustCompile(`(?m)^    ([a-z][a-z-]*) {2,}\S`).FindAllStringSubmatch(list, -1)
	if len(commands) < 20 {
		t.Fatalf("found only %d commands in omni --help: has its layout changed?", len(commands))
	}

	const page = "../../docs/site/src/content/docs/reference/cli.md"
	raw, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	_, ref, ok := strings.Cut(string(raw), "\n## Subcommands\n")
	ref, _, ok2 = strings.Cut(ref, "\n### Experimental\n")
	if !ok || !ok2 {
		t.Fatalf("%s needs a Subcommands section with an Experimental part after the rest", page)
	}
	documented := map[string]bool{}
	for _, row := range regexp.MustCompile("(?m)^\\| `([a-z][a-z-]*)").FindAllStringSubmatch(ref, -1) {
		documented[row[1]] = true
	}
	for _, c := range commands {
		if !documented[c[1]] {
			t.Errorf("omni --help lists %q, and %s has no row for it under Subcommands", c[1], page)
		}
	}
}
