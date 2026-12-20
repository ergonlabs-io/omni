//go:build unix

package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
)

// networked is a sandbox that says its commands reach the network, as a session's does
// with a network grant or an escalation.
type networked struct{ Unconfined }

func (networked) Confine(cmd Command) (Command, error) {
	cmd.Network = true
	return cmd, nil
}

// escalating gives the network only to a command that escalates, as a session with no
// grant does.
type escalating struct{ Unconfined }

func (escalating) Confine(cmd Command) (Command, error) {
	cmd.Network = cmd.Escalation != EscalateNone
	return cmd, nil
}

// unmarkable is a log that takes everything but a taint mark.
type unmarkable struct{ recordingSink }

func (s *unmarkable) Emit(item event.Item) error {
	if _, ok := item.Body.(event.Taint); ok {
		return errors.New("disk full")
	}
	return s.recordingSink.Emit(item)
}

// taints lists the taint marks a sink has, by source, in order.
func taints(items []event.Item) []string {
	var out []string
	for _, item := range items {
		if t, ok := item.Body.(event.Taint); ok {
			out = append(out, t.Source)
		}
	}
	return out
}

// markedBeforeOutput says the session was marked before any output of the call.
func markedBeforeOutput(t *testing.T, items []event.Item, source string) {
	t.Helper()
	marked := false
	for _, item := range items {
		switch b := item.Body.(type) {
		case event.Taint:
			if b.Source == source {
				marked = true
			}
		case event.ToolCall:
			if b.RawOutput != nil && !marked {
				t.Fatalf("output before the mark: %+v", items)
			}
		}
	}
	if !marked {
		t.Fatalf("no %s mark: %v", source, taints(items))
	}
}

func TestACommandWithNetworkTaintsBeforeItsOutput(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = networked{}
	out, _ := runBash(t, newBash(t), env, bashInput{Command: "echo fetched"})
	if !strings.Contains(out.Output, "fetched") {
		t.Fatalf("%+v", out)
	}
	markedBeforeOutput(t, sink.snapshot(), "bash:network")
	got := sink.snapshot()
	for _, item := range got {
		if tt, ok := item.Body.(event.Taint); ok && (tt.By != event.TaintPeer || item.ID != "taint:bash:network") {
			t.Fatalf("%+v", item)
		}
	}
}

func TestACommandWithNoNetworkDoesntTaint(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = escalating{}
	runBash(t, newBash(t), env, bashInput{Command: "echo local"})
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatal(got)
	}
}

// An approved escalation is network the session didn't start with, and taints the same.
func TestAnEscalationToNetworkTaints(t *testing.T) {
	env, sink := newEnv(t)
	env.Sandbox = escalating{}
	env.Gate = decide(event.AllowOnce)
	_, res := runBash(t, newBash(t), env, bashInput{Command: "echo fetched", Escalate: EscalateNetwork, Justification: "fetch"})
	if res.IsError {
		t.Fatal(string(res.Output))
	}
	markedBeforeOutput(t, sink.snapshot(), "bash:network")
}

// Partial output carries words as well as whole output does.
func TestAFailedOrTimedOutNetworkedCommandStillTaints(t *testing.T) {
	for name, in := range map[string]bashInput{
		"failed":     {Command: "echo partial; exit 3"},
		"timed out":  {Command: "echo partial; sleep 30", TimeoutMs: 50},
		"background": {Command: "echo later", Background: true},
	} {
		t.Run(name, func(t *testing.T) {
			env, sink := newEnv(t)
			env.Sandbox = networked{}
			b := newBash(t)
			b.Admit = func(context.Context) (func(), error) { return nil, errors.New("no room") }
			b.FullWait = 50 * time.Millisecond
			if in.Background {
				b.Admit = nil
			}
			runBash(t, b, env, in)
			if got := taints(sink.snapshot()); len(got) != 1 || got[0] != "bash:network" {
				t.Fatal(got)
			}
		})
	}
}

