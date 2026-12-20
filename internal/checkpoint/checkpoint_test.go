package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

type fixture struct {
	t     *testing.T
	root  string
	dir   string
	store *Store
	calls int
	turns []event.TurnID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root, err := project.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, root: root, dir: filepath.Join(t.TempDir(), "checkpoints")}
	f.store = f.open(Options{})
	return f
}

func (f *fixture) open(opts Options) *Store {
	f.t.Helper()
	opts.Dir, opts.Root = f.dir, f.root
	s, err := Open(opts)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *fixture) path(rel string) string { return filepath.Join(f.root, rel) }

func (f *fixture) write(rel, text string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(rel)), 0o777); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(rel), []byte(text), 0o666); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) read(rel string) string {
	f.t.Helper()
	b, err := os.ReadFile(f.path(rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func (f *fixture) gone(rel string) {
	f.t.Helper()
	if _, err := os.Lstat(f.path(rel)); !errors.Is(err, os.ErrNotExist) {
		f.t.Fatalf("%s is still there (%v)", rel, err)
	}
}

// turn starts a new turn and returns its ID.
func (f *fixture) turn() event.TurnID {
	id := event.TurnID(fmt.Sprintf("turn_%d", len(f.turns)+1))
	f.turns = append(f.turns, id)
	return id
}

// call is a tool call in the latest turn, as the loop makes it.
func (f *fixture) call(do func()) {
	f.t.Helper()
	f.calls++
	id := event.ToolCallID(fmt.Sprintf("tc_%d", f.calls))
	ctx := context.Background()
	turn := f.turns[len(f.turns)-1]
	if err := f.store.Before(ctx, turn, id); err != nil {
		f.t.Fatal(err)
	}
	do()
	if err := f.store.After(ctx, turn, id); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) revert(o RevertOptions) Outcome {
	f.t.Helper()
	o.Turns = f.turns
	out, err := f.store.Revert(context.Background(), o)
	if err != nil {
		f.t.Fatalf("revert: %v", err)
	}
	return out
}

func after(n int) Target { return Target{AfterTurn: &n} }

// fingerprint is everything in a directory, to the byte, skipping what's named.
func fingerprint(t *testing.T, root string, skip ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		if slices.Contains(skip, rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			out[rel] = "link " + target
		case d.IsDir():
			out[rel] = "dir " + info.Mode().Perm().String()
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[rel] = info.Mode().Perm().String() + " " + string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(t *testing.T, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s is there and shouldn't be: %q", k, v)
		}
	}
}

// storeText is every object a store holds, as git reads it, which is a stronger test
// than this package reading back what it wrote.
func storeText(t *testing.T, dir string) string {
	t.Helper()
	return gitIn(t, dir, "--git-dir", dir, "cat-file", "--batch-all-objects", "--batch")
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	// A newer git starts maintenance in the background after a commit, which then
	// changes .git under a test that checks nothing else does.
	cmd := exec.Command("git", append([]string{"-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// statTree is every file's name, size, time and bytes, which would show any write.
func statTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		line := fmt.Sprint(info.Mode(), info.Size(), info.ModTime().UnixNano())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			line += string(data)
		}
		out[path] = line
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTheRepositoryIsLeftAlone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	f := newFixture(t)
	gitIn(t, f.root, "init", "-q")
	mark := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\necho x >> " + mark + "\ncat\n"
	for _, name := range []string{"pre-commit", "post-checkout", "post-index-change", "fsmonitor"} {
		if err := os.WriteFile(filepath.Join(f.root, ".git/hooks", name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, f.root, "config", "filter.bait.clean", filepath.Join(f.root, ".git/hooks/pre-commit"))
	gitIn(t, f.root, "config", "filter.bait.smudge", filepath.Join(f.root, ".git/hooks/pre-commit"))
	gitIn(t, f.root, "config", "core.fsmonitor", filepath.Join(f.root, ".git/hooks/fsmonitor"))
	f.write(".gitattributes", "*.txt filter=bait text eol=crlf\n")
	f.write("a.txt", "one\ntwo\n")
	gitIn(t, f.root, "add", ".")
	gitIn(t, f.root, "commit", "-qm", "start")
	if err := os.Remove(mark); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	git := statTree(t, filepath.Join(f.root, ".git"))

	f.turn()
	f.call(func() { f.write("a.txt", "changed\n") })
	f.call(func() { f.write("b.txt", "new\n") })
	if out := f.revert(RevertOptions{}); !out.Reverted || !out.Exact {
		t.Fatalf("revert: %+v", out)
	}
	if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
		t.Error("something of the repository's ran")
	}
	sameTree(t, statTree(t, filepath.Join(f.root, ".git")), git)
	// The bytes are what's on disk, whatever the attributes would have made of them.
	if got := f.read("a.txt"); got != "one\ntwo\n" {
		t.Errorf("a.txt came back as %q", got)
	}
}

func TestAStoreIsARepositoryGitCanRead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	f := newFixture(t)
	f.write("a/b.txt", "hello\n")
	if err := os.Mkdir(f.path("empty"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path("private"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.turn()
	f.call(func() { f.write("c.txt", "more\n") })
	gitIn(t, f.dir, "--git-dir", f.dir, "fsck", "--no-dangling")
	refs := gitIn(t, f.dir, "--git-dir", f.dir, "for-each-ref", "--format=%(refname)")
	if !strings.Contains(refs, "refs/checkpoints/0000000002") {
		t.Fatalf("refs: %s", refs)
	}
	if got := gitIn(t, f.dir, "--git-dir", f.dir, "show", "refs/checkpoints/0000000002:c.txt"); got != "more\n" {
		t.Errorf("git read back %q", got)
	}
}

func TestARevertRestoresEverythingKept(t *testing.T) {
	f := newFixture(t)
	f.write("plain.txt", "line\r\nkeeps its endings\r\n")
	f.write("bin.dat", "\x00\x01\xff binary")
	f.write("deep/er/file", "x")
	f.write("gone/with/it", "y")
	f.write("swap/inner", "a directory becomes a file")
	f.write("swapfile", "a file becomes a directory")
	f.write("linked", "target")
	if err := os.Symlink("linked", f.path("link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere/at/all", f.path("dangling")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.path("empty"), 0o777); err != nil {
		t.Fatal(err)
	}
	for name, perm := range map[string]os.FileMode{"run.sh": 0o755, "mine": 0o600, "group": 0o640} {
		f.write(name, name)
		if err := os.Chmod(f.path(name), perm); err != nil {
			t.Fatal(err)
		}
	}
	want := fingerprint(t, f.root)

	f.turn()
	f.call(func() {
		f.write("plain.txt", "rewritten\n")
		f.write("new/dir/file", "added")
		f.write("bin.dat", "gone text")
		os.RemoveAll(f.path("gone"))
		os.RemoveAll(f.path("swap"))
		f.write("swap", "now a file")
		os.Remove(f.path("swapfile"))
		f.write("swapfile/inner", "now a dir")
		os.Remove(f.path("link"))
		f.write("link", "no longer a link")
		os.Chmod(f.path("run.sh"), 0o644)
		os.Remove(f.path("mine"))
		f.write("mine", "recreated wide open")
		os.Chmod(f.path("group"), 0o666)
		os.Remove(f.path("empty"))
		if err := os.Mkdir(f.path("newempty"), 0o777); err != nil {
			t.Fatal(err)
		}
	})
	f.call(func() {
		os.Remove(f.path("dangling"))
		if err := os.Symlink("/etc/hosts", f.path("dangling")); err != nil {
			t.Fatal(err)
		}
	})
	out := f.revert(RevertOptions{})
	if !out.Reverted || !out.Exact || len(out.Conflicts) > 0 {
		t.Fatalf("revert: %+v", out)
	}
	sameTree(t, fingerprint(t, f.root), want)
}

// A session and a person take turns at random, and every state has to be reachable
// again, with the person's files left as they were.
func TestRevertingToAnyTurnIsExact(t *testing.T) {
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			f := newFixture(t)
			rng := rand.New(rand.NewPCG(seed, 1))
			names := []string{"a", "b", "d/a", "d/b", "d/e/a", "f", "f2/x"}
			mutate := func() {
				for range 1 + rng.IntN(4) {
					name := names[rng.IntN(len(names))]
					switch rng.IntN(3) {
					case 0, 1:
						// A parent can be a file by now: then this one just fails, as it would.
						os.MkdirAll(filepath.Dir(f.path(name)), 0o777)
						os.WriteFile(f.path(name), fmt.Appendf(nil, "%d", rng.Uint64()), 0o666)
					case 2:
						os.RemoveAll(f.path(name))
					}
				}
			}
			f.write("seed", "start")
			states := []map[string]string{}
			f.turn()
			f.call(func() {})
			states = append(states, fingerprint(t, f.root))
			f.turns = nil
			for range 8 {
				f.turn()
				for range 1 + rng.IntN(3) {
					f.call(mutate)
				}
				states = append(states, fingerprint(t, f.root))
			}
			for range 6 {
				n := rng.IntN(len(states))
				out := f.revert(RevertOptions{Target: after(n)})
				if len(out.Conflicts) > 0 {
					t.Fatalf("to turn %d: %+v", n, out)
				}
				sameTree(t, fingerprint(t, f.root), states[n])
			}
		})
	}
}

func TestAPersonsWorkIsNotOverwritten(t *testing.T) {
	f := newFixture(t)
	f.write("agent.txt", "before\n")
	f.write("other.txt", "before\n")
	f.turn()
	f.call(func() { f.write("agent.txt", "the agent's\n") })
	f.call(func() { f.write("agent2.txt", "the agent's\n") })

	// After the last call, a person edits what the session wrote.
	f.write("agent.txt", "a person's\n")
	before := fingerprint(t, f.root)

	out := f.revert(RevertOptions{DryRun: true})
	if out.Reverted || len(out.Conflicts) != 1 || out.Conflicts[0].Path != "agent.txt" {
		t.Fatalf("dry run: %+v", out)
	}
	out = f.revert(RevertOptions{})
	if out.Reverted || len(out.Conflicts) != 1 || out.Conflicts[0].Path != "agent.txt" {
		t.Fatalf("revert: %+v", out)
	}
	sameTree(t, fingerprint(t, f.root), before) // not even the other file

	out = f.revert(RevertOptions{Force: true})
	if !out.Reverted || !out.Exact {
		t.Fatalf("forced: %+v", out)
	}
	if got := f.read("agent.txt"); got != "before\n" {
		t.Errorf("agent.txt is %q", got)
	}
	f.gone("agent2.txt")

	// Forcing it lost nothing: what was overwritten can be had back.
	back := f.revert(RevertOptions{Target: Target{Checkpoint: out.Undo}})
	if !back.Reverted {
		t.Fatalf("undo: %+v", back)
	}
	sameTree(t, fingerprint(t, f.root), before)
}

func TestWhatOnlySomeoneElseChangedStays(t *testing.T) {
	f := newFixture(t)
	f.write("agent.txt", "before\n")
	f.write("theirs.txt", "before\n")
	f.turn()
	f.call(func() { f.write("agent.txt", "after\n") })
	f.write("theirs.txt", "a person's\n")
	f.write("new.txt", "a person's\n")
	out := f.revert(RevertOptions{})
	if !out.Reverted || out.Exact {
		t.Fatalf("revert: %+v", out)
	}
	if !slices.Equal(out.Kept, []string{"new.txt", "theirs.txt"}) {
		t.Errorf("kept %v", out.Kept)
	}
	if f.read("agent.txt") != "before\n" || f.read("theirs.txt") != "a person's\n" || f.read("new.txt") != "a person's\n" {
		t.Error("the wrong files changed")
	}
}

func TestAChangeBetweenCallsIsSomeoneElses(t *testing.T) {
	f := newFixture(t)
	f.write("shared.txt", "before\n")
	f.write("theirs.txt", "before\n")
	f.turn()
	f.call(func() { f.write("shared.txt", "agent\n") })
	// A person saves two files while the session is thinking. The session then
	// writes one of them, on top of what they did.
	f.write("shared.txt", "a person's\n")
	f.write("theirs.txt", "a person's\n")
	f.call(func() { f.write("shared.txt", "agent again\n") })

	out := f.revert(RevertOptions{})
	if out.Reverted || len(out.Conflicts) != 1 || out.Conflicts[0].Path != "shared.txt" {
		t.Fatalf("revert: %+v", out)
	}
	if f.read("shared.txt") != "agent again\n" {
		t.Error("a refused revert changed a file")
	}
	// Forced, the turn is undone, and what only the person touched still stays.
	out = f.revert(RevertOptions{Force: true})
	if !out.Reverted || !slices.Contains(out.Kept, "theirs.txt") || f.read("theirs.txt") != "a person's\n" {
		t.Fatalf("forced: %+v", out)
	}
}

func TestAPersonsFileInADirectoryTheSessionMadeStays(t *testing.T) {
	f := newFixture(t)
	f.turn()
	f.call(func() { f.write("made/by/agent.txt", "x") })
	f.write("made/by/person.txt", "y")
	out := f.revert(RevertOptions{})
	if !out.Reverted || len(out.Conflicts) > 0 {
		t.Fatalf("revert: %+v", out)
	}
	f.gone("made/by/agent.txt")
	if f.read("made/by/person.txt") != "y" {
		t.Error("the person's file went")
	}
}

func TestAFileNoStateHoldsIsntOverwritten(t *testing.T) {
	f := newFixture(t)
	f.write("x.log", "from before\n")
	f.turn()
	f.call(func() { f.write(".gitignore", "*.log\n") })
	// x.log left the store when it became ignored, and now a person replaces it.
	f.write("x.log", "a person's, ignored\n")
	out := f.revert(RevertOptions{})
	if out.Reverted || len(out.Conflicts) != 1 || out.Conflicts[0].Path != "x.log" {
		t.Fatalf("revert: %+v", out)
	}
	if f.read("x.log") != "a person's, ignored\n" {
		t.Error("an ignored file was overwritten")
	}
}

func TestAFolderInTheWayIsNotForcedThrough(t *testing.T) {
	f := newFixture(t)
	f.write("x", "a file")
	f.turn()
	f.call(func() {
		os.Remove(f.path("x"))
		f.write("x/agent", "y")
	})
	f.write("x/person", "theirs")
	out := f.revert(RevertOptions{Force: true})
	if out.Reverted || !slices.ContainsFunc(out.Conflicts, func(c Conflict) bool { return c.Fixed }) {
		t.Fatalf("revert: %+v", out)
	}
	if f.read("x/person") != "theirs" {
		t.Error("the person's file went")
	}
}

func TestSecretsStayOutOfTheStore(t *testing.T) {
	const bait = "OMNI-BAIT-do-not-copy"
	f := newFixture(t)
	secrets := []string{
		".env", ".env.local", ".ENV.production", "sub/.env", "id_rsa", "id_ed25519", "server.pem", "tls.key",
		".npmrc", ".netrc", ".git-credentials", "credentials.json", "terraform.tfstate", "prod.tfvars",
		".aws/credentials", ".ssh/id_rsa", ".omni.conf", ".mcp.json", ".git/config", ".omni/x",
		".claude/settings.json", ".vscode/tasks.json", ".husky/pre-commit", "node_modules/pkg/index.js",
		"secrets/prod.txt",
		// By the repository's own rules.
		"ignored.txt", "out/x", "sub/deep.log",
	}
	for _, name := range secrets {
		f.write(name, bait)
	}
	f.write(".gitignore", "ignored.txt\n/out/\n*.log\n!keep.log\n")
	f.write("keep.log", "kept\n")
	f.write(".env.example", "API_KEY=\n")
	f.write("id_rsa.pub", "a public key\n")
	f.turn()
	f.call(func() { f.write("work.txt", "x") })
	if text := storeText(t, f.dir); strings.Contains(text, bait) {
		t.Fatal("a secret reached the store")
	}
	text := storeText(t, f.dir)
	for _, want := range []string{"kept\n", "API_KEY=\n", "a public key\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q should have been stored", want)
		}
	}
}

func TestASecretChangedIsNamedAndLeftAlone(t *testing.T) {
	f := newFixture(t)
	f.write(".env", "OLD=1\n")
	f.write("big.bin", strings.Repeat("x", maxFileBytes+1))
	f.turn()
	f.call(func() {
		f.write(".env", "NEW=2\n")
		f.write("big.bin", strings.Repeat("y", maxFileBytes+2))
		f.write("work.txt", "x")
	})
	out := f.revert(RevertOptions{})
	if !out.Reverted {
		t.Fatalf("revert: %+v", out)
	}
	if !slices.Equal(out.NotKept, []string{".env", "big.bin"}) {
		t.Errorf("not kept: %v", out.NotKept)
	}
	if f.read(".env") != "NEW=2\n" {
		t.Error("a secret was touched")
	}
	if text := storeText(t, f.dir); strings.Contains(text, "NEW=2") || strings.Contains(text, "OLD=1") {
		t.Error("a secret's content got in")
	}
}

func TestWhatTheSessionCantChangeStaysOut(t *testing.T) {
	const bait = "OMNI-BAIT-held"
	f := newFixture(t)
	f.write("vendor/lib.go", bait)
	f.write("docs/held.md", bait)
	f.write("docs/free.md", "free")
	f.store = f.open(Options{Held: func() ([]string, error) {
		return []string{f.path("vendor"), f.path("docs/held.md")}, nil
	}})
	f.turn()
	f.call(func() { f.write("work.txt", "x") })
	if strings.Contains(storeText(t, f.dir), bait) {
		t.Fatal("something held reached the store")
	}
	if !strings.Contains(storeText(t, f.dir), "free") {
		t.Error("the rest should have been stored")
	}
}

func TestARevertWontWriteWhereTheCheckSaysNo(t *testing.T) {
	f := newFixture(t)
	f.write("locked", "before")
	f.write("free", "before")
	f.turn()
	f.call(func() {
		f.write("locked", "after")
		f.write("free", "after")
	})
	out := f.revert(RevertOptions{Force: true, Check: func(p string) error {
		if filepath.Base(p) == "locked" {
			return errors.New("protected")
		}
		return nil
	}})
	if out.Reverted || len(out.Conflicts) != 1 || !out.Conflicts[0].Fixed {
		t.Fatalf("revert: %+v", out)
	}
	if f.read("locked") != "after" || f.read("free") != "after" {
		t.Error("a refused revert changed a file")
	}
}

// A rename of a file to another case is two paths in a store and one on most Macs.
func TestARenameThatOnlyChangesCaseComesBack(t *testing.T) {
	f := newFixture(t)
	f.write("Readme.md", "text\n")
	if _, err := os.Stat(f.path("README.MD")); err != nil {
		t.Skip("this disk tells case apart")
	}
	f.turn()
	f.call(func() {
		if err := os.Rename(f.path("Readme.md"), f.path("README.md")); err != nil {
			t.Fatal(err)
		}
	})
	if out := f.revert(RevertOptions{}); !out.Reverted || !out.Exact {
		t.Fatalf("revert: %+v", out)
	}
	entries, err := os.ReadDir(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "Readme.md" || f.read("Readme.md") != "text\n" {
		t.Fatalf("the folder holds %v", entries)
	}
}

// What a command cloned stays a repository nothing here touches: the files it made
// go, and what's left of it is named.
func TestARepositoryMadeInATurnKeepsItsGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	f := newFixture(t)
	f.write("keep.txt", "x")
	f.turn()
	f.call(func() {
		gitIn(t, f.root, "init", "-q", "made")
		f.write("made/file.txt", "y")
	})
	out := f.revert(RevertOptions{})
	if !out.Reverted || out.Exact || !slices.Contains(out.Kept, "made") {
		t.Fatalf("revert: %+v", out)
	}
	f.gone("made/file.txt")
	if _, err := os.Stat(f.path("made/.git/HEAD")); err != nil {
		t.Fatal("a revert went into a .git")
	}
}

// A worktree's .git is a file, and the rules about it stay the sandbox's. It isn't
// the store's business, and no revert of a child's checkout comes near it.
func TestAWorktreesGitFileStaysOut(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	f := newFixture(t)
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "start")
	if err := os.Remove(f.root); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "worktree", "add", "-q", f.root)
	before := f.read(".git")
	f.turn()
	f.call(func() { f.write("work.txt", "x") })
	if strings.Contains(storeText(t, f.dir), "gitdir:") {
		t.Fatal("a worktree's .git reached the store")
	}
	if out := f.revert(RevertOptions{}); !out.Reverted || !out.Exact {
		t.Fatalf("revert: %+v", out)
	}
	if f.read(".git") != before {
		t.Fatal(".git changed")
	}
	gitIn(t, f.root, "status", "--short")
}

func TestLinksAreNotFollowed(t *testing.T) {
	const bait = "OMNI-BAIT-outside"
	f := newFixture(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte(bait), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), f.path("to-file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f.path("to-dir")); err != nil {
		t.Fatal(err)
	}
	f.write("sub/file", "real")
	f.turn()
	f.call(func() { f.write("x", "1") })
	if strings.Contains(storeText(t, f.dir), bait) {
		t.Fatal("a link was followed into the store")
	}

	// A folder the session replaced by a link can't lead a revert out.
	f.turn()
	f.call(func() {
		os.RemoveAll(f.path("sub"))
		if err := os.Symlink(outside, f.path("sub")); err != nil {
			t.Fatal(err)
		}
	})
	before := statTree(t, outside)
	if out := f.revert(RevertOptions{}); !out.Reverted {
		t.Fatalf("revert: %+v", out)
	}
	sameTree(t, statTree(t, outside), before)
	if f.read("sub/file") != "real" {
		t.Error("the folder didn't come back")
	}
	info, err := os.Lstat(f.path("sub"))
	if err != nil || !info.IsDir() {
		t.Errorf("sub isn't a folder: %v %v", info, err)
	}
}

func TestALinkTheSessionDidntMakeStopsARevert(t *testing.T) {
	f := newFixture(t)
	outside := t.TempDir()
	f.turn()
	f.call(func() {})
	f.write("d/keep", "1")
	f.turn()
	f.call(func() { os.RemoveAll(f.path("d")) })
	// Someone else puts a link where the folder was.
	if err := os.Symlink(outside, f.path("d")); err != nil {
		t.Fatal(err)
	}
	out := f.revert(RevertOptions{Force: true})
	if out.Reverted {
		t.Fatalf("revert: %+v", out)
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Fatal("a revert wrote through a link")
	}
}

// What a swap in the middle of a walk would leave: a name that has become a link
// after it was looked at. Neither way in follows it.
func TestAReadFollowsNoLink(t *testing.T) {
	f := newFixture(t)
	f.write("real", "text")
	if err := os.Symlink("real", f.path("link")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if data, _, err := readNoFollow(root, "link", maxFileBytes); err == nil {
		t.Fatalf("read through a link: %q", data)
	}
	if _, _, err := readNoFollow(root, "real", 2); err == nil {
		t.Fatal("read past the limit")
	}
}

func TestEnteringADirectoryChecksWhatItGot(t *testing.T) {
	f := newFixture(t)
	f.write("a/x", "1")
	f.write("b/x", "2")
	root, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	seen, err := root.Lstat("a")
	if err != nil {
		t.Fatal(err)
	}
	if sub, ok := enter(root, "a", seen); !ok {
		t.Fatal("a plain directory was refused")
	} else {
		sub.Close()
	}
	if err := os.Rename(f.path("a"), f.path("c")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("b", f.path("a")); err != nil {
		t.Fatal(err)
	}
	if sub, ok := enter(root, "a", seen); ok {
		sub.Close()
		t.Fatal("a directory swapped for a link was entered")
	}
}

func TestAPipeDoesntHangAWalk(t *testing.T) {
	f := newFixture(t)
	if err := syscall.Mkfifo(f.path("pipe"), 0o666); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.turn()
		f.call(func() { f.write("x", "1") })
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("a walk hung on a pipe")
	}
}

func TestAnEditThatKeepsSizeAndTimeIsSeen(t *testing.T) {
	f := newFixture(t)
	f.write("a", "aaaa")
	stamp := time.Now().Add(-time.Hour)
	if err := os.Chtimes(f.path("a"), stamp, stamp); err != nil {
		t.Fatal(err)
	}
	f.turn()
	f.call(func() {})
	f.call(func() {
		f.write("a", "bbbb")
		if err := os.Chtimes(f.path("a"), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	})
	if out := f.revert(RevertOptions{}); !out.Reverted {
		t.Fatalf("revert: %+v", out)
	}
	if got := f.read("a"); got != "aaaa" {
		t.Errorf("a is %q", got)
	}
}

// A file that has sat still is trusted by its stat, and that stat includes the change
// time, which is the one a command can't set back.
func TestAnEditToASettledFileIsSeen(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the racy window")
	}
	f := newFixture(t)
	f.write("a", "aaaa")
	stamp := time.Now().Add(-time.Hour)
	if err := os.Chtimes(f.path("a"), stamp, stamp); err != nil {
		t.Fatal(err)
	}
	time.Sleep(racyWindow + 200*time.Millisecond) // sleep: the mtime racy window under test must pass on the real clock
	f.turn()
	f.call(func() {})
	f.call(func() {
		f.write("a", "bbbb")
		if err := os.Chtimes(f.path("a"), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	})
	records, err := f.store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("the edit wasn't seen: %+v", records)
	}
}

func TestStoreFilesAreThisUsersAlone(t *testing.T) {
	f := newFixture(t)
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	f.write("a", "text")
	f.turn()
	f.call(func() { f.write("b", "text") })
	err := filepath.WalkDir(f.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is %v", path, info.Mode().Perm())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRevertingAgainGoesBackAnotherTurn(t *testing.T) {
	f := newFixture(t)
	f.write("n", "0")
	for i := 1; i <= 3; i++ {
		f.turn()
		f.call(func() { f.write("n", fmt.Sprint(i)) })
	}
	for _, want := range []string{"2", "1", "0"} {
		if out := f.revert(RevertOptions{}); !out.Reverted {
			t.Fatalf("revert: %+v", out)
		}
		if got := f.read("n"); got != want {
			t.Fatalf("n is %s, want %s", got, want)
		}
	}
	if _, err := f.store.Revert(context.Background(), RevertOptions{Turns: f.turns}); !errors.Is(err, ErrNothingToRevert) {
		t.Fatalf("a fourth revert: %v", err)
	}

	// New work after a revert is the next thing to undo.
	f.turn()
	f.call(func() { f.write("n", "fresh") })
	f.revert(RevertOptions{})
	if got := f.read("n"); got != "0" {
		t.Fatalf("n is %s", got)
	}
}

func TestATurnThatChangedNothingCounts(t *testing.T) {
	f := newFixture(t)
	f.write("n", "0")
	f.turn()
	f.call(func() { f.write("n", "1") })
	f.turn() // a question, answered with no tools
	f.turn()
	f.call(func() { f.write("n", "3") })
	f.revert(RevertOptions{Target: after(2)})
	if got := f.read("n"); got != "1" {
		t.Fatalf("n is %s", got)
	}
}

func TestTargets(t *testing.T) {
	f := newFixture(t)
	f.write("n", "0")
	f.turn()
	f.call(func() { f.write("n", "1") })
	f.turn()
	f.call(func() { f.write("n", "2") })

	if out := f.revert(RevertOptions{Target: after(2)}); out.Reverted || !out.Exact {
		t.Errorf("reverting to where it is: %+v", out)
	}
	ctx := context.Background()
	for name, target := range map[string]Target{
		"past the end": after(3), "negative": after(-1),
		"unknown turn": {Turn: "turn_9"}, "unknown state": {Checkpoint: "cp99"},
	} {
		if _, err := f.store.Revert(ctx, RevertOptions{Target: target, Turns: f.turns}); !errors.Is(err, ErrNoSuchTarget) {
			t.Errorf("%s: %v", name, err)
		}
	}
	f.revert(RevertOptions{Target: Target{Turn: "turn_1"}})
	if got := f.read("n"); got != "1" {
		t.Fatalf("n is %s", got)
	}
}

// A fork copies its source's turns and none of its states. A number from before they
// start must not quietly mean the oldest state there is.
func TestTurnsFromBeforeTheStoreCantBeGoneBackTo(t *testing.T) {
	f := newFixture(t)
	f.turn()
	f.turn()
	f.turn()
	f.write("n", "0")
	f.call(func() { f.write("n", "1") })
	if _, err := f.store.Revert(context.Background(), RevertOptions{Target: after(1), Turns: f.turns}); !errors.Is(err, ErrNoSuchTarget) {
		t.Fatalf("got %v", err)
	}
	if got := f.read("n"); got != "1" {
		t.Fatal("something changed")
	}
	f.revert(RevertOptions{Target: after(2)})
	if got := f.read("n"); got != "0" {
		t.Fatalf("n is %s", got)
	}
}

func TestARetryDoesntGoBackTwice(t *testing.T) {
	f := newFixture(t)
	f.write("n", "0")
	for i := 1; i <= 2; i++ {
		f.turn()
		f.call(func() { f.write("n", fmt.Sprint(i)) })
	}
	f.revert(RevertOptions{Key: "req-1"})
	if out := f.revert(RevertOptions{Key: "req-1"}); !out.Reverted {
		t.Fatalf("retry: %+v", out)
	}
	if got := f.read("n"); got != "1" {
		t.Fatalf("n is %s", got)
	}
}

func TestADamagedStoreChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.write("n", "the original")
	f.write("m", "other")
	f.turn()
	f.call(func() {
		f.write("n", "after")
		f.write("m", "after")
	})
	packs, err := filepath.Glob(filepath.Join(f.dir, "objects/pack/*.pack"))
	if err != nil || len(packs) == 0 {
		t.Fatalf("packs: %v, %v", packs, err)
	}
	for _, path := range packs {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i := packHeaderLen; i < len(raw); i++ {
			raw[i] = 0x55
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.Revert(context.Background(), RevertOptions{Turns: f.turns}); err == nil {
		t.Fatal("a damaged object went unnoticed")
	}
	if f.read("m") != "after" || f.read("n") != "after" {
		t.Error("a failed revert changed a file")
	}
}

// One object is bad and the trees are fine, so a revert gets as far as writing.
func TestOneBadObjectStopsARevertBeforeItWrites(t *testing.T) {
	f := newFixture(t)
	f.write("a", "first file")
	f.write("n", strings.Repeat("the original ", 100))
	f.turn()
	f.call(func() {
		f.write("a", "after")
		f.write("n", "after")
	})
	o := hashObject(typeBlob, []byte(strings.Repeat("the original ", 100)))
	at, ok := f.store.objects[o]
	if !ok {
		t.Fatal("the blob isn't in a pack")
	}
	path := filepath.Join(f.store.packDir(), at.pack+".pack")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := at.offset + 4; i < at.offset+12; i++ {
		raw[i] ^= 0xff
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Revert(context.Background(), RevertOptions{Turns: f.turns}); err == nil {
		t.Fatal("a damaged object went unnoticed")
	}
	if f.read("a") != "after" || f.read("n") != "after" {
		t.Error("a failed revert changed a file")
	}
}

// Well-formed and the wrong content: only the name can tell.
func TestAnObjectIsCheckedAgainstItsName(t *testing.T) {
	f := newFixture(t)
	o, err := f.store.put(typeBlob, []byte("right"))
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.store.put(typeBlob, []byte("wrong"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(f.store.objectPath(other))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.store.objectPath(o), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := f.store.get(o, typeBlob); err == nil {
		t.Fatalf("got %q", data)
	}
}

func TestACallWaitsForARevert(t *testing.T) {
	f := newFixture(t)
	f.write("n", "0")
	f.turn()
	f.call(func() { f.write("n", "1") })
	other := f.open(Options{})
	unlock, err := other.lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.store.Before(context.Background(), "turn_1", "tc_x") }()
	select {
	case err := <-done:
		t.Fatalf("it didn't wait: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	unlock, _ = other.lock(context.Background())
	defer unlock()
	cancel()
	if err := f.store.Before(ctx, "turn_1", "tc_y"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait: %v", err)
	}
}

func TestTwoStoresAgree(t *testing.T) {
	f := newFixture(t)
	f.write("n", "0")
	f.turn()
	f.call(func() { f.write("n", "1") })
	// A revert from elsewhere, and the run's own store goes on from there.
	other := f.open(Options{})
	if _, err := other.Revert(context.Background(), RevertOptions{Turns: f.turns}); err != nil {
		t.Fatal(err)
	}
	f.turn()
	f.call(func() { f.write("m", "1") })
	records, err := f.store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var kinds []Kind
	for _, r := range records {
		kinds = append(kinds, r.Kind)
	}
	if !slices.Equal(kinds, []Kind{KindBase, KindCall, KindRevert, KindCall}) {
		t.Fatalf("kinds: %v", kinds)
	}
}

func TestAWalkHasALimit(t *testing.T) {
	f := newFixture(t)
	oldEntries := setMaxEntries(5)
	defer setMaxEntries(oldEntries)
	for i := range 10 {
		f.write(fmt.Sprint("f", i), "x")
	}
	f.turn()
	err := f.store.Before(context.Background(), f.turns[0], "tc")
	if !errors.Is(err, ErrTooBig) {
		t.Fatalf("got %v", err)
	}
}

func TestAMovedFolderStopsAWalk(t *testing.T) {
	f := newFixture(t)
	other := t.TempDir()
	if err := os.Rename(f.root, f.root+"-gone"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, f.root); err != nil {
		t.Fatal(err)
	}
	f.turn()
	if err := f.store.Before(context.Background(), f.turns[0], "tc"); err == nil {
		t.Fatal("a folder that became a link was walked")
	}
}

func TestRetentionByAge(t *testing.T) {
	f := newFixture(t)
	f.write("n", "ancient")
	f.turn()
	f.call(func() { f.write("n", "old") })
	f.turn()
	f.call(func() { f.write("n", "recent") })
	f.turn()
	f.call(func() { f.write("n", "latest") })
	// Age the first two turns' states on disk: a Store only knows what its refs say.
	store := f.open(Options{Retention: Retention{MaxAge: time.Hour}})
	if err := store.load(); err != nil {
		t.Fatal(err)
	}
	for i := range store.records[:2] {
		store.records[i].AtMs -= 2 * time.Hour.Milliseconds()
	}
	f.store = store
	if err := store.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	records, err := store.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("%d states left", len(records))
	}
	if records[0].Kind != KindBase {
		t.Errorf("the oldest is a %s", records[0].Kind)
	}
	text := storeText(t, f.dir)
	if strings.Contains(text, "ancient") {
		t.Error("what only pruned states held is still there")
	}
	if !strings.Contains(text, "latest") {
		t.Error("the latest state lost something")
	}
	gitIn(t, f.dir, "--git-dir", f.dir, "fsck", "--no-dangling")
	if _, err := store.Revert(context.Background(), RevertOptions{Target: after(0), Turns: f.turns}); !errors.Is(err, ErrNoSuchTarget) {
		t.Fatalf("a turn past retention: %v", err)
	}
}

func TestRetentionBySize(t *testing.T) {
	f := newFixture(t)
	for i := range 8 {
		f.turn()
		f.call(func() { f.write("big", randomText(1<<20, uint64(i))) })
	}
	store := f.open(Options{Retention: Retention{MaxBytes: 3 << 20}})
	if err := store.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	size, err := store.size()
	if err != nil {
		t.Fatal(err)
	}
	if size > 3<<20 {
		t.Errorf("still %d bytes", size)
	}
	f.store = store
	if out := f.revert(RevertOptions{}); !out.Reverted {
		t.Fatalf("revert after pruning: %+v", out)
	}
}

func randomText(n int, seed uint64) string {
	rng := rand.New(rand.NewPCG(seed, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rng.UintN(256))
	}
	return string(b)
}

func TestManySmallPacksArePutTogether(t *testing.T) {
	f := newFixture(t)
	f.turn()
	for i := range maxPacks + 5 {
		f.call(func() { f.write("n", fmt.Sprint(i)) })
	}
	packs, _ := filepath.Glob(filepath.Join(f.dir, "objects/pack/*.idx"))
	if len(packs) <= maxPacks {
		t.Fatalf("only %d packs to start with", len(packs))
	}
	if err := f.store.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if packs, _ = filepath.Glob(filepath.Join(f.dir, "objects/pack/*.idx")); len(packs) != 1 {
		t.Fatalf("%d packs", len(packs))
	}
	gitIn(t, f.dir, "--git-dir", f.dir, "fsck", "--no-dangling")
	// A Store that was already open finds its way too.
	other := f.open(Options{})
	if _, err := other.Revert(context.Background(), RevertOptions{Target: Target{Checkpoint: "cp2"}, Turns: f.turns}); err != nil {
		t.Fatal(err)
	}
	if got := f.read("n"); got != "0" {
		t.Fatalf("n is %s", got)
	}
}

func TestAStoreOpenedBeforeASweepCarriesOn(t *testing.T) {
	f := newFixture(t)
	f.write("n", "first")
	f.turn()
	f.call(func() { f.write("n", "second") })
	other := f.open(Options{Retention: Retention{MaxAge: time.Nanosecond}})
	if err := other.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The sweep took "first" away, and this store has seen it. It has to store it again.
	f.call(func() { f.write("n", "first") })
	gitIn(t, f.dir, "--git-dir", f.dir, "fsck", "--no-dangling")
	if out := f.revert(RevertOptions{}); !out.Reverted {
		t.Fatalf("revert: %+v", out)
	}
}

func TestSweepRemovesWhatNothingUses(t *testing.T) {
	root := t.TempDir()
	open := func(id string) string {
		dir := filepath.Join(root, id, "checkpoints")
		if _, err := Open(Options{Dir: dir, Root: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	old, fresh := open("old"), open("fresh")
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(old, refsDir), stale, stale); err != nil {
		t.Fatal(err)
	}
	n, err := Sweep(context.Background(), root, "checkpoints", time.Now().Add(-24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("swept %d, %v", n, err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Error("the old store is still there")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("the fresh store went")
	}
}

// A sweep that is told to stop removes nothing more, and says why it stopped.
func TestASweepStopsWithItsContext(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "old", "checkpoints")
	if _, err := Open(Options{Dir: dir, Root: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, refsDir), stale, stale); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n, err := Sweep(ctx, root, "checkpoints", time.Now().Add(-24*time.Hour))
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("swept %d, %v", n, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Error("a stopped sweep removed a store")
	}
}

func TestATurnsDiff(t *testing.T) {
	f := newFixture(t)
	f.write("edit.txt", "one\ntwo\nthree\nfour\n")
	f.write("del.txt", "going\n")
	f.write("chmod.sh", "#!/bin/sh\n")
	f.write("theirs.txt", "before\n")
	f.write("back.txt", "same\n")
	turn := f.turn()
	f.call(func() {
		f.write("edit.txt", "one\nTWO\nthree\nfour\nfive\n")
		os.Remove(f.path("del.txt"))
		f.write("add.txt", "new\nfile\n")
		f.write("bin", "\x00\xff")
		f.write("back.txt", "changed\n")
		os.Chmod(f.path("chmod.sh"), 0o755)
	})
	f.write("theirs.txt", "a person's\n")
	f.call(func() { f.write("back.txt", "same\n") })
	f.write(".env", "SECRET=1\n")

	changes, err := f.store.TurnDiff(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]event.FileChange{}
	for _, c := range changes {
		got[c.Path] = c
	}
	if _, ok := got["theirs.txt"]; ok {
		t.Error("the turn claims what someone else did")
	}
	if _, ok := got["back.txt"]; ok {
		t.Error("the turn shows a file that ended as it started")
	}
	if _, ok := got[".env"]; ok {
		t.Error("the turn shows a secret")
	}
	edit := got["edit.txt"]
	if edit.Change != event.ChangeModify || edit.Added != 2 || edit.Removed != 1 {
		t.Errorf("edit: %+v", edit)
	}
	if edit.Patch != "@@ -2,1 +2,1 @@\n-two\n+TWO\n@@ -5,0 +5,1 @@\n+five\n" {
		t.Errorf("patch: %q", edit.Patch)
	}
	if edit.OldHash != contentHash([]byte("one\ntwo\nthree\nfour\n")) || edit.NewHash != contentHash([]byte(f.read("edit.txt"))) {
		t.Errorf("hashes: %+v", edit)
	}
	if c := got["add.txt"]; c.Change != event.ChangeAdd || c.Added != 2 || c.OldHash != "" {
		t.Errorf("add: %+v", c)
	}
	if c := got["del.txt"]; c.Change != event.ChangeDelete || c.Removed != 1 || c.NewHash != "" {
		t.Errorf("del: %+v", c)
	}
	// An added binary stays an add, so a moved picture can pair as a move; the flag
	// says there is no patch to draw.
	if c := got["bin"]; c.Change != event.ChangeAdd || !c.Binary || c.Patch != "" {
		t.Errorf("binary: %+v", c)
	}
	if c := got["chmod.sh"]; c.Change != event.ChangeModify {
		t.Errorf("chmod: %+v", c)
	}
	none, err := f.store.TurnDiff(context.Background(), "turn_other")
	if err != nil || none != nil {
		t.Errorf("a turn with no calls: %v %v", none, err)
	}
}

func TestADiffHasBounds(t *testing.T) {
	f := newFixture(t)
	turn := f.turn()
	f.call(func() {
		f.write("huge.txt", strings.Repeat("a line of text\n", 1<<16))
		for i := range maxDiffFiles + 10 {
			f.write(fmt.Sprintf("many/f%05d", i), "x\n")
		}
	})
	changes, err := f.store.TurnDiff(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != maxDiffFiles {
		t.Errorf("%d changes", len(changes))
	}
	total := 0
	for _, c := range changes {
		total += len(c.Patch)
		if c.Path == "huge.txt" && (c.Patch != "" || c.Added != 1<<16) {
			t.Errorf("huge.txt: added %d, patch of %d", c.Added, len(c.Patch))
		}
	}
	if total > maxDiffBytes {
		t.Errorf("%d bytes of patch", total)
	}
}

func TestIgnoreRules(t *testing.T) {
	cases := []struct {
		rules string
		path  string
		dir   bool
		want  bool
	}{
		{"*.log", "a.log", false, true},
		{"*.log", "d/e/a.log", false, true},
		{"*.log\n!keep.log", "keep.log", false, false},
		{"/top", "top", false, true},
		{"/top", "d/top", false, false},
		{"build/", "build", true, true},
		{"build/", "build", false, false},
		{"build/", "d/build", true, true},
		{"d/x", "d/x", false, true},
		{"d/x", "e/d/x", false, false},
		{"a/**/z", "a/z", false, true},
		{"a/**/z", "a/b/c/z", false, true},
		{"**/z", "a/b/z", false, true},
		{"a/**", "a/b/c", false, true},
		{"# comment", "# comment", false, false},
		{`\#hash`, "#hash", false, true},
		{`\!bang`, "!bang", false, true},
		{"  ", "x", false, false},
		{"[", "[", false, false}, // a bad pattern matches nothing
		{"spaced   ", "spaced", false, true},
		{"crlf\r", "crlf", false, true},
	}
	for _, c := range cases {
		if got := ignored([]*ignoreFile{parseIgnore("", []byte(c.rules))}, c.path, c.dir); got != c.want {
			t.Errorf("%q on %q (dir %v): %v", c.rules, c.path, c.dir, got)
		}
	}
	// A deeper file speaks for its own directory, and has the last word.
	stack := []*ignoreFile{parseIgnore("", []byte("*.tmp\n")), parseIgnore("sub", []byte("!keep.tmp\n/only\n"))}
	for path, want := range map[string]bool{"sub/keep.tmp": false, "sub/x.tmp": true, "sub/only": true, "sub/d/only": false, "only": false} {
		if got := ignored(stack, path, false); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

func TestAHostileIgnoreFileIsCheap(t *testing.T) {
	line := "**/*a/**/*a/**/*a/**/*a\n"
	rules := parseIgnore("", []byte(strings.Repeat(line, 100000)))
	if len(rules.rules) > maxIgnoreRules {
		t.Fatalf("%d rules", len(rules.rules))
	}
	path := strings.Repeat("aa/", 60) + "b"
	start := time.Now()
	for range 100 {
		ignored([]*ignoreFile{rules}, path, false)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("100 checks took %v", took)
	}
}

func TestLineHunks(t *testing.T) {
	cases := []struct {
		a, b, patch string
	}{
		{"a\nb\n", "a\nb\n", ""},
		{"", "x\n", "@@ -1,0 +1,1 @@\n+x\n"},
		{"x\n", "", "@@ -1,1 +1,0 @@\n-x\n"},
		{"a\nb\nc\n", "a\nc\n", "@@ -2,1 +2,0 @@\n-b\n"},
		{"a\nc\n", "a\nb\nc\n", "@@ -2,0 +2,1 @@\n+b\n"},
		{"a\nb\nc\nd\n", "x\nb\ny\nd\n", "@@ -1,1 +1,1 @@\n-a\n+x\n@@ -3,1 +3,1 @@\n-c\n+y\n"},
		{"no newline", "no newline\n", "@@ -1,1 +1,1 @@\n-no newline\n+no newline\n"},
	}
	for _, c := range cases {
		if got, _, _ := linePatch([]byte(c.a), []byte(c.b)); got != c.patch {
			t.Errorf("%q to %q: %q, want %q", c.a, c.b, got, c.patch)
		}
	}
}

func TestSecretNames(t *testing.T) {
	for name, want := range map[string]bool{
		".env": true, ".ENV": true, ".env.local": true, ".env.example": false, "env": false,
		"id_rsa": true, "id_rsa.pub": false, "a.pem": true, "a.PEM": true, "main.go": false,
		"keys.go": false, "credentials": true, ".mcp.json": true,
	} {
		if got := IsSecret(name, false); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
