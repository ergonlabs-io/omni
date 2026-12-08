package event

import (
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Constants on item fields must stay in the schema's examples, even when a new
// enum or value has not been added to a sample item yet.
func TestOpenEnumsCoverItemConstants(t *testing.T) {
	fieldTypes := map[string]reflect.Type{}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		switch typ.Kind() {
		case reflect.String:
			if typ.PkgPath() == reflect.TypeFor[Kind]().PkgPath() {
				fieldTypes[typ.Name()] = typ
			}
		case reflect.Struct:
			for _, field := range fieldsOf(typ) {
				walk(field.typ)
			}
		case reflect.Pointer, reflect.Slice, reflect.Array:
			walk(typ.Elem())
		case reflect.Map:
			walk(typ.Key())
			walk(typ.Elem())
		}
	}
	for _, body := range bodyTypes {
		walk(body.typ)
	}

	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(info os.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, file := range pkgs["event"].Files {
		files = append(files, file)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}}
	conf := types.Config{Importer: importer.Default(), IgnoreFuncBodies: true}
	if _, err := conf.Check(reflect.TypeFor[Kind]().PkgPath(), fset, files, info); err != nil {
		t.Fatal(err)
	}
	for ident, obj := range info.Defs {
		c, ok := obj.(*types.Const)
		if !ok || c.Val().Kind() != constant.String {
			continue
		}
		named, ok := c.Type().(*types.Named)
		if !ok {
			continue
		}
		typ, ok := fieldTypes[named.Obj().Name()]
		if !ok {
			continue
		}
		known, ok := openEnums[typ]
		if !ok {
			t.Errorf("%s: %s is missing from openEnums", fset.Position(ident.Pos()), typ)
			continue
		}
		value := constant.StringVal(c.Val())
		if !slices.Contains(known, value) {
			t.Errorf("%s: openEnums[%s] is missing %s (%q)", fset.Position(ident.Pos()), typ, c.Name(), value)
		}
	}
}
