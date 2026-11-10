//go:build unix

package tools

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The built-in search has to say what rg says, or a model gets different answers
// depending on what the machine has. This runs both over one tree.
func TestBuiltinSearchMatchesRipgrep(t *testing.T) {
	rg, err := exec.LookPath("rg")
	if err != nil {
		t.Skip("rg is not installed")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, dir, ".git/HEAD", "ref\n")
	writeFile(t, dir, ".git/info/exclude", "excluded.txt\n")
	writeFile(t, dir, ".gitignore", "build/\n*.log\n!keep.log\n/rooted.txt\ndocs/**/gen\n")
	writeFile(t, dir, ".ignore", "plain.txt\n")
	writeFile(t, dir, "a.txt", "needle one\nother\nneedle two\n\n\n\n\nneedle three\n")
	writeFile(t, dir, "b.go", "package b // Needle\n")
	writeFile(t, dir, "sub/c.go", "needle\n")
	writeFile(t, dir, "sub/.gitignore", "inner.txt\n!/c.go\n")
	writeFile(t, dir, "sub/inner.txt", "needle\n")
	writeFile(t, dir, "sub/deep/rooted.txt", "needle\n")
	writeFile(t, dir, "rooted.txt", "needle\n")
	writeFile(t, dir, "build/out.txt", "needle\n")
	writeFile(t, dir, "x.log", "needle\n")
	writeFile(t, dir, "keep.log", "needle\n")
	writeFile(t, dir, "plain.txt", "needle\n")
	writeFile(t, dir, "excluded.txt", "needle\n")
	writeFile(t, dir, ".hidden/h.txt", "needle\n")
	writeFile(t, dir, "docs/a/b/gen", "needle\n")
	writeFile(t, dir, "docs/a/keep.md", "needle\n")
	writeFile(t, dir, "bin.dat", "needle\x00\nneedle\n")
	writeFile(t, dir, "long.txt", "needle"+strings.Repeat("é", 800)+"\nshort\n")
	writeFile(t, dir, "weird name.txt", "needle é\n")
	if err := os.Symlink("a.txt", dir+"/link.txt"); err != nil {
		t.Fatal(err)
	}

	tests := []searchInput{
		{Pattern: "needle"},
		{Pattern: "needle", IgnoreCase: true},
		{Pattern: "n.edle", Literal: true},
		{Pattern: "needle", Context: 1},
		{Pattern: "needle|other", Context: 2},
		{Pattern: "needle", Glob: "*.go"},
		{Pattern: "needle", Glob: "!*.go"},
		{Pattern: "needle", Glob: "*.log"},
		{Pattern: "needle", Glob: "sub/*"},
		{Pattern: "needle", Path: "sub"},
		{Pattern: "needle", Path: "sub/inner.txt"},
		{Pattern: "needle", Path: "docs"},
		{Pattern: "^$", Path: "a.txt"},
		{Pattern: "nothing-matches-this"},
		{Pattern: "[a-z]+ \\d"},
		{Pattern: "needle", Hidden: true},
		{Pattern: "needle", Hidden: true, Glob: ".git/**"},
		{Pattern: "needle", Hidden: true, Glob: "*.md"},
		{Pattern: "ref", Hidden: true},
		{Pattern: "needle", Mode: "files"},
		{Pattern: "needle", Mode: "files", Hidden: true},
		{Pattern: "needle", Mode: "files", Path: "sub"},
		{Pattern: "needle", Mode: "count"},
		{Pattern: "needle", Mode: "count", Hidden: true, Context: 3},
		{Pattern: "nothing-matches-this", Mode: "files"},
	}
	for _, in := range tests {
		t.Run(in.Pattern+"/"+in.Glob+"/"+in.Path+"/"+in.Mode+fmt.Sprint(in.Hidden), func(t *testing.T) {
			want, wantCode := runArgv(t, dir, searchArgv(rg, in))
			argv := searchArgv(self, in)
			got, gotCode := runArgv(t, dir, append([]string{self, "__omni-search"}, argv[1:]...))
			if got != want || gotCode != wantCode {
				t.Errorf("exit %d, want %d\ngot:\n%q\nwant:\n%q", gotCode, wantCode, got, want)
			}
		})
	}
}

func runArgv(t *testing.T, dir string, argv []string) (string, int) {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "RIPGREP_CONFIG_PATH=")
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	if err == nil {
		return out.String(), 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return out.String(), ee.ExitCode()
	}
	t.Fatal(err)
	return "", 0
}
