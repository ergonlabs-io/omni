// Command checksleeps fails on a time.Sleep, or a bare <-time.After, in test code that has no reason.
//
// A sleep guesses at timing: under race or on a busy machine it flakes, and when it
// doesn't it wastes time. Wait on the event instead (a channel, the event stream, a
// hook such as "armed" or "drained"), or on a fake clock. When the sleep is the point of
// the test (a slow peer, a timeout under test), keep it and say why in a comment on the
// same line or the line above, with a reason after the colon:
//
//	time.Sleep(50 * time.Millisecond) // sleep: a slow peer is what this test sends
//
//	// sleep: the child must outlive the 10 ms lease under test
//	time.Sleep(50 * time.Millisecond)
//
// It reads Go syntax, so an aliased import, a function value (s := time.Sleep) and a
// "//" inside a string are all seen for what they are. It checks every _test.go file and
// the non-test files of test-helper packages (a directory named testenv or ending in
// "test"). It skips testdata, vendor, node_modules, dist, and hidden directories.
// <-time.After inside a select is a timeout, not a sleep, and is not flagged.
//
// Run from the repository root: go run ./scripts/checksleeps
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var reason = regexp.MustCompile(`//\s*sleep:\s*\S`)

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "node_modules" || name == "dist" || name == "bench-out") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		dir := filepath.Base(filepath.Dir(path))
		if !strings.HasSuffix(name, "_test.go") && dir != "testenv" && !strings.HasSuffix(dir, "test") {
			return nil
		}
		found, err := check(path)
		if err != nil {
			return err
		}
		bad = append(bad, found...)
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "checksleeps:", err)
		os.Exit(2)
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		fmt.Println(strings.Join(bad, "\n"))
		fmt.Printf("%d sleep(s) in test code without a reason.\n", len(bad))
		fmt.Println(`Wait on an event or a fake clock; if the sleep is the point of the test, add "// sleep: <why>" on that line or the one above.`)
		os.Exit(1)
	}
}

func check(path string) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	timeNames := map[string]bool{} // the names this file gives the time package
	for _, imp := range f.Imports {
		if imp.Path.Value != `"time"` {
			continue
		}
		name := "time"
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name != "_" && name != "." {
			timeNames[name] = true
		}
	}
	if len(timeNames) == 0 {
		return nil, nil
	}
	marked := map[int]bool{} // lines a reason covers: its own and the next
	for _, g := range f.Comments {
		for _, c := range g.List {
			if reason.MatchString(c.Text) {
				end := fset.Position(c.End()).Line
				marked[fset.Position(c.Pos()).Line] = true
				marked[end+1] = true
			}
		}
	}
	// A comm clause's receive is a select case (a timeout), not a statement that sleeps.
	selectCase := map[ast.Node]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CommClause); ok && c.Comm != nil {
			selectCase[c.Comm] = true
		}
		return true
	})
	var out []string
	flag := func(pos token.Pos, what string) {
		p := fset.Position(pos)
		if !marked[p.Line] {
			out = append(out, fmt.Sprintf("%s:%d: %s", p.Filename, p.Line, what))
		}
	}
	isTime := func(e ast.Expr, sel string) bool {
		s, ok := e.(*ast.SelectorExpr)
		if !ok || s.Sel.Name != sel {
			return false
		}
		id, ok := s.X.(*ast.Ident)
		return ok && timeNames[id.Name] && id.Obj == nil
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if isTime(n, "Sleep") {
				flag(n.Pos(), "time.Sleep")
			}
		case *ast.ExprStmt:
			if selectCase[n] {
				return true
			}
			if u, ok := n.X.(*ast.UnaryExpr); ok && u.Op == token.ARROW {
				if c, ok := u.X.(*ast.CallExpr); ok && isTime(c.Fun, "After") {
					flag(n.Pos(), "<-time.After used as a sleep")
				}
			}
		}
		return true
	})
	return out, nil
}
