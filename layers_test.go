// This test sits at the module root because it is about the whole module, and
// a package of its own would need a place in the layers it enforces.
package omni_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	module    = "github.com/ergonlabs-io/omni"
	ptyModule = "github.com/creack/pty"
)

// layer orders packages. A package may import its own layer or a lower one,
// never a higher one. Sideways imports are allowed because some are the
// design: sessionlog is written in terms of event, and peerproto in terms of
// identity.
type layer int

const (
	layerCore layer = iota
	layerProtocol
	layerServices
	layerAgents
	layerRuntime
	layerCommands
)

// layers places every package, by path relative to the module. A subpackage
// takes the place of its nearest listed parent. A package that isn't covered
// fails the test, so a new one has to be given a layer on the way in. Entries
// with no package yet are there so their first commit needs no decision here.
var layers = map[string]layer{
	"internal/appsig":       layerCore, // whether a process is omni's own signed app; imports nothing of omni's
	"internal/clientcert":   layerCore,
	"internal/downloadmark": layerCore, // the marks a browser or a mail client leaves on a download; imports nothing of omni's
	"internal/docs/docwire": layerCore, // how `omni doc` reaches the daemon; imports nothing of omni's
	"internal/config":       layerCore,
	"internal/convo":        layerCore, // which sessions held a wrapped agent's conversation; imports nothing of omni's
	"internal/enablement":   layerCore,
	"internal/event":        layerCore,
	"internal/fdpath":       layerCore, // where an open file is, as the system says; imports nothing of omni's
	"internal/glob":         layerCore,
	"internal/modelname":    layerCore,
	"internal/ownports":     layerCore, // the loopback ports omni listens on, which full access still can't reach
	"internal/personprompt": layerCore, // the system's own yes-or-no dialog, for a person's yes from the app
	"internal/policy/org":   layerCore, // the org's policy, read and checked; config narrows to it, policy applies its rules
	"internal/keychain":     layerCore, // the OS keychain, for MCP sign-ins and provider keys
	"internal/sessionbus":   layerCore,
	"internal/sessionlog":   layerCore,
	"internal/suggest":      layerCore,
	"internal/trash":        layerCore, // moves a deleted file to the Trash; imports nothing of omni's

	"internal/identity":  layerProtocol,
	"internal/peer":      layerProtocol,
	"internal/pairing":   layerProtocol, // pins a peer's key over a relay mailbox, for omni peers pair
	"internal/peerproto": layerProtocol,
	"internal/relay":     layerProtocol,

	"internal/approvalview":  layerServices, // what a person is shown before a yes, in omni approve and the dialog
	"internal/apikeys":       layerServices,
	"internal/audit":         layerServices,
	"internal/address":       layerServices,
	"internal/describe":      layerServices, // one plain line of what an approval would do
	"internal/artifacts":     layerServices,
	"internal/breaker":       layerServices,
	"internal/capacity":      layerServices,
	"internal/checkpoint":    layerServices,
	"internal/drift":         layerServices,
	"internal/egress":        layerServices,
	"internal/flags":         layerServices, // reward-hack flags over a session's recorded tool calls
	"internal/eval":          layerServices,
	"internal/inbox":         layerServices,
	"internal/keyhelper":     layerServices,
	"internal/ledger":        layerServices,
	"internal/memory":        layerServices, // a project's notes, as files; the memory server and the CLI stand on it
	"internal/mocksites":     layerServices, // seeded loopback fixtures and state checks, independent of agents
	"internal/policy":        layerServices,
	"internal/practicesite":  layerServices, // the practice site omni ships for recorded skills, served on loopback
	"internal/project":       layerServices,
	"internal/projectlink":   layerServices, // project links between paired devices: signed terms and the store
	"internal/provider":      layerServices,
	"internal/record":        layerServices,
	"internal/replaybackend": layerServices,
	"internal/schedule":      layerServices,
	"internal/tools":         layerServices,
	"internal/procmem":       layerServices, // a process group's memory, for docs and scriptrun
	"internal/scratch":       layerCore,     // temp folders a stopped process left, removed by the next
	"internal/scriptrun":     layerServices, // the runner for the script tools, which mcp drives

	"internal/docs":       layerAgents, // stages the document engine from internal/mcp/firstparty
	"internal/gate":       layerAgents,
	"internal/headless":   layerAgents,
	"internal/launcher":   layerAgents,
	"internal/loop":       layerAgents,
	"internal/mcp":        layerAgents,
	"internal/nudge":      layerAgents,
	"internal/profile":    layerAgents,
	"internal/proxy":      layerAgents,
	"internal/skills":     layerAgents,
	"internal/skillrun":   layerAgents, // a recorded skill's interpreter, over mcp's Step
	"internal/skillrec":   layerAgents, // the recorder of demonstrations, over skillrun's host
	"internal/skillstore": layerAgents, // versioned recorded skills, trials and identity-key lifecycle
	"internal/skillgen":   layerAgents, // makes a pending skill from a recording: one tool-less model call, then Go checks

	"internal/acp":          layerRuntime, // editor client of the daemon API
	"internal/benchharness": layerRuntime,
	"internal/benchbrowser": layerRuntime, // a bench build's browser launcher, over mcp/firstparty
	"internal/bridge":       layerRuntime,
	"internal/daemon":       layerRuntime,
	"internal/pdfeval":      layerRuntime, // reads PDFs through the document service
	"internal/testenv":      layerRuntime, // drives cmd/omni as processes, and imports none of it

	"cmd/omni":            layerCommands,
	"cmd/omni-bench":      layerCommands,
	"cmd/omni-relay":      layerCommands,
	"scripts/checksleeps": layerCommands, // a dev tool that reads Go syntax and imports nothing of omni
	"scripts/notices":     layerCommands, // a release tool that writes the third-party notices
	"scripts/retryfails":  layerCommands, // a CI tool that runs go test and reruns a failed test alone
	"scripts/testchanged": layerCommands, // a dev tool that runs go list and go test
	"":                    layerCommands, // the module root, which holds only this test
}

