//go:build unix

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools/gosearch"
)

func runSearch(t *testing.T, env Env, in searchInput) (searchOutput, Result) {
	t.Helper()
	res, err := Search{}.Run(context.Background(), newCall(t, "search", in), env)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var out searchOutput
	if !res.IsError {
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out, res
}

func TestSearchFindsMatchesInPathOrder(t *testing.T) {
	useSearchEngine(t)
	env, sink := newEnv(t)
	writeFile(t, env.Workspace, "b.txt", "x\nneedle two\n")
	writeFile(t, env.Workspace, "a.txt", "needle one\n")
	writeFile(t, env.Workspace, "sub/c.txt", "needle three\n")
	out, res := runSearch(t, env, searchInput{Pattern: "needle"})
	if res.IsError {
		t.Fatalf("failed: %s", res.Output)
	}
	want := "a.txt:1:needle one\nb.txt:2:needle two\nsub/c.txt:1:needle three\n"
	if out.Matches != want {
		t.Errorf("got %q, want %q", out.Matches, want)
	}
	if out.Truncated || out.Note != "" {
		t.Errorf("got %+v", out)
	}
	call := sink.lastCall(t)
	if call.Status != "completed" || call.ToolKind != "search" || call.Title != "needle" {
		t.Errorf("logged %+v", call)
	}
}

func TestSearchNoMatchesIsNotAnError(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "hay\n")
	out, res := runSearch(t, env, searchInput{Pattern: "needle"})
	if res.IsError || out.Matches != "" || !strings.HasPrefix(out.Note, "no matches") {
		t.Errorf("got %+v, IsError %v", out, res.IsError)
	}
}

func TestSearchOptions(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "a.go", "Needle a.b\naxb\n")
	writeFile(t, env.Workspace, "b.txt", "needle\n")
	writeFile(t, env.Workspace, "sub/c.go", "needle\n")
	writeFile(t, env.Workspace, "ctx.md", "before\nmark\nafter\n")

	tests := []struct {
		name string
		in   searchInput
		want string
	}{
		{"case sensitive by default", searchInput{Pattern: "Needle"}, "a.go:1:Needle a.b\n"},
		{"ignore case", searchInput{Pattern: "NEEDLE", IgnoreCase: true, Glob: "*.txt"}, "b.txt:1:needle\n"},
		{"regex", searchInput{Pattern: "a.b$"}, "a.go:1:Needle a.b\na.go:2:axb\n"},
		{"literal", searchInput{Pattern: "a.b", Literal: true}, "a.go:1:Needle a.b\n"},
		{"glob", searchInput{Pattern: "needle", Glob: "*.go"}, "sub/c.go:1:needle\n"},
		{"path", searchInput{Pattern: "needle", Path: "sub"}, "sub/c.go:1:needle\n"},
		{"file", searchInput{Pattern: "needle", Path: "b.txt"}, "b.txt:1:needle\n"},
		{"absolute path", searchInput{Pattern: "needle", Path: filepath.Join(env.Workspace, "b.txt")},
			filepath.Join(env.Workspace, "b.txt") + ":1:needle\n"},
		{"context", searchInput{Pattern: "mark", Context: 1}, "ctx.md-1-before\nctx.md:2:mark\nctx.md-3-after\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, res := runSearch(t, env, tt.in)
			if res.IsError || out.Matches != tt.want {
				t.Errorf("got %q, want %q (%s)", out.Matches, tt.want, res.Output)
			}
		})
	}
}

func TestSearchSkipsHiddenAndIgnoredFiles(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, ".ignore", "ignored.txt\n")
	writeFile(t, env.Workspace, "ignored.txt", "needle\n")
	writeFile(t, env.Workspace, ".hidden", "needle\n")
	writeFile(t, env.Workspace, "seen.txt", "needle\n")
	out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
	if out.Matches != "seen.txt:1:needle\n" {
		t.Errorf("got %q", out.Matches)
	}
}

func TestSearchIgnoresUserConfig(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "NEEDLE\n")
	t.Setenv("RIPGREP_CONFIG_PATH", writeFile(t, t.TempDir(), "ripgreprc", "--ignore-case\n"))
	out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
	if !strings.HasPrefix(out.Note, "no matches") {
		t.Errorf("got %+v", out)
	}
}

