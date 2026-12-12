package omni_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// Only test code may populate the daemon or pairing trust hooks. In production
// the pool may be forwarded into PeerLinkOptions, but never supplied by a caller.
func TestRelayRootsAreOnlySetByTests(t *testing.T) {
	fset := token.NewFileSet()
	protected := func(name string) bool { return name == "daemonOptions" || name == "pairRelayRootCAs" }
	for _, root := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			report := func(n ast.Node) { t.Errorf("%s: relay trust must be set only in tests", fset.Position(n.Pos())) }
			checkTarget := func(n ast.Node) {
				ast.Inspect(n, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.Ident:
						if protected(n.Name) {
							report(n)
						}
					case *ast.SelectorExpr:
						if n.Sel.Name == "RelayRootCAs" {
							report(n)
						}
					}
					return true
				})
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						checkTarget(lhs)
					}
				case *ast.ValueSpec:
					if len(n.Values) > 0 {
						for _, name := range n.Names {
							if protected(name.Name) {
								report(n)
							}
						}
					}
				case *ast.CompositeLit:
					// PeerLinkOptions is the one forwarding site. Options itself must
					// stay empty, including positional literals.
					var name string
					switch typ := n.Type.(type) {
					case *ast.Ident:
						name = typ.Name
					case *ast.SelectorExpr:
						name = typ.Sel.Name
					}
					for _, elt := range n.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "RelayRootCAs" && name != "PeerLinkOptions" {
								report(kv)
							}
						} else if name == "Options" && (strings.HasPrefix(path, "internal/daemon/") || strings.HasPrefix(path, "cmd/omni/")) {
							report(elt)
						}
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