// edge is one import, from one package to another.
type edge struct{ from, to string }

// upwardDebt lists the imports that break the layer order today. It exists so
// the test can guard everything else, and it should only shrink.
var upwardDebt = map[edge]bool{}

// pkg is the part of `go list -json` the rules read.
type pkg struct {
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Deps         []string // transitive, without test-only imports
}

func TestPackagesFollowTheLayers(t *testing.T) {
	pkgs := listPackages(t)
	seen := map[string]bool{}
	for _, p := range pkgs {
		seen[p.ImportPath] = true
	}
	// An empty listing would satisfy every rule below.
	for _, want := range []string{"cmd/omni", "internal/event", "internal/proxy"} {
		if !seen[module+"/"+want] {
			t.Fatalf("go list did not report %s", want)
		}
	}
	for _, v := range check(pkgs) {
		t.Error(v)
	}
}

// TestLayerRules runs the rules on made-up packages, so each one is known to
// fire, including those about packages that don't exist yet.
func TestLayerRules(t *testing.T) {
	id := func(rel string) string { return module + "/" + rel }

	tests := []struct {
		name string
		pkg  pkg
		want string // substring of the only violation; "" means none
	}{
		{name: "downward import", pkg: pkg{ImportPath: id("internal/proxy"), Imports: []string{id("internal/glob")}}},
		{name: "standard library and third party", pkg: pkg{ImportPath: id("internal/glob"), Imports: []string{"fmt", ptyModule}}},
		{name: "sideways import", pkg: pkg{ImportPath: id("internal/sessionlog"), Imports: []string{id("internal/event")}}},
		{name: "agents to services", pkg: pkg{ImportPath: id("internal/proxy"), Imports: []string{id("internal/record")}}},
		{name: "subpackage takes its parent's layer", pkg: pkg{ImportPath: id("internal/loop/project"), Imports: []string{id("internal/provider")}}},

		{
			name: "upward import",
			pkg:  pkg{ImportPath: id("internal/record"), Imports: []string{id("internal/proxy")}},
			want: "must not import internal/proxy",
		},
		{
			name: "upward import from a test",
			pkg:  pkg{ImportPath: id("internal/glob"), TestImports: []string{id("internal/proxy")}},
			want: "must not import internal/proxy",
		},
		{
			name: "upward import from an external test",
			pkg:  pkg{ImportPath: id("internal/glob"), XTestImports: []string{id("internal/glob"), id("internal/record")}},
			want: "must not import internal/record",
		},
		{
			name: "unplaced package",
			pkg:  pkg{ImportPath: id("internal/mystery")},
			want: "no layer",
		},
		{
			name: "event imports omni",
			pkg:  pkg{ImportPath: id("internal/event"), Imports: []string{id("internal/glob")}},
			want: "event must not import",
		},
		{
			name: "proxy imports daemon",
			pkg:  pkg{ImportPath: id("internal/proxy"), Deps: []string{id("internal/daemon")}},
			want: "proxy must not depend on internal/daemon",
		},
		{
			name: "spike imported",
			pkg:  pkg{ImportPath: id("internal/proxy"), Imports: []string{id("internal/spike/foo")}},
			want: "spike",
		},

		{
			name: "relay's allowed imports",
			pkg: pkg{
				ImportPath: id("cmd/omni-relay"),
				Imports:    []string{id("internal/relay"), id("internal/peerproto"), id("internal/identity"), id("internal/event")},
				Deps:       []string{id("internal/relay"), id("internal/peerproto"), id("internal/identity"), id("internal/event"), "net/http"},
			},
		},
		{
			name: "relay imports a service",
			pkg:  pkg{ImportPath: id("cmd/omni-relay"), Imports: []string{id("internal/inbox")}},
			want: "omni-relay must not depend on internal/inbox",
		},
		{
			name: "relay reaches agent code through core",
			pkg: pkg{
				ImportPath: id("cmd/omni-relay"),
				Imports:    []string{id("internal/config")},
				Deps:       []string{id("internal/config"), id("internal/profile")},
			},
			want: "omni-relay must not depend on internal/profile",
		},
		{
			name: "relay reaches the PTY library",
			pkg:  pkg{ImportPath: id("cmd/omni-relay"), Deps: []string{ptyModule}},
			want: "omni-relay must not depend on " + ptyModule,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := check([]pkg{tt.pkg})
			switch {
			case tt.want == "" && len(got) != 0:
				t.Errorf("unexpected violations: %q", got)
			case tt.want != "" && (len(got) != 1 || !strings.Contains(got[0], tt.want)):
				t.Errorf("got %q, want one containing %q", got, tt.want)
			}
		})
	}
}

