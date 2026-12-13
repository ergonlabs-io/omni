package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"

	"github.com/ergonlabs-io/omni/internal/profile"
)

// TestEverySubcommandIsReserved reads runSubcommand's switch and checks that each
// subcommand it dispatches is a reserved name. A name that isn't reserved is taken
// for an agent, so `omni <name>` would look for an agent of that name and the
// subcommand could never run from the command line.
func TestEverySubcommandIsReserved(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "dispatch.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runSubcommand" {
			return true
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			cc, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, e := range cc.List {
				if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					name, err := strconv.Unquote(lit.Value)
					if err == nil {
						names = append(names, name)
					}
				}
			}
			return true
		})
		return false
	})
	if len(names) < 10 {
		t.Fatalf("found only %d subcommands in runSubcommand; the test has lost track of it", len(names))
	}
	for _, name := range names {
		if !profile.IsReserved(name) {
			t.Errorf("%q is dispatched as a subcommand but isn't reserved, so `omni %s` is taken for an agent", name, name)
		}
	}
}

// TestBreakerAndBrowserParseAsSubcommands checks the two that were missed.
func TestBreakerAndBrowserParseAsSubcommands(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"breaker", "browser", "report"} {
		inv, err := ParseArgs([]string{name, "--help"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if inv.Subcommand != name || inv.Agent != "" {
			t.Errorf("%s: parsed as subcommand %q, agent %q", name, inv.Subcommand, inv.Agent)
		}
	}
}
