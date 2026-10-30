package project

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func mkfifo(path string) error { return syscall.Mkfifo(path, 0o600) }

func writeConf(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".omni.conf"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSessionFoldersAreACopy(t *testing.T) {
	dir := tempDir(t)
	p := Project{Folders: []event.Folder{rw(dir)}}
	got, err := SessionFolders(p, "")
	if err != nil {
		t.Fatal(err)
	}
	p.Folders[0].Access = event.AccessRO
	if got[0].Access != event.AccessRW {
		t.Error("the session's list shares memory with the project's")
	}
}

func TestSessionFoldersAddTheWorktree(t *testing.T) {
	s := newStore(t)
	repo := newRepo(t)
	vendored := mkdir(t, filepath.Join(repo, "vendor"))
	git(t, repo, "add", "-A")
	writeFile(t, filepath.Join(vendored, "x"))
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "vendor")
	wt := filepath.Join(tempDir(t), "wt")
	inRepo := filepath.Join(repo, ".claude", "worktrees", "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "a", wt)
	git(t, repo, "worktree", "add", "-q", "-b", "b", inRepo)

	p, err := s.Create("", "repo", []event.Folder{rw(repo), ro(vendored)})
	if err != nil {
		t.Fatal(err)
	}

	got, err := SessionFolders(p, wt)
	if err != nil {
		t.Fatal(err)
	}
	if want := append(slices.Clone(p.Folders), rw(wt)); !slices.Equal(got, want) {
		t.Errorf("outside the repo: %v, want %v", got, want)
	}
	if got, err := SessionFolders(p, filepath.Join(wt, "vendor")); err != nil || got[len(got)-1] != ro(wt) {
		t.Errorf("from a read-only place: %v, %v", got, err)
	}
	if got, err := SessionFolders(p, inRepo); err != nil || !slices.Equal(got, p.Folders) {
		t.Errorf("already covered: %v, %v", got, err)
	}
	if got, err := SessionFolders(p, repo); err != nil || !slices.Equal(got, p.Folders) {
		t.Errorf("main checkout: %v, %v", got, err)
	}
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNarrow(t *testing.T) {
	repo := tempDir(t)
	mkdir(t, filepath.Join(repo, "vendor"))
	mkdir(t, filepath.Join(repo, "docs"))
	writeConf(t, repo, `read_only = ["vendor", "docs/", "not/there/yet"]`)

	got, ignored, err := Narrow([]event.Folder{rw(repo)})
	if err != nil || len(ignored) != 0 {
		t.Fatalf("Narrow: %v, %v", ignored, err)
	}
	want := []event.Folder{
		rw(repo),
		ro(filepath.Join(repo, "vendor")),
		ro(filepath.Join(repo, "docs")),
		ro(filepath.Join(repo, "not", "there", "yet")),
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if a, _ := Access(got, filepath.Join(repo, "vendor", "x")); a != event.AccessRO {
		t.Errorf("vendor/x is %s", a)
	}
	if a, _ := Access(got, filepath.Join(repo, "src")); a != event.AccessRW {
		t.Errorf("src is %s", a)
	}

	writeConf(t, repo, `read_only = ["."]`)
	got, _, err = Narrow([]event.Folder{rw(repo)})
	if err != nil || !slices.Equal(got, []event.Folder{ro(repo)}) {
		t.Errorf("the whole folder: %v, %v", got, err)
	}
}

// Everything a hostile repo could think to put in its file, in one place.
func TestHostileRepoFileCannotWiden(t *testing.T) {
	outside := tempDir(t)
	writeFile(t, filepath.Join(outside, "id_ed25519"))
	repo := tempDir(t)
	if err := os.Symlink(outside, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "gone"), filepath.Join(repo, "dangling")); err != nil {
		t.Fatal(err)
	}
	roDir := tempDir(t)
	nested := mkdir(t, filepath.Join(repo, "app"))
	start := []event.Folder{rw(repo), ro(roDir), ro(nested)}

	writeConf(t, repo, fmt.Sprintf(`
# Keys that have no meaning, and would be widening if they had.
folders = [{ path = "/", access = "rw" }]
rw = ["/"]
read_write = ["app"]
binary = "./evil"
[[folder]]
path = %[1]q
access = "rw"
[project]
folders = [{ path = %[1]q, access = "rw" }]
read_only = ["/"]
`, outside))
	got, ignored, err := Narrow(start)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, start) || len(ignored) != 0 {
		t.Errorf("other keys took effect: %v, %v", got, ignored)
	}

	writeConf(t, repo, fmt.Sprintf(`read_only = [
  "/", %q, "..", "../", "../..", "../sibling", "a/../../b", "link", "link/id_ed25519", "",
]`, outside))
	got, ignored, err = Narrow(start)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, start) {
		t.Errorf("entries leading out took effect: %v", got)
	}
	if len(ignored) != 10 {
		t.Errorf("ignored %d of 10: %q", len(ignored), ignored)
	}
	if _, ok := Access(got, filepath.Join(outside, "id_ed25519")); ok {
		t.Error("the repo reached a folder outside the grant")
	}

	// A read-only folder's file isn't read at all, since it has nothing to give
	// up, and a file in one doesn't reach back up.
	writeConf(t, roDir, `read_only = 7`)
	writeConf(t, repo, ``)
	if _, _, err := Narrow(start); err != nil {
		t.Errorf("read a read-only folder's file: %v", err)
	}
}

