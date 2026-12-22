// Command retryfails runs go test, and when a test fails reruns it alone, up to twice,
// before calling the run failed: what this repository's AGENTS.md asks of a person
// whose test fails once under load. CI uses it, where a shared runner is slow at
// moments a laptop isn't and one such moment anywhere in the suite used to fail the
// whole run. A test that fails alone as well still fails the run. One that passes alone
// is named, as a warning on GitHub, so it can be fixed rather than forgotten.
//
// A package that fails with no test failing, because it didn't build, panicked outside
// a test or ran out of time, is not retried.
//
// Usage, with flags in their -name=value form, before the packages:
//
//	go run ./scripts/retryfails -race -timeout=45m ./...
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const tries = 2

// event is one line of go test -json (cmd/test2json).
type event struct {
	Action  string
	Package string
	Test    string
	Output  string
}

func main() {
	var flags, pkgs []string
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
		} else {
			pkgs = append(pkgs, a)
		}
	}
	failed, broken, err := run(append(append([]string{"test", "-json"}, flags...), pkgs...))
	if err != nil {
		fmt.Fprintln(os.Stderr, "retryfails:", err)
		os.Exit(1)
	}
	if len(broken) > 0 {
		fmt.Fprintf(os.Stderr, "retryfails: failed with no test failing, not retried: %s\n", strings.Join(broken, " "))
		os.Exit(1)
	}
	if len(failed) == 0 {
		return
	}
	again := keep(flags)
	var flaky, real []string
	for _, pkg := range sorted(failed) {
		left := failed[pkg]
		for try := 1; try <= tries && len(left) > 0; try++ {
			fmt.Fprintf(os.Stderr, "retryfails: %s: rerunning %s alone (try %d of %d)\n", pkg, strings.Join(left, " "), try, tries)
			args := append(append([]string{"test", "-json", "-count=1", "-run=" + only(left)}, again...), pkg)
			f, b, err := run(args)
			if err != nil {
				fmt.Fprintln(os.Stderr, "retryfails:", err)
				os.Exit(1)
			}
			still := f[pkg]
			if len(b) > 0 {
				still = left
			}
			for _, t := range left {
				if !slices.Contains(still, t) {
					flaky = append(flaky, pkg+" "+t)
				}
			}
			left = still
		}
		for _, t := range left {
			real = append(real, pkg+" "+t)
		}
	}
	for _, t := range flaky {
		fmt.Fprintf(os.Stderr, "retryfails: flaky, passed alone: %s\n", t)
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			fmt.Printf("::warning title=Flaky test::%s failed in the full run and passed alone\n", t)
		}
	}
	if len(real) > 0 {
		fmt.Fprintf(os.Stderr, "retryfails: failed alone as well: %s\n", strings.Join(real, ", "))
		os.Exit(1)
	}
}

// run runs go with args, writes the tests' own output as go test would, and returns
// the top-level tests that failed in each package, and the packages that failed with
// no test failing. An error is go not running at all, or output it can't read.
func run(args []string) (failed map[string][]string, broken []string, err error) {
	cmd := exec.Command("go", args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	failed = map[string][]string{}
	pkgFailed := map[string]bool{}
	// -json runs the tests verbosely. A test's lines are held until it ends and are
	// written only if it failed, so the log reads as go test's own would.
	held := map[[2]string][]string{}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		var e event
		if json.Unmarshal(line, &e) != nil || e.Action == "" {
			// Not an event: go's own words, such as a build error.
			fmt.Println(string(line))
			continue
		}
		key := [2]string{e.Package, e.Test}
		switch e.Action {
		case "build-output":
			fmt.Print(e.Output)
		case "output":
			switch {
			case e.Test != "":
				held[key] = append(held[key], e.Output)
			case e.Output != "PASS\n" && !strings.HasPrefix(e.Output, "=== "):
				fmt.Print(e.Output)
			}
		case "pass", "skip":
			delete(held, key)
		case "fail":
			for _, o := range held[key] {
				fmt.Print(o)
			}
			delete(held, key)
			if e.Test == "" {
				pkgFailed[e.Package] = true
			} else if top, _, _ := strings.Cut(e.Test, "/"); !slices.Contains(failed[e.Package], top) {
				failed[e.Package] = append(failed[e.Package], top)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	// A test cut off by a panic or the timeout never ends: what it said is shown.
	for _, lines := range held {
		for _, o := range lines {
			fmt.Print(o)
		}
	}
	werr := cmd.Wait()
	if _, ok := werr.(*exec.ExitError); werr != nil && !ok {
		return nil, nil, werr
	}
	for pkg := range pkgFailed {
		if len(failed[pkg]) == 0 {
			broken = append(broken, pkg)
		}
	}
	sort.Strings(broken)
	if werr != nil && len(failed) == 0 && len(broken) == 0 {
		// go failed and said nothing a test did: nothing here is a flake.
		broken = append(broken, "(go test: "+werr.Error()+")")
	}
	return failed, broken, nil
}

// keep is the flags a rerun takes from the first run: all but which tests and how often.
func keep(flags []string) []string {
	var out []string
	for _, f := range flags {
		name, _, _ := strings.Cut(strings.TrimLeft(f, "-"), "=")
		if name != "run" && name != "count" && name != "json" {
			out = append(out, f)
		}
	}
	return out
}

func only(tests []string) string {
	q := make([]string, len(tests))
	for i, t := range tests {
		q[i] = regexp.QuoteMeta(t)
	}
	return "^(" + strings.Join(q, "|") + ")$"
}

func sorted(m map[string][]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
