package nodebundle

import (
	"slices"
	"testing"
)

func lk(name string, deps ...string) Locked {
	m := map[string]string{}
	for _, d := range deps {
		m[d] = "*"
	}
	return Locked{Name: name, Dependencies: m}
}

const pkgJSON = `{"dependencies":{"agents":"1.0.0","fmt":"1.0.0"}}`

func TestPruneIsTheLockfileClosure(t *testing.T) {
	locked := []Locked{
		lk("agents", "sdk", "zod", "shared"),
		lk("fmt", "shared"),
		lk("sdk", "express", "shared", "zod"),
		lk("express", "qs"),
		lk("qs"),
		lk("zod"),
		lk("shared"),
	}
	shipped, pruned, err := Prune(locked, []byte(pkgJSON), []string{"sdk"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"express", "qs", "sdk"}; !slices.Equal(pruned, want) {
		t.Errorf("pruned %v, want %v: packages only the SDK needs go, shared ones stay", pruned, want)
	}
	names := map[string]bool{}
	for _, l := range shipped {
		names[l.Name] = true
	}
	for _, n := range []string{"agents", "fmt", "zod", "shared"} {
		if !names[n] {
			t.Errorf("%s was pruned though something kept needs it", n)
		}
	}
}

func TestPruneKeepsWhatAKeptPackageNeedsEvenOptionally(t *testing.T) {
	locked := []Locked{lk("agents", "sdk"), lk("fmt"), lk("sdk", "bin"), lk("bin")}
	locked[1].OptionalDependencies = map[string]string{"bin": "*"}
	_, pruned, err := Prune(locked, []byte(pkgJSON), []string{"sdk"})
	if err != nil || !slices.Equal(pruned, []string{"sdk"}) {
		t.Errorf("pruned %v, %v: an optional dependency of a kept package must stay", pruned, err)
	}
}

func TestPruneRefusals(t *testing.T) {
	locked := []Locked{lk("agents", "sdk"), lk("fmt"), lk("sdk")}
	if _, _, err := Prune(locked, []byte(pkgJSON), []string{"nope"}); err == nil {
		t.Error("an unlocked prune name passed")
	}
	if _, _, err := Prune(locked, []byte(pkgJSON), []string{"fmt"}); err == nil {
		t.Error("a package.json dependency was pruned")
	}
	all, pruned, err := Prune(locked, []byte(pkgJSON), nil)
	if err != nil || len(pruned) != 0 || len(all) != 3 {
		t.Errorf("no prune list must ship everything: %v %v %v", all, pruned, err)
	}
}

func TestSpecifiers(t *testing.T) {
	src := `import a from "x"; import "side"; export * from 'y/z';
const m = await import("dyn"); const r = require('req'); import.meta.resolve("@s/p");
const n = import(name); // not a literal`
	want := []string{"@s/p", "dyn", "req", "side", "x", "y/z"}
	if got := Specifiers([]byte(src)); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPackageOf(t *testing.T) {
	for spec, want := range map[string][3]string{
		"x":           {"x", ".", "true"},
		"x/y/z":       {"x", "./y/z", "true"},
		"@a/b":        {"@a/b", ".", "true"},
		"@a/b/render": {"@a/b", "./render", "true"},
		"node:fs":     {"", "", "false"},
		"fs/promises": {"fs", "./promises", "true"},
		"./local.js":  {"", "", "false"},
	} {
		n, s, ok := PackageOf(spec)
		if n != want[0] || s != want[1] || (ok && want[2] != "true") || (!ok && want[2] != "false") {
			t.Errorf("%s: %s %s %v", spec, n, s, ok)
		}
	}
}
