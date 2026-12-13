package main

import (
	"reflect"
	"testing"
)

const m = module + "/"

// A small module: event at the bottom, loop on it, daemon on loop, the sandbox beside
// them, and a command whose tests alone reach the daemon.
var pkgs = []Package{
	{ImportPath: module, Dir: ".", TestDeps: []string{"go/parser"}},
	{ImportPath: m + "internal/event", Dir: "internal/event", Deps: []string{"fmt"}},
	{ImportPath: m + "internal/loop", Dir: "internal/loop", Deps: []string{"fmt", m + "internal/event"}},
	{ImportPath: m + "internal/loop/project", Dir: "internal/loop/project", Deps: []string{m + "internal/event"}},
	{ImportPath: m + "internal/daemon", Dir: "internal/daemon", Deps: []string{m + "internal/event", m + "internal/loop"}},
	{ImportPath: sandbox, Dir: "internal/tools/sandbox", Deps: []string{m + "internal/event"}},
	{ImportPath: m + "cmd/omni", Dir: "cmd/omni", TestDeps: []string{m + "internal/daemon", "testing"}},
	{ImportPath: m + "scripts/notices", Dir: "scripts/notices"},
}

func TestPlan(t *testing.T) {
	for _, c := range []struct {
		name    string
		changed []string
		want    []Entry
		sandbox bool
		guards  bool
		ignored []string
	}{
		{
			name:    "a leaf package is tested alone, with the guards",
			changed: []string{"internal/daemon/api.go"},
			want: []Entry{
				{m + "cmd/omni", "its tests import internal/daemon"},
				{m + "internal/daemon", "changed"},
			},
			guards: true,
		},
		{
			name:    "a low package brings in everything above it, and the sandbox step",
			changed: []string{"internal/event/items.go"},
			want: []Entry{
				{m + "cmd/omni", "its tests import internal/daemon, which depends on internal/event"},
				{m + "internal/daemon", "depends on internal/event"},
				{m + "internal/event", "changed"},
				{m + "internal/loop", "depends on internal/event"},
				{m + "internal/loop/project", "depends on internal/event"},
				{sandbox, "depends on internal/event"},
			},
			sandbox: true,
			guards:  true,
		},
		{
			name:    "a file in a package's testdata is that package's, not its parent's",
			changed: []string{"internal/loop/project/testdata/log.jsonl"},
			want:    []Entry{{m + "internal/loop/project", "changed"}},
		},
		{
			name:    "the sandbox itself",
			changed: []string{"internal/tools/sandbox/floor.go"},
			want:    []Entry{{sandbox, "changed"}},
			sandbox: true,
			guards:  true,
		},
		{
			name:    "files no Go package holds test nothing",
			changed: []string{"docs/site/src/index.md", "clients/ts/src/generated.ts", "AGENTS.md"},
			want:    []Entry{{module, "changed"}},
			ignored: []string{"docs/site/src/index.md", "clients/ts/src/generated.ts"},
		},
		{
			name:    "nothing changed",
			changed: nil,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := plan(c.changed, pkgs)
			if p.All {
				t.Errorf("everything, for %s", p.AllWhy)
			}
			if !reflect.DeepEqual(p.Packages, c.want) {
				t.Errorf("packages:\n got %v\nwant %v", p.Packages, c.want)
			}
			if p.Sandbox != c.sandbox || p.Guards != c.guards {
				t.Errorf("sandbox %v, guards %v; want %v, %v", p.Sandbox, p.Guards, c.sandbox, c.guards)
			}
			if !reflect.DeepEqual(p.Ignored, c.ignored) {
				t.Errorf("ignored %v, want %v", p.Ignored, c.ignored)
			}
		})
	}
}

func TestABuildFileTestsEverything(t *testing.T) {
	for _, f := range []string{"go.mod", "go.sum", "Makefile", "scripts/gate.sh"} {
		p := plan([]string{f}, pkgs)
		if !p.All || len(p.Packages) != len(pkgs) || !p.Sandbox || !p.Guards {
			t.Errorf("%s: all %v, %d of %d packages, sandbox %v, guards %v", f, p.All, len(p.Packages), len(pkgs), p.Sandbox, p.Guards)
		}
		for _, e := range p.Packages {
			if e.Why != f+" changed" {
				t.Errorf("%s: %s is in for %q", f, e.ImportPath, e.Why)
			}
		}
	}
}
