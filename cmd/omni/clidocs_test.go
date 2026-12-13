package main

import (
	"io/fs"
	"os"
	"path/filepath"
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

// The docs site is served under a base path, which Astro doesn't add to links written
// in a page, so a link from the site's root 404s. Pages link relatively instead.
func TestDocsSiteLinksAreRelative(t *testing.T) {
	t.Parallel()
	const root = "../../docs/site/src/content/docs"
	link := regexp.MustCompile(`(\]\(|\]:\s*|href=["']|src=["'])/[^/]`)
	pages := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if ext := filepath.Ext(path); ext != ".md" && ext != ".mdx" {
			return nil
		}
		pages++
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if link.MatchString(line) {
				t.Errorf("%s:%d links from the site's root, which 404s under the base path: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages < 10 {
		t.Fatalf("found only %d pages under %s", pages, root)
	}
}
