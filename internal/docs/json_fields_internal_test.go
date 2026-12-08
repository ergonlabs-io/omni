package docs

import (
	"flag"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

var updateFields = flag.Bool("update", false, "rewrite testdata/json-fields.txt")

// jsonFieldsFile lists every field of every verb's --json result, a line each as
// "verb<tab>path". It is the contract: a line is only ever added.
const jsonFieldsFile = "testdata/json-fields.txt"

// jsonResults are the types each verb prints as its result. A verb that prints
// something else fails TestEveryVerbPrintsItsPinnedResult.
var jsonResults = map[string]any{
	"read":        View{},
	"edit":        editAnswer{},
	"render":      renderAnswer{},
	"diff":        SemanticDiff{},
	"diff --turn": turnDiffAnswer{},
	"check":       checkAnswer{},
	"check pdf":   pdfCheckAnswer{},
}

// Within a version of --json, a result's fields are only added. This fails when a
// field a script may read is gone or renamed, and when one is added without being
// listed, so that the list is always what is printed.
func TestJSONResultFieldsAreOnlyAdded(t *testing.T) {
	var got []string
	for verb, v := range jsonResults {
		for _, p := range fieldPaths(reflect.TypeOf(v), "", map[reflect.Type]bool{}) {
			got = append(got, verb+"\t"+p)
		}
	}
	sort.Strings(got)
	if *updateFields {
		if err := os.WriteFile(jsonFieldsFile, []byte(strings.Join(got, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(jsonFieldsFile)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("--json no longer prints %q: a field of version %d can't be removed or renamed", w, 1)
		}
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			t.Errorf("--json prints %q, which %s doesn't list: run go test ./internal/docs -run TestJSONResultFieldsAreOnlyAdded -update, and add it to the reference if it is a result's own field", g, jsonFieldsFile)
		}
	}
}

// fieldPaths are the JSON paths a type marshals to: a.b for a field of an object,
// a[] for a list's items, and nothing below a value of any type.
func fieldPaths(t reflect.Type, at string, seen map[reflect.Type]bool) []string {
	switch t.Kind() {
	case reflect.Pointer:
		return fieldPaths(t.Elem(), at, seen)
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return []string{at}
		}
		return fieldPaths(t.Elem(), at+"[]", seen)
	case reflect.Map:
		return fieldPaths(t.Elem(), at+"{}", seen)
	case reflect.Struct:
		if seen[t] {
			return []string{at}
		}
		seen[t] = true
		defer delete(seen, t)
		var out []string
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if f.Anonymous && name == "" {
				out = append(out, fieldPaths(f.Type, at, seen)...)
				continue
			}
			if name == "" {
				name = f.Name
			}
			path := name
			if at != "" {
				path = at + "." + name
			}
			out = append(out, fieldPaths(f.Type, path, seen)...)
		}
		return out
	}
	return []string{at}
}