// check returns every rule the packages break.
func check(pkgs []pkg) []string {
	var out []string
	report := func(format string, args ...any) {
		out = append(out, fmt.Sprintf(format, args...))
	}
	for _, p := range pkgs {
		rel, _ := relative(p.ImportPath)
		own, placed := layerOf(rel)
		if !placed {
			report("%s has no layer: add it to the layers table in this file", rel)
		}

		for _, to := range omniImports(p) {
			switch {
			case isUnder(to, "internal/spike"):
				report("%s imports %s: spike code never reaches main", rel, to)
			case isUnder(rel, "internal/event"):
				report("event must not import omni packages, but %s imports %s", rel, to)
			default:
				if l, ok := layerOf(to); ok && placed && l > own && !upwardDebt[edge{rel, to}] {
					report("%s must not import %s: imports only point downward", rel, to)
				}
			}
		}

		// Everything p pulls in, not just what it names, because these two
		// rules are about what ends up in the binary.
		reach := slices.Concat(p.Imports, p.TestImports, p.XTestImports, p.Deps)
		slices.Sort(reach)
		for _, dep := range slices.Compact(reach) {
			to, omni := relative(dep)
			if isUnder(rel, "internal/proxy") && omni && isUnder(to, "internal/daemon") {
				report("proxy must not depend on %s: it reports through event.Sink", to)
			}
			if rel == "cmd/omni-relay" && !relayMayUse(dep) {
				report("omni-relay must not depend on %s", to)
			}
		}
	}
	return out
}

// omniImports returns the omni packages p imports, its tests included, by
// relative path.
func omniImports(p pkg) []string {
	all := slices.Concat(p.Imports, p.TestImports, p.XTestImports)
	slices.Sort(all)
	var out []string
	for _, imp := range slices.Compact(all) {
		if rel, ok := relative(imp); ok && imp != p.ImportPath {
			out = append(out, rel)
		}
	}
	return out
}

// relayMayUse reports whether cmd/omni-relay may link the package with this
// import path. The relay runs on a server, so it gets the protocol packages
// and the core, and no agent, PTY or proxy code.
func relayMayUse(importPath string) bool {
	rel, omni := relative(importPath)
	if !omni {
		return !strings.HasPrefix(importPath, ptyModule)
	}
	if l, ok := layerOf(rel); ok && l == layerCore {
		return true
	}
	return isUnder(rel, "internal/relay") || isUnder(rel, "internal/peerproto") || isUnder(rel, "internal/identity")
}

// relative strips the module from an import path, and reports whether the
// path was in the module.
func relative(importPath string) (string, bool) {
	if importPath == module {
		return "", true
	}
	return strings.CutPrefix(importPath, module+"/")
}

func layerOf(rel string) (layer, bool) {
	for p := rel; p != "."; p = path.Dir(p) {
		if l, ok := layers[p]; ok {
			return l, true
		}
	}
	return 0, false
}

func isUnder(rel, parent string) bool {
	return rel == parent || strings.HasPrefix(rel, parent+"/")
}

// openSources opens every Go file in the module. go test caches a pass against
// the files the test itself opened, and it can't see what a go list subprocess
// reads, so without this a cached pass would outlive a bad import added to
// another package.
func openSources(t *testing.T) {
	t.Helper()
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules"):
			return filepath.SkipDir
		case d.IsDir() || filepath.Ext(p) != ".go":
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		return f.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
}

func listPackages(t *testing.T) []pkg {
	t.Helper()
	openSources(t)
	out, err := exec.Command("go", "list", "-json=ImportPath,Imports,TestImports,XTestImports,Deps", "./...").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("go list: %v", err)
	}

	var pkgs []pkg
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return pkgs
		} else if err != nil {
			t.Fatalf("go list output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
}
