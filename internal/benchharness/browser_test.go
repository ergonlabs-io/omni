package benchharness

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/benchharness/quillmere"
)

// TestBrowserTasksFollowTheFormat checks the browser tasks in browser/: each is a
// repo task, public and made up, built on BrowserImage, names a made-up site or
// approved live hosts only, carries the shared checker unchanged, and has a browser
// reference solution the scripted oracle can run. Their oracles need Chrome in that
// image, so they are run with --scripted-oracle (see the README), not here.
func TestBrowserTasksFollowTheFormat(t *testing.T) {
	shared, err := os.ReadFile(filepath.Join("browser", "browsercheck.py"))
	must(t, err)
	entries, err := os.ReadDir("browser")
	must(t, err)
	var test0 []byte
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n++
		task, err := LoadTask(filepath.Join("browser", e.Name()))
		must(t, err)
		for _, p := range CheckRepoTask(task) {
			// The base image is built on this machine and tagged by its architecture.
			if !strings.HasSuffix(p.Msg, "its Dockerfile names an architecture") {
				t.Errorf("%s", p)
			}
		}
		if task.Visibility != VisibilityPublic || task.Par == 0 || task.Category != "browser" {
			t.Errorf("%s: a browser task is public, in category browser, and sets a par", task.ID)
		}
		switch {
		case task.Site != "" && len(task.Live) > 0:
			t.Errorf("%s: a task is on a made-up site or live hosts, not both", task.ID)
		case task.Site != "":
			if !slices.Contains(quillmere.Names(), task.Site) {
				t.Errorf("%s: no site %q", task.ID, task.Site)
			}
			if !strings.Contains(task.Instruction, SiteOrigin) {
				t.Errorf("%s: the instruction doesn't name the site at %s", task.ID, SiteOrigin)
			}
		case len(task.Live) > 0:
			for _, h := range task.Live {
				if !slices.Contains(LiveHosts, h) {
					t.Errorf("%s: live host %s isn't approved", task.ID, h)
				}
			}
		default:
			t.Errorf("%s: names no [browser] site or live hosts", task.ID)
		}
		copied, err := os.ReadFile(filepath.Join(task.Dir, "tests", "browsercheck.py"))
		must(t, err)
		if !bytes.Equal(copied, shared) {
			t.Errorf("%s: tests/browsercheck.py differs from browser/browsercheck.py", task.ID)
		}
		test, err := os.ReadFile(filepath.Join(task.Dir, "tests", "test.sh"))
		must(t, err)
		if test0 == nil {
			test0 = test
		} else if !bytes.Equal(test, test0) {
			t.Errorf("%s: tests/test.sh differs from the other browser tasks'", task.ID)
		}
		dockerfile, err := os.ReadFile(filepath.Join(task.Dir, "environment", "Dockerfile"))
		must(t, err)
		if !bytes.HasPrefix(dockerfile, []byte("FROM "+BrowserImage+"\nWORKDIR /app\n")) {
			t.Errorf("%s: a browser task is built on %s, in /app", task.ID, BrowserImage)
		}
		steps, ok, err := browserOracle(task)
		if err != nil || !ok || len(steps) < 2 {
			t.Errorf("%s: solution/browser.json: %v (found %v, %d steps)", task.ID, err, ok, len(steps))
		}
		browserSteps := 0
		for _, s := range steps {
			if s.Tool == "mcp" {
				browserSteps++
			}
		}
		if browserSteps == 0 {
			t.Errorf("%s: the reference solution never uses the browser", task.ID)
		}
	}
	if n < 9 {
		t.Errorf("%d browser tasks, want at least the 9 mock-site tasks", n)
	}
}

func TestFillRefsTakesTheRefOnTheLineNamed(t *testing.T) {
	last := []byte(`[{"type":"tool_result","content":[{"type":"text","text":"- radio \"P1\" [ref=e7]\n- radio \"P2\" [ref=e8]\n- button \"Save ticket\" [ref=f1e12]"}]}]`)
	got, err := fillRefs(map[string]any{"server": BrowserServer, "arguments": map[string]any{"ref": "{{ref:P2}}"}}, last)
	must(t, err)
	if got["arguments"].(map[string]any)["ref"] != "e8" {
		t.Fatalf("got %v", got)
	}
	got, err = fillRefs(map[string]any{"arguments": map[string]any{"ref": "{{ref:Save ticket}}"}}, last)
	if err != nil || got["arguments"].(map[string]any)["ref"] != "f1e12" {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := fillRefs(map[string]any{"ref": "{{ref:P9}}"}, last); err == nil {
		t.Fatal("a missing ref should stop the oracle")
	}
}