// What the file holds, on any folder list, can't give any path more than it had.
func TestNarrowOnlyEverTakesAway(t *testing.T) {
	root := tempDir(t)
	names := []string{"a", "b", "c"}
	dirs := []string{root}
	for _, x := range names {
		for _, y := range names {
			dirs = append(dirs, filepath.Join(root, x), filepath.Join(root, x, y))
		}
	}
	for _, d := range dirs {
		mkdir(t, d)
	}
	rules := []string{".", "a", "a/b", "b/c", "c", "a/../b", "../x", "/", "a/absent"}
	rank := func(folders []event.Folder, path string) int {
		switch access, ok := Access(folders, path); {
		case !ok:
			return 0
		case access == event.AccessRW:
			return 2
		default:
			return 1
		}
	}

	rng := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		var start []event.Folder
		for _, d := range dirs {
			if rng.IntN(4) != 0 || slices.ContainsFunc(start, func(f event.Folder) bool { return f.Path == d }) {
				continue
			}
			access := event.AccessRW
			if rng.IntN(2) == 0 {
				access = event.AccessRO
			}
			start = append(start, event.Folder{Path: d, Access: access})
		}
		var picked []string
		for _, r := range rules {
			if rng.IntN(2) == 0 {
				picked = append(picked, fmt.Sprintf("%q", r))
			}
		}
		content := "read_only = [" + strings.Join(picked, ",") + "]"
		for _, d := range dirs {
			os.Remove(filepath.Join(d, ".omni.conf"))
		}
		dir := dirs[rng.IntN(len(dirs))]
		writeConf(t, dir, content)

		got, _, err := Narrow(start)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range append(slices.Clone(dirs), filepath.Join(root, "a", "absent", "f")) {
			if before, after := rank(start, p), rank(got, p); after > before {
				t.Fatalf("%s went from %d to %d\nstart %v\nfile in %s: %s\ngot %v", p, before, after, start, dir, content, got)
			}
		}
	}
}

// The repo's owner asked for less. Not being able to tell what is no reason to
// give the session more.
func TestUnreadableFileFailsClosed(t *testing.T) {
	for name, content := range map[string]string{
		"not toml":   "read_only = [",
		"wrong type": `read_only = "vendor"`,
		"mixed list": `read_only = ["vendor", 1]`,
	} {
		t.Run(name, func(t *testing.T) {
			repo := tempDir(t)
			writeConf(t, repo, content)
			if _, _, err := Narrow([]event.Folder{rw(repo)}); err == nil {
				t.Error("no error")
			}
		})
	}
	t.Run("fifo", func(t *testing.T) {
		repo := tempDir(t)
		if err := mkfifo(filepath.Join(repo, ".omni.conf")); err != nil {
			t.Skip(err)
		}
		if _, _, err := Narrow([]event.Folder{rw(repo)}); err == nil {
			t.Error("no error")
		}
	})
	t.Run("huge", func(t *testing.T) {
		repo := tempDir(t)
		writeConf(t, repo, strings.Repeat("#", 2<<20))
		if _, _, err := Narrow([]event.Folder{rw(repo)}); err == nil {
			t.Error("no error")
		}
	})
}

func TestNarrowLeavesTheInputAlone(t *testing.T) {
	repo := tempDir(t)
	writeConf(t, repo, `read_only = ["."]`)
	start := []event.Folder{rw(repo)}
	if _, _, err := Narrow(start); err != nil {
		t.Fatal(err)
	}
	if start[0].Access != event.AccessRW {
		t.Error("changed the caller's list")
	}
}

func TestAccess(t *testing.T) {
	folders := []event.Folder{rw("/a"), ro("/a/b"), rw("/a/b/c")}
	for path, want := range map[string]event.FolderAccess{
		"/a": event.AccessRW, "/a/x": event.AccessRW, "/a/b": event.AccessRO,
		"/a/b/x": event.AccessRO, "/a/b/c/d": event.AccessRW,
	} {
		if got, ok := Access(folders, path); !ok || got != want {
			t.Errorf("Access(%s) = %s, %v", path, got, ok)
		}
	}
	for _, path := range []string{"/", "/ab", "/b"} {
		if got, ok := Access(folders, path); ok {
			t.Errorf("Access(%s) = %s", path, got)
		}
	}
	if _, ok := Access([]event.Folder{rw("/")}, "/etc"); !ok {
		t.Error("the root folder holds everything")
	}
}

func TestWithGrants(t *testing.T) {
	start := []event.Folder{rw("/a")}
	entry := func(body event.Body) event.Entry { return event.Entry{Item: event.Item{Body: body}} }
	got := WithGrants(start, []event.Entry{
		entry(event.FolderGrant{Path: "/b", Access: event.AccessRO}),
		entry(event.Notice{Text: "unrelated"}),
		entry(event.FolderGrant{Path: "/a", Access: event.AccessRO}),
		entry(event.FolderGrant{Path: "/b", Access: event.AccessRW}),
	})
	if want := []event.Folder{ro("/a"), rw("/b")}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if start[0].Access != event.AccessRW {
		t.Error("changed the caller's list")
	}
}
