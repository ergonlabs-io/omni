// Command testchanged tests what a branch changed, and everything in the module that
// depends on it, under race: the check a session runs before handing off, in place of
// the full gate, which runs once per merge.
//
// It lists the files changed against the merge base with origin/main (committed on the
// branch, uncommitted and untracked), maps each to the package whose directory holds it,
// and adds every package that imports one of those, directly or not, or whose tests do.
// A change to go.mod, go.sum, the Makefile or the gate script tests everything. It
// prints each package and why it is in the set, then runs:
//
//   - go test -race on the set;
//   - make test-sandbox, when the set has the sandbox package, whose escape tests skip
//     unless that target asks them not to;
//   - the root package's guards (layers, corpus, ...) and make check-test-sleeps, when
//     any Go file changed.
//
// -n prints the set and the commands without running them. -base names another branch
// to compare with. Run from the repository root: go run ./scripts/testchanged
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Package is what the set is worked out from, as go list gives it.
type Package struct {
	ImportPath string
	Dir        string   // relative to the repository root, with slashes; "." is the root
	Deps       []string // every package it imports, directly or not
	TestDeps   []string // what its tests import directly, in and out of the package
}

// Entry is a package in the set and why.
type Entry struct {
	ImportPath string
	Why        string
}

// Plan is what a set of changed files asks for.
type Plan struct {
	All      bool     // everything: a build file changed
	AllWhy   string   // which one
	Packages []Entry  // in import path order
	Sandbox  bool     // the sandbox's escape tests, with no skips
	Guards   bool     // the root package's guards and the sleep check
	Ignored  []string // changed files no Go package holds, such as docs or the TS client
}

// everything are the files whose change can break any package.
var everything = map[string]bool{"go.mod": true, "go.sum": true, "Makefile": true, "scripts/gate.sh": true}

const (
	module  = "github.com/ergonlabs-io/omni"
	sandbox = module + "/internal/tools/sandbox"
)

// plan works out the set from the changed files, given as repository paths with
// slashes, and the module's packages.
func plan(changed []string, pkgs []Package) Plan {
	var p Plan
	byPath := map[string]Package{}
	for _, pkg := range pkgs {
		byPath[pkg.ImportPath] = pkg
	}
	direct := map[string]bool{}
	for _, f := range changed {
		if everything[f] {
			p.All, p.AllWhy = true, f+" changed"
		}
		if strings.HasSuffix(f, ".go") {
			p.Guards = true
		}
		if pkg, ok := owner(f, pkgs); ok {
			direct[pkg.ImportPath] = true
		} else {
			p.Ignored = append(p.Ignored, f)
		}
	}
	for _, pkg := range pkgs {
		why := ""
		switch {
		case p.All:
			why = p.AllWhy
		case direct[pkg.ImportPath]:
			why = "changed"
		default:
			why = dependsOn(pkg, direct, byPath)
		}
		if why != "" {
			p.Packages = append(p.Packages, Entry{pkg.ImportPath, why})
			if pkg.ImportPath == sandbox {
				p.Sandbox = true
			}
		}
	}
	if p.All {
		p.Guards = true
	}
	sort.Slice(p.Packages, func(i, j int) bool { return p.Packages[i].ImportPath < p.Packages[j].ImportPath })
	return p
}

// owner is the package whose directory is the deepest one holding f. A file in a
// package's testdata, or one it embeds, is that package's.
func owner(f string, pkgs []Package) (Package, bool) {
	var best Package
	found := false
	for _, pkg := range pkgs {
		dir := pkg.Dir
		inside := dir == "." && !strings.Contains(f, "/") || dir != "." && strings.HasPrefix(f, dir+"/")
		if !inside {
			continue
		}
		// The root package holds only the files beside it, so one under a directory
		// with no Go package, such as docs/site, is nobody's.
		if !found || len(dir) > len(best.Dir) {
			best, found = pkg, true
		}
	}
	return best, found
}

// dependsOn says which changed package pkg imports, directly or not, or which one its
// tests reach, and "" if none.
func dependsOn(pkg Package, direct map[string]bool, byPath map[string]Package) string {
	for _, d := range pkg.Deps {
		if direct[d] {
			return "depends on " + short(d)
		}
	}
	for _, t := range pkg.TestDeps {
		if direct[t] {
			return "its tests import " + short(t)
		}
		for _, d := range byPath[t].Deps {
			if direct[d] {
				return "its tests import " + short(t) + ", which depends on " + short(d)
			}
		}
	}
	return ""
}

func short(path string) string {
	if path == module {
		return "the root package"
	}
	return strings.TrimPrefix(path, module+"/")
}