func TestSearchPatternAndPathCannotBeFlags(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "--pre=evil\n")
	writeFile(t, env.Workspace, "--files", "needle\n")

	out, _ := runSearch(t, env, searchInput{Pattern: "--pre=evil"})
	if out.Matches != "a.txt:1:--pre=evil\n" {
		t.Errorf("pattern: %q", out.Matches)
	}
	out, _ = runSearch(t, env, searchInput{Pattern: "needle", Path: "--files"})
	if out.Matches != "--files:1:needle\n" {
		t.Errorf("path: %q", out.Matches)
	}
}

func TestSearchStopsAtTheLimit(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "many.txt", strings.Repeat("needle\n", 100_000))
	out, res := runSearch(t, env, searchInput{Pattern: "needle"})
	if res.IsError {
		t.Fatalf("failed: %s", res.Output)
	}
	if got := strings.Count(out.Matches, "\n"); got != maxSearchLines {
		t.Errorf("%d lines", got)
	}
	if !out.Truncated || !strings.Contains(out.Note, "more matches exist") {
		t.Errorf("got truncated=%v note=%q", out.Truncated, out.Note)
	}
}

func TestSearchStopsRipgrepAtTheLimit(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	env.Sandbox = sandboxFunc(func(c Command) (Command, error) {
		c.Argv = []string{"/bin/sh", "-c", fmt.Sprintf(
			"echo $$ > pid; i=0; while [ $i -le %d ]; do echo a:$i:x; i=$((i+1)); done; exec sleep 300", maxSearchLines)}
		return c, nil
	})
	finished := make(chan searchOutput, 1)
	go func() {
		out, _ := runSearch(t, env, searchInput{Pattern: "x"})
		finished <- out
	}()
	pid := pidFrom(t, filepath.Join(env.Workspace, "pid"))
	killAtEnd(t, pid)
	select {
	case out := <-finished:
		if !out.Truncated {
			t.Errorf("got %+v", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("search kept waiting after it had all it would keep")
	}
	requireGone(t, pid)
}

func TestSearchCapsContext(t *testing.T) {
	argv := strings.Join(searchArgv("rg", searchInput{Pattern: "x", Context: 1000}), " ")
	if !strings.Contains(argv, fmt.Sprintf("--context=%d ", maxSearchContext)) {
		t.Errorf("argv %s", argv)
	}
}

func TestSearchExactlyAtTheLimitIsComplete(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "many.txt", strings.Repeat("needle\n", maxSearchLines))
	out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
	if out.Truncated || strings.Count(out.Matches, "\n") != maxSearchLines {
		t.Errorf("truncated=%v lines=%d", out.Truncated, strings.Count(out.Matches, "\n"))
	}
}

func TestSearchCutsLongLines(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "needle"+strings.Repeat("x", 100_000)+"\n")
	out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
	if len(out.Matches) > 2*maxSearchColumns || !strings.HasPrefix(out.Matches, "a.txt:1:needle") {
		t.Errorf("%d bytes: %.40q", len(out.Matches), out.Matches)
	}
}

func TestSearchByteCap(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	long := strings.Repeat("x", 900)
	writeFile(t, env.Workspace, "a.txt", strings.Repeat("needle"+long+"\n", maxSearchLines-1))
	out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
	if !out.Truncated || len(out.Matches) > maxSearchBytes || !strings.HasSuffix(out.Matches, "\n") {
		t.Errorf("truncated=%v, %d bytes", out.Truncated, len(out.Matches))
	}
}

func TestSearchErrors(t *testing.T) {
	useSearchEngine(t)
	env, sink := newEnv(t)
	tests := []struct {
		name string
		in   searchInput
		want string
	}{
		{"no pattern", searchInput{}, "pattern is required"},
		{"bad regex", searchInput{Pattern: "("}, "regex parse error"},
		{"missing path", searchInput{Pattern: "x", Path: "nope"}, "nope"},
		{"negative context", searchInput{Pattern: "x", Context: -1}, "negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, res := runSearch(t, env, tt.in)
			if msg := errorOf(t, res); !strings.Contains(msg, tt.want) {
				t.Errorf("message %q", msg)
			}
			if status := sink.lastCall(t).Status; status != "failed" {
				t.Errorf("status %q", status)
			}
		})
	}
}

