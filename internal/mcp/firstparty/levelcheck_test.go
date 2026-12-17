package firstparty_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// The level check a launch asks is enablement's own: a variable only so a test can
// refuse more, and nothing but a test file assigns it. Otherwise a setting or a
// program could stand in for what package enablement alone decides.
func TestOnlyTestsChangeTheLevelCheck(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == "checkLevel" {
						t.Errorf("%s assigns checkLevel", file)
					}
				}
			case *ast.UnaryExpr:
				if id, ok := n.X.(*ast.Ident); ok && n.Op == token.AND && id.Name == "checkLevel" {
					t.Errorf("%s takes checkLevel's address", file)
				}
			}
			return true
		})
	}
}