func main() {
	dry := flag.Bool("n", false, "print the set and the commands, and run nothing")
	base := flag.String("base", "origin/main", "what the branch is compared with")
	flag.Parse()
	changed, err := changedFiles(*base)
	if err != nil {
		fail(err)
	}
	pkgs, err := listPackages()
	if err != nil {
		fail(err)
	}
	p := plan(changed, pkgs)
	if len(changed) == 0 {
		fmt.Fprintf(os.Stderr, "testchanged: nothing changed against %s\n", *base)
		return
	}
	for _, e := range p.Packages {
		fmt.Fprintf(os.Stderr, "%-50s %s\n", short(e.ImportPath), e.Why)
	}
	if len(p.Ignored) > 0 {
		fmt.Fprintf(os.Stderr, "not in any Go package: %s\n", strings.Join(p.Ignored, " "))
	}
	var cmds [][]string
	// internal/docs under race is its own command, with a longer limit. Its worker is
	// the test binary, so the race build compiles the PDF engine about ten times slower,
	// and the whole package takes 24 to 29 minutes alone: no room under 30 minutes
	// once other sessions load the machine, and each of its tests is already short. The
	// gate leaves most of these tests to its plain run for the same reason
	// (DOCS_RACE_TESTS in scripts/gate.sh); here the whole package runs, with the time
	// it needs. A hang still ends the run, at an hour.
	var test, docs []string
	for _, e := range p.Packages {
		if e.ImportPath == module+"/internal/docs" {
			docs = append(docs, e.ImportPath)
		} else {
			test = append(test, e.ImportPath)
		}
	}
	if len(test) > 0 {
		cmds = append(cmds, append([]string{"go", "test", "-race", "-count=1", "-timeout=30m"}, test...))
	}
	if len(docs) > 0 {
		cmds = append(cmds, append([]string{"go", "test", "-race", "-count=1", "-timeout=60m"}, docs...))
	}
	if p.Guards {
		// The root package is in the set already when it is affected; its guards look
		// at the whole tree, so they run whenever any Go file changed.
		if !slices.ContainsFunc(p.Packages, func(e Entry) bool { return e.ImportPath == module }) {
			cmds = append(cmds, []string{"go", "test", "-count=1", "."})
		}
		cmds = append(cmds, []string{"make", "check-test-sleeps"})
	}
	if p.Sandbox {
		cmds = append(cmds, []string{"make", "test-sandbox"})
	}
	code := 0
	for _, c := range cmds {
		fmt.Fprintf(os.Stderr, "testchanged: %s\n", summary(c))
		if *dry {
			continue
		}
		cmd := exec.Command(c[0], c[1:]...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "testchanged: %s: %v\n", c[0]+" "+c[1], err)
			code = 1
		}
	}
	os.Exit(code)
}

// summary is a command as printed: a long package list is counted, not listed again.
func summary(c []string) string {
	if len(c) > 12 {
		return fmt.Sprintf("%s ... (%d packages)", strings.Join(c[:5], " "), len(c)-5)
	}
	return strings.Join(c, " ")
}

// changedFiles lists what differs from the merge base with base: committed on the
// branch, staged, unstaged and untracked, deleted files included.
func changedFiles(base string) ([]string, error) {
	mb, err := output("git", "merge-base", "HEAD", base)
	if err != nil {
		return nil, err
	}
	diff, err := output("git", "diff", "--name-only", strings.TrimSpace(mb))
	if err != nil {
		return nil, err
	}
	untracked, err := output("git", "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var files []string
	for _, f := range strings.Fields(diff + "\n" + untracked) {
		if !seen[f] {
			seen[f] = true
			files = append(files, f)
		}
	}
	return files, nil
}

// listPackages is the module's packages, with what they and their tests import.
func listPackages() ([]Package, error) {
	root, err := output("git", "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root = strings.TrimSpace(root)
	out, err := output("go", "list", "-f",
		"{{.ImportPath}}\t{{.Dir}}\t{{join .Deps \" \"}}\t{{join .TestImports \" \"}} {{join .XTestImports \" \"}}", "./...")
	if err != nil {
		return nil, err
	}
	var pkgs []Package
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 4 {
			return nil, fmt.Errorf("go list: unexpected line %q", sc.Text())
		}
		dir, err := filepath.Rel(root, f[1])
		if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, Package{ImportPath: f[0], Dir: filepath.ToSlash(dir), Deps: strings.Fields(f[2]), TestDeps: strings.Fields(f[3])})
	}
	return pkgs, sc.Err()
}

func output(name string, args ...string) (string, error) {
	var stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "testchanged:", err)
	os.Exit(2)
}