func TestSearchKeepsMatchesWhenSomePathsFail(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "needle\n")
	// ripgrep searches both and fails with exit 2 for the second.
	env.Sandbox = sandboxFunc(func(c Command) (Command, error) {
		c.Argv = append(c.Argv, "nope")
		return c, nil
	})
	out, res := runSearch(t, env, searchInput{Pattern: "needle", Path: "a.txt"})
	if res.IsError || !strings.Contains(out.Matches, "needle") || !strings.Contains(out.Note, "nope") {
		t.Errorf("got %+v, IsError %v", out, res.IsError)
	}
}

func TestSearchWorksWithoutRipgrep(t *testing.T) {
	env, _ := newEnv(t)
	hideRipgrep(t)
	writeFile(t, env.Workspace, "a.txt", "needle\n")
	var ran []string
	env.Sandbox = sandboxFunc(func(c Command) (Command, error) {
		ran = c.Argv
		return c, nil
	})
	out, res := runSearch(t, env, searchInput{Pattern: "needle"})
	if res.IsError || out.Matches != "a.txt:1:needle\n" {
		t.Errorf("got %+v, IsError %v", out, res.IsError)
	}
	self, _ := os.Executable()
	if len(ran) < 3 || ran[0] != self || ran[1] != gosearch.Arg || ran[2] != "--no-config" {
		t.Errorf("ran %q", ran)
	}
}

// Whichever program runs, the sandbox is asked to confine that one command, and it is
// told to read no config.
func TestSearchCommandIsConfinedAndIgnoresConfig(t *testing.T) {
	for _, engine := range []string{"builtin", "rg"} {
		t.Run(engine, func(t *testing.T) {
			if engine == "rg" {
				if _, err := exec.LookPath("rg"); err != nil {
					t.Skip("rg is not installed")
				}
			} else {
				hideRipgrep(t)
			}
			env, _ := newEnv(t)
			writeFile(t, env.Workspace, "a.txt", "NEEDLE\n")
			t.Setenv("RIPGREP_CONFIG_PATH", writeFile(t, t.TempDir(), "ripgreprc", "--ignore-case\n--pre=false\n"))
			var asked [][]string
			env.Sandbox = sandboxFunc(func(c Command) (Command, error) {
				asked = append(asked, c.Argv)
				return c, nil
			})
			out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
			if len(asked) != 1 || !slices.Contains(asked[0], "--no-config") {
				t.Errorf("sandbox was asked %q", asked)
			}
			if !strings.HasPrefix(out.Note, "no matches") {
				t.Errorf("a config applied: %+v", out)
			}
		})
	}
}

func TestSearchRefusedBySandboxRunsNothing(t *testing.T) {
	env, _ := newEnv(t)
	hideRipgrep(t)
	env.Sandbox = sandboxFunc(func(Command) (Command, error) { return Command{}, errors.New("no") })
	_, res := runSearch(t, env, searchInput{Pattern: "x"})
	if msg := errorOf(t, res); !strings.Contains(msg, "sandbox refused") {
		t.Errorf("message %q", msg)
	}
}

// slowSearch replaces ripgrep with something that prints a match and hangs,
// holding the group's only process, so timeouts and cancels can be seen.
func slowSearch(pid string) sandboxFunc {
	return func(c Command) (Command, error) {
		c.Argv = []string{"/bin/sh", "-c", fmt.Sprintf("echo a.txt:1:early; echo $$ > %s; exec sleep 300", pid)}
		return c, nil
	}
}

func TestSearchTimesOut(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	env.Sandbox = slowSearch("pid")
	res, err := Search{Timeout: 2 * time.Second}.Run(context.Background(), newCall(t, "search", searchInput{Pattern: "x"}), env)
	if err != nil {
		t.Fatal(err)
	}
	var out searchOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if res.IsError || !out.Truncated || !strings.Contains(out.Note, "stopped after") || out.Matches != "a.txt:1:early\n" {
		t.Errorf("got %+v, IsError %v", out, res.IsError)
	}
	requireGone(t, pidFrom(t, filepath.Join(env.Workspace, "pid")))
}