// A mark that can't be written means the command doesn't run, so nothing it could have
// printed reaches the model.
func TestACommandWhoseTaintCantBeRecordedDoesntRun(t *testing.T) {
	env, _ := newEnv(t)
	sink := &unmarkable{}
	env.Sink, env.Sandbox = sink, networked{}
	res, err := newBash(t).Run(context.Background(), newCall(t, "bash", bashInput{Command: "touch ran; echo secret-words"}), env)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || strings.Contains(string(res.Output), "secret-words") || !strings.Contains(string(res.Output), "taint could not be recorded") {
		t.Fatal(string(res.Output))
	}
	if _, err := os.Stat(filepath.Join(env.Workspace, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// outsideFile is a file in a folder that isn't the workspace, and a link to it from
// inside.
func outsideFile(t *testing.T, env Env) (file, link string) {
	t.Helper()
	file = writeFile(t, t.TempDir(), "notes.txt", "outside words\n")
	link = filepath.Join(env.Workspace, "notes.txt")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	return file, link
}

func TestReadingAFileOutsideTheProjectTaints(t *testing.T) {
	for name, pick := range map[string]func(file, link string) string{
		"by its path":          func(file, _ string) string { return file },
		"through a link in it": func(_, link string) string { return "notes.txt" },
	} {
		t.Run(name, func(t *testing.T) {
			env, sink := newEnv(t)
			file, link := outsideFile(t, env)
			out, res := runRead(t, env, readInput{Path: pick(file, link)})
			if res.IsError || !strings.Contains(out.Content, "outside words") {
				t.Fatal(string(res.Output))
			}
			markedBeforeOutput(t, sink.snapshot(), "file:read")
		})
	}
}

func TestReadingAFileInTheProjectDoesntTaint(t *testing.T) {
	env, sink := newEnv(t)
	writeFile(t, env.Workspace, "a.txt", "mine\n")
	// A link that stays inside is the project's too.
	if err := os.Symlink(filepath.Join(env.Workspace, "a.txt"), filepath.Join(env.Workspace, "b.txt")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a.txt", "b.txt", filepath.Join(env.Workspace, "a.txt")} {
		if _, res := runRead(t, env, readInput{Path: path}); res.IsError {
			t.Fatal(string(res.Output))
		}
	}
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAnOutsideReadWhoseTaintCantBeRecordedShowsNothing(t *testing.T) {
	env, _ := newEnv(t)
	sink := &unmarkable{}
	env.Sink = sink
	file, _ := outsideFile(t, env)
	_, res := runRead(t, env, readInput{Path: file})
	if !res.IsError || strings.Contains(string(res.Output), "outside words") {
		t.Fatal(string(res.Output))
	}
	for _, item := range sink.snapshot() {
		if c, ok := item.Body.(event.ToolCall); ok && strings.Contains(string(c.RawOutput), "outside words") {
			t.Fatalf("%+v", c)
		}
	}
}

func TestSearchingOutsideTheProjectTaints(t *testing.T) {
	useSearchEngine(t)
	env, sink := newEnv(t)
	file, _ := outsideFile(t, env)
	writeFile(t, env.Workspace, "in.txt", "inside words\n")
	if _, res := runSearch(t, env, searchInput{Pattern: "words"}); res.IsError {
		t.Fatal(string(res.Output))
	}
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatalf("a search of the project tainted: %v", got)
	}
	for _, path := range []string{filepath.Dir(file), "notes.txt"} {
		sink := &recordingSink{}
		env.Sink = sink
		out, res := runSearch(t, env, searchInput{Pattern: "words", Path: path})
		if res.IsError || !strings.Contains(out.Matches, "outside words") {
			t.Fatal(string(res.Output))
		}
		markedBeforeOutput(t, sink.snapshot(), "file:search")
	}
}

// A check's output goes in untainted, which only holds with no network.
func TestACheckWithNetworkDoesntRun(t *testing.T) {
	dir := t.TempDir()
	_, err := RunCheck(context.Background(), CheckCommand{Command: "touch ran", Workspace: dir, Sandbox: networked{}, Timeout: time.Minute, MaxOutput: 100})
	if err == nil || !strings.Contains(err.Error(), "without network") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// useCaches makes dirs the toolchains' caches for a test.
func useCaches(t *testing.T, dirs ...string) {
	t.Helper()
	was := Caches
	var real []string
	for _, d := range dirs {
		c, err := filepath.EvalSymlinks(d)
		if err != nil {
			t.Fatal(err)
		}
		real = append(real, c)
	}
	Caches = func() []string { return real }
	t.Cleanup(func() { Caches = was })
}

// Reading a toolchain's or a dependency's cache doesn't taint, by the user's ruling. A
// link out of one does, and so does a search there.
func TestReadingTheModuleCacheDoesntTaint(t *testing.T) {
	env, sink := newEnv(t)
	cache := t.TempDir()
	useCaches(t, cache)
	lib := writeFile(t, cache, "example.com/lib@v1.0.0/lib.go", "package lib\n")
	if _, res := runRead(t, env, readInput{Path: lib}); res.IsError {
		t.Fatal(string(res.Output))
	}
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatalf("a read of the cache tainted: %v", got)
	}

	outside := writeFile(t, t.TempDir(), "notes.txt", "outside words\n")
	link := filepath.Join(cache, "example.com", "lib@v1.0.0", "notes.txt")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, res := runRead(t, env, readInput{Path: link}); res.IsError {
		t.Fatal(string(res.Output))
	}
	if got := taints(sink.snapshot()); len(got) != 1 || got[0] != "file:read" {
		t.Fatalf("a link out of the cache: %v", got)
	}
}

// A search only reads, so the caches are the project's for it too, and a link out of one
// still taints.
func TestSearchingTheModuleCacheDoesntTaint(t *testing.T) {
	useSearchEngine(t)
	env, sink := newEnv(t)
	cache := t.TempDir()
	useCaches(t, cache)
	writeFile(t, cache, "lib/lib.go", "package lib // words\n")
	for _, path := range []string{cache, filepath.Join(cache, "lib")} {
		if out, res := runSearch(t, env, searchInput{Pattern: "words", Path: path}); res.IsError || !strings.Contains(out.Matches, "words") {
			t.Fatal(string(res.Output))
		}
	}
	if got := taints(sink.snapshot()); len(got) != 0 {
		t.Fatalf("a search of the cache tainted: %v", got)
	}
	outside := t.TempDir()
	writeFile(t, outside, "notes.txt", "outside words\n")
	link := filepath.Join(cache, "out")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, res := runSearch(t, env, searchInput{Pattern: "words", Path: link}); res.IsError {
		t.Fatal(string(res.Output))
	}
	if got := taints(sink.snapshot()); len(got) != 1 || got[0] != "file:search" {
		t.Fatalf("a link out of the cache: %v", got)
	}
}

func TestAnUnrelatedOutsideReadStillTaints(t *testing.T) {
	env, sink := newEnv(t)
	useCaches(t, t.TempDir())
	file := writeFile(t, t.TempDir(), "notes.txt", "outside words\n")
	if _, res := runRead(t, env, readInput{Path: file}); res.IsError {
		t.Fatal(string(res.Output))
	}
	if got := taints(sink.snapshot()); len(got) != 1 || got[0] != "file:read" {
		t.Fatal(got)
	}
}

// A project's own dependency folders count wherever they sit under its folders.
func TestADependencyFolderIsAFoldersOwn(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		filepath.Join(root, "node_modules", "left-pad", "index.js"): true,
		filepath.Join(root, "a", "vendor", "x", "y.go"):             true,
		filepath.Join(root, ".venv", "lib", "m.py"):                 true,
		filepath.Join(root, "src", "main.go"):                       false,
		filepath.Join(root, "node_modules"):                         true,
		root:                                                        false,
		"/elsewhere/node_modules/x.js":                              false,
	} {
		if got := InDependencies([]string{root}, path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

// Each tool's own setting says where its cache is, and a relative one says nothing.
func TestCachesComeFromEachToolsSettings(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mod := filepath.Join(home, "mods")
	npm := filepath.Join(home, "npmcache")
	for _, d := range []string{mod, npm, filepath.Join(home, "go", "pkg", "mod"), filepath.Join(home, ".cache", "pip")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	vars := map[string]string{"HOME": home, "GOMODCACHE": mod, "npm_config_cache": npm, "PIP_CACHE_DIR": "relative/pip"}
	got := findCaches(func(k string) string { return vars[k] }, "linux")
	for _, want := range []string{mod, npm, filepath.Join(home, ".cache", "pip")} {
		if !slices.Contains(got, want) {
			t.Errorf("%s missing from %v", want, got)
		}
	}
	if slices.Contains(got, filepath.Join(home, "go", "pkg", "mod")) {
		t.Errorf("GOMODCACHE was overridden by the default: %v", got)
	}
	for _, c := range got {
		if c == home || c == "/" {
			t.Errorf("%s would be everything", c)
		}
	}
}

// The system's own trees count as the toolchains' caches do, for reading, but only one
// that root owns and nobody else can write; /usr/local, /opt and Homebrew never do.
func TestSystemTreesAreOnlyRootsOwn(t *testing.T) {
	was := rootOnly
	t.Cleanup(func() { rootOnly = was })
	rootOnly = func(p string) bool { return p != "/Applications/Xcode.app/Contents/Developer" }
	got := systemTrees("darwin")
	if slices.Contains(got, "/Applications/Xcode.app/Contents/Developer") {
		t.Error("a tree that isn't root's counted")
	}
	if !slices.Contains(got, "/usr/lib") {
		t.Errorf("/usr/lib missing: %v", got)
	}
	for _, goos := range []string{"darwin", "linux"} {
		for _, tree := range systemTreesFor[goos] {
			for _, never := range []string{"/usr/local", "/opt", "/opt/homebrew", "/home/linuxbrew", "/nix"} {
				if within(tree, never) || within(never, tree) {
					t.Errorf("%s: %s overlaps %s, which a person can write", goos, tree, never)
				}
			}
		}
	}
}

// On a real system, a library of the system's doesn't taint a read, and a file in
// /usr/local or a link out of a system tree still does.
func TestReadingTheSystemsOwnFilesDoesNotTaint(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no system trees listed here")
	}
	lib := "/usr/lib"
	if !rootOnly(lib) {
		t.Skip("/usr/lib isn't root's alone here")
	}
	real, err := filepath.EvalSymlinks(lib)
	if err != nil {
		t.Fatal(err)
	}
	if !InCache(Caches(), real) {
		t.Errorf("%s isn't counted as the system's: %v", real, Caches())
	}
	if InCache(Caches(), "/usr/local/share/notes.txt") {
		t.Error("/usr/local counted as the system's")
	}
	dir := t.TempDir()
	if InCache(Caches(), dir) {
		t.Errorf("a temp folder counted as the system's: %s", dir)
	}
}

// A command's folders have no bound, and its mark's reason is shown wherever the mark
// is: it names some of them and says how many more.
func TestACommandsReadsAreNamedWithinABound(t *testing.T) {
	t.Parallel()
	var reads []string
	for i := range 40 {
		reads = append(reads, fmt.Sprintf("/Users/someone/folder-%02d", i))
	}
	got := TaintCommandReads("bash", reads).Reason
	if !strings.Contains(got, "/Users/someone/folder-00") || !strings.HasSuffix(got, fmt.Sprintf(", and %d more", 40-maxReadsNamed)) || len(got) > maxReadsReason+100 {
		t.Fatalf("%q", got)
	}
	long := TaintCommandReads("bash", []string{"/" + strings.Repeat("é", 2000), "/b"}).Reason
	if len(long) > maxReadsReason+100 || !utf8.ValidString(long) || !strings.HasSuffix(long, ", and 1 more") {
		t.Fatalf("%d bytes: %q", len(long), long)
	}
	if got := TaintCommandReads("bash", []string{"/a", "/b"}).Reason; got != "a command that could read folders outside the project: /a, /b" {
		t.Fatalf("%q", got)
	}
}