func TestSearchHonoursCancel(t *testing.T) {
	useSearchEngine(t)
	env, sink := newEnv(t)
	env.Sandbox = slowSearch("pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	finished := make(chan error, 1)
	go func() {
		_, err := Search{}.Run(ctx, newCall(t, "search", searchInput{Pattern: "x"}), env)
		finished <- err
	}()
	pid := pidFrom(t, filepath.Join(env.Workspace, "pid"))
	killAtEnd(t, pid)
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	requireGone(t, pid)
	if status := sink.lastCall(t).Status; status != "cancelled" {
		t.Errorf("status %q", status)
	}
}

func TestHeadLines(t *testing.T) {
	h := newHeadLines(2, 100)
	for _, chunk := range []string{"a", "b\nc", "d\n"} {
		if _, err := h.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if h.isFull() {
		t.Error("full with nothing dropped")
	}
	if _, err := h.Write([]byte("e\n")); err != nil {
		t.Fatal(err)
	}
	if !h.isFull() {
		t.Error("not full")
	}
	if got := h.text(searchInput{Path: "x"}); got != "ab\ncd\n" {
		t.Errorf("text %q", got)
	}
}

func TestSearchNoMatchesSaysWhatItSkipped(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, ".env.example", "needle=1\n")
	writeFile(t, env.Workspace, ".git/HEAD", "needle\n")
	out, _ := runSearch(t, env, searchInput{Pattern: "needle"})
	if out.Matches != "" || !strings.Contains(out.Note, "no matches") || !strings.Contains(out.Note, "hidden=true") {
		t.Errorf("got %+v", out)
	}
	out, _ = runSearch(t, env, searchInput{Pattern: "needle", Hidden: true})
	if out.Matches != ".env.example:1:needle=1\n" || out.Note != "" {
		t.Errorf("hidden: got %+v", out)
	}
	// A glob can't bring .git back, nor can the model name it by glob.
	out, _ = runSearch(t, env, searchInput{Pattern: "needle", Hidden: true, Glob: ".git/**"})
	if out.Matches != "" || strings.Contains(out.Note, "hidden=true") {
		t.Errorf("glob: got %+v", out)
	}
	out, _ = runSearch(t, env, searchInput{Pattern: "zzz", Hidden: true})
	if strings.Contains(out.Note, "hidden") {
		t.Errorf("a search that did include hidden files says nothing of them: %+v", out)
	}
}

func TestSearchModes(t *testing.T) {
	useSearchEngine(t)
	env, _ := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "needle\nneedle\nother\n")
	writeFile(t, env.Workspace, "b/c.txt", "needle\n")
	writeFile(t, env.Workspace, "d.txt", "other\n")
	for _, tt := range []struct{ mode, want string }{
		{"", "a.txt:1:needle\na.txt:2:needle\nb/c.txt:1:needle\n"},
		{"lines", "a.txt:1:needle\na.txt:2:needle\nb/c.txt:1:needle\n"},
		{"files", "a.txt\nb/c.txt\n"},
		{"count", "a.txt:2\nb/c.txt:1\n"},
	} {
		out, res := runSearch(t, env, searchInput{Pattern: "needle", Mode: tt.mode})
		if res.IsError || out.Matches != tt.want {
			t.Errorf("mode %q: got %+v %s", tt.mode, out, res.Output)
		}
	}
	// Context has nothing to say in a list.
	out, _ := runSearch(t, env, searchInput{Pattern: "needle", Mode: "count", Context: 2})
	if out.Matches != "a.txt:2\nb/c.txt:1\n" {
		t.Errorf("count with context: %q", out.Matches)
	}
	_, res := runSearch(t, env, searchInput{Pattern: "needle", Mode: "--files"})
	if msg := errorOf(t, res); !strings.Contains(msg, "mode must be lines, files or count") {
		t.Errorf("message %q", msg)
	}
}

func TestSearchModeAndHiddenFlagsAreFixedStrings(t *testing.T) {
	argv := searchArgv("rg", searchInput{Pattern: "-e x", Mode: modeFiles, Hidden: true, Glob: "*.go"})
	got := strings.Join(argv, " ")
	for _, want := range []string{"--files-with-matches", "--hidden --glob=!.git", "--regexp=-e x -- ."} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if strings.Contains(got, "--null") {
		t.Errorf("files mode ends paths with newlines: %s", got)
	}
	if strings.Index(got, "--glob=*.go") > strings.Index(got, "--glob=!.git") {
		t.Errorf(".git exclusion must come last: %s", got)
	}
}
