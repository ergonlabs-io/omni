package project

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
	if got, err := SessionFolders(p, filepath.Join(wt, "vendor")); err != nil || got[len(got)-1] != ro(filepath.Join(wt, "vendor")) {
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
	if err != nil || ignored != "" {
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
	if !slices.Equal(got, start) || ignored != "" {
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
	if !strings.HasPrefix(ignored, "ignored 10 ") {
		t.Errorf("not all 10 ignored: %q", ignored)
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

func confOf(rules []string) string {
	var b strings.Builder
	b.WriteString("read_only = [\n")
	for _, r := range rules {
		fmt.Fprintf(&b, "%q,\n", r)
	}
	b.WriteString("]\n")
	return b.String()
}

func numbered(n int, format string) []string {
	rules := make([]string, n)
	for i := range rules {
		rules[i] = fmt.Sprintf(format, i)
	}
	return rules
}

func TestNarrowReadsAtMostMaxRules(t *testing.T) {
	repo := tempDir(t)
	writeConf(t, repo, confOf(numbered(maxRules+500, "d%d")))

	got, ignored, err := Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxRules+1 {
		t.Errorf("session keeps %d folders", len(got))
	}
	if !strings.HasPrefix(ignored, "ignored 500 ") || !strings.Contains(ignored, ".omni.conf") {
		t.Errorf("notice = %q", ignored)
	}
	last := filepath.Join(repo, fmt.Sprintf("d%d", maxRules-1))
	if a, _ := Access(got, last); a != event.AccessRO {
		t.Errorf("the last rule read gave %q", a)
	}
	if a, _ := Access(got, filepath.Join(repo, fmt.Sprintf("d%d", maxRules))); a != event.AccessRW {
		t.Errorf("the first rule past the cap gave %q", a)
	}
}

// The cap is per file, so a hostile repo can't use up the rules of the repo next
// to it in the same project.
func TestNarrowCapsEachFileAlone(t *testing.T) {
	hostile, honest := tempDir(t), tempDir(t)
	writeConf(t, hostile, confOf(numbered(maxRules+1, "d%d")))
	writeConf(t, honest, `read_only = ["vendor"]`)

	got, _, err := Narrow([]event.Folder{rw(hostile), rw(honest)})
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := Access(got, filepath.Join(honest, "vendor")); a != event.AccessRO {
		t.Errorf("the second repo's rule gave %q", a)
	}
}

func TestNarrowCollapsesIgnoredRules(t *testing.T) {
	repo := tempDir(t)
	rule := strings.Repeat("x", 1<<19)
	writeConf(t, repo, confOf(append(numbered(maxRules-1, "../%d"), "../"+rule)))

	got, ignored, err := Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []event.Folder{rw(repo)}) {
		t.Errorf("got %v", got)
	}
	if !strings.HasPrefix(ignored, fmt.Sprintf("ignored %d ", maxRules)) {
		t.Errorf("notice = %q", ignored)
	}
	if len(ignored) > 4096 {
		t.Errorf("the notice is %d bytes", len(ignored))
	}
}

func TestNarrowSameRuleTwice(t *testing.T) {
	repo := tempDir(t)
	mkdir(t, filepath.Join(repo, "vendor"))
	writeConf(t, repo, `read_only = ["vendor", "vendor/", "./vendor", "."]`)

	got, ignored, err := Narrow([]event.Folder{rw(repo)})
	if err != nil || ignored != "" {
		t.Fatalf("Narrow: %q, %v", ignored, err)
	}
	want := []event.Folder{ro(repo), ro(filepath.Join(repo, "vendor"))}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// One rule can be most of the file. A path is walked once per component, so this
// is what a limit on the number of rules alone would leave open.
func TestNarrowRefusesARuleTooLongToWalk(t *testing.T) {
	repo := tempDir(t)
	writeConf(t, repo, confOf([]string{strings.Repeat("a/", 1<<19-16)}))

	got, ignored, err := Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []event.Folder{rw(repo)}) {
		t.Errorf("got %d folders", len(got))
	}
	if !strings.Contains(ignored, "over 1024 bytes") || len(ignored) > 4096 {
		t.Errorf("notice = %.300q", ignored)
	}
}

func TestNarrowRefusesARuleTooDeep(t *testing.T) {
	repo := tempDir(t)
	fits := strings.Repeat("a/", maxRuleDeep-1) + "b"
	deep := strings.Repeat("a/", maxRuleDeep) + "b"
	writeConf(t, repo, confOf([]string{fits, deep}))

	got, ignored, err := Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !strings.HasPrefix(ignored, "ignored 1 ") || !strings.Contains(ignored, "deep") {
		t.Errorf("got %v, notice %q", got, ignored)
	}
}

// As deep as the limits let a file go.
func BenchmarkNarrowDeepRules(b *testing.B) {
	repo, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	rules := numbered(maxRules, strings.Repeat("a/", maxRuleDeep-1)+"%d")
	if err := os.WriteFile(filepath.Join(repo, ".omni.conf"), []byte(confOf(rules)), 0o644); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, _, err := Narrow([]event.Folder{rw(repo)}); err != nil {
			b.Fatal(err)
		}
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

func TestWithGrantsKeepsWhatARepoHoldsBack(t *testing.T) {
	entry := func(body event.Body) event.Entry { return event.Entry{Item: event.Item{Body: body}} }
	got := WithGrants([]event.Folder{ro("/a/x")}, []event.Entry{
		entry(event.FolderGrant{Path: "/a", Access: event.AccessRW, ReadOnly: []string{"/a/x", "/a/y"}}),
	})
	if want := []event.Folder{ro("/a/x"), rw("/a"), ro("/a/y")}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNarrowGrant(t *testing.T) {
	repo := tempDir(t)
	writeConf(t, repo, `read_only = ["secrets", "secrets/deep", "docs/*", "../out"]`)
	secrets := mkdir(t, filepath.Join(repo, "secrets"))
	deep := mkdir(t, filepath.Join(secrets, "deep"))
	held := []event.Folder{rw(repo)}

	grant := func(path string, access event.FolderAccess) event.FolderGrant {
		t.Helper()
		g, _, err := NarrowGrant(held, event.FolderGrant{Path: path, Access: access})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	g := grant(repo, event.AccessRW)
	if want := []string{filepath.Join(repo, "docs/*"), secrets, deep}; g.Access != event.AccessRW || !slices.Equal(g.ReadOnly, want) {
		t.Errorf("the folder: %+v, want %v", g, want)
	}
	for _, path := range []string{secrets, deep, filepath.Join(deep, "more")} {
		if g := grant(path, event.AccessRW); g.Access != event.AccessRO || g.ReadOnly != nil {
			t.Errorf("%s: %+v", path, g)
		}
	}
	if g := grant(filepath.Join(repo, "src"), event.AccessRW); g.Access != event.AccessRW || g.ReadOnly != nil {
		t.Errorf("beside the rules: %+v", g)
	}
	if g := grant(repo, event.AccessRO); g.ReadOnly != nil {
		t.Errorf("read-only already: %+v", g)
	}
	if _, notice, err := NarrowGrant(nil, event.FolderGrant{Path: repo, Access: event.AccessRW}); err != nil || !strings.Contains(notice, "../out") {
		t.Errorf("notice = %q, %v", notice, err)
	}
	held = nil
	if g := grant(secrets, event.AccessRW); g.Access != event.AccessRW {
		t.Errorf("no folder around it and no repo, so no rule reaches it: %+v", g)
	}
}

// volumeFoldsCase skips on a volume that tells case apart, where none of what
// these tests guard against can happen.
func volumeFoldsCase(t *testing.T, dir string) {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe")
	writeFile(t, probe)
	defer os.Remove(probe)
	if _, err := os.Stat(filepath.Join(dir, "caseprobe")); err != nil {
		t.Skip("this volume tells case apart")
	}
}

func TestCanonicalIsTheDisksSpelling(t *testing.T) {
	root := tempDir(t)
	volumeFoldsCase(t, root)
	nfd, nfc := "cafe\u0301", "caf\u00e9"
	dir := mkdir(t, filepath.Join(root, "Foo", nfd, "Bar"))
	writeFile(t, filepath.Join(dir, "File"))

	got, err := Canonical(filepath.Join(root, "FOO", strings.ToUpper(nfc), "bar", "FILE"))
	if want := filepath.Join(dir, "File"); err != nil || got != want {
		t.Errorf("Canonical = %q, %v, want %q", got, err, want)
	}
	got, err = Canonical(filepath.Join(root, "FOO", "New", "Tail"))
	if want := filepath.Join(root, "Foo", "New", "Tail"); err != nil || got != want {
		t.Errorf("missing tail: %q, %v, want %q", got, err, want)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink("foo", link); err != nil {
		t.Fatal(err)
	}
	got, err = Canonical(link)
	if want := filepath.Join(root, "Foo"); err != nil || got != want {
		t.Errorf("through a symlink: %q, %v, want %q", got, err, want)
	}
}

// A file can have several names. The one asked for stays, even with the kernel
// remembering another.
func TestCanonicalKeepsTheNameOfAHardLink(t *testing.T) {
	root := tempDir(t)
	a, b := mkdir(t, filepath.Join(root, "a")), mkdir(t, filepath.Join(root, "b"))
	writeFile(t, filepath.Join(a, "one"))
	if err := os.Link(filepath.Join(a, "one"), filepath.Join(b, "two")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(a, "one"), filepath.Join(a, "three")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{filepath.Join(a, "one"), filepath.Join(b, "two"), filepath.Join(a, "three")} {
		if got, err := Canonical(want); err != nil || got != want {
			t.Errorf("Canonical = %q, %v, want %q", got, err, want)
		}
	}
}

// walk is all other platforms have, so it gets the same case here.
func TestSpellingFromListings(t *testing.T) {
	root := tempDir(t)
	volumeFoldsCase(t, root)
	dir := mkdir(t, filepath.Join(root, "Foo", "cafe\u0301"))
	got, err := newSpeller().walk(filepath.Join(root, "FOO", "CAF\u00c9"))
	if err != nil || got != dir {
		t.Errorf("walk = %q, %v, want %q", got, err, dir)
	}
	if got, err := newSpeller().walk("/"); err != nil || got != "/" {
		t.Errorf("walk of the root = %q, %v", got, err)
	}
}

func TestCanonicalThroughAFolderThatCannotBeListed(t *testing.T) {
	root := tempDir(t)
	dir := mkdir(t, filepath.Join(root, "locked"))
	mkdir(t, filepath.Join(dir, "inner"))
	if err := os.Chmod(dir, 0o311); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	want := filepath.Join(dir, "inner")
	if got, err := Canonical(want); err != nil || got != want {
		t.Errorf("Canonical = %q, %v", got, err)
	}
}

func TestReadOnlyHoldsInAnySpelling(t *testing.T) {
	repo := tempDir(t)
	volumeFoldsCase(t, repo)
	mkdir(t, filepath.Join(repo, "secrets"))
	writeConf(t, repo, `read_only = ["secrets"]`)
	folders, _, err := Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	same, err := Canonical(filepath.Join(repo, "SECRETS", "key"))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := Access(folders, same); a != event.AccessRO {
		t.Errorf("%s is %q", same, a)
	}

	// A rule spelled differently from the disk names the same folder.
	writeConf(t, repo, `read_only = ["SECRETS"]`)
	if folders, _, err = Narrow([]event.Folder{rw(repo)}); err != nil {
		t.Fatal(err)
	}
	if a, _ := Access(folders, filepath.Join(repo, "secrets", "key")); a != event.AccessRO {
		t.Errorf("a rule in another spelling: %q in %v", a, folders)
	}
}

// A record can hold a spelling the disk doesn't, as when a folder is renamed to
// differ only by case. The rule still counts, and isn't taken to leave the folder.
func TestRuleInAFolderSpelledDifferentlyByTheRecord(t *testing.T) {
	root := tempDir(t)
	volumeFoldsCase(t, root)
	repo := mkdir(t, filepath.Join(root, "repo"))
	mkdir(t, filepath.Join(repo, "secrets"))
	writeConf(t, repo, `read_only = ["secrets"]`)
	folders, notice, err := Narrow([]event.Folder{rw(filepath.Join(root, "REPO"))})
	if err != nil || notice != "" {
		t.Fatalf("Narrow: %q, %v", notice, err)
	}
	if a, _ := Access(folders, filepath.Join(repo, "secrets", "key")); a != event.AccessRO {
		t.Errorf("%q in %v", a, folders)
	}
}

func TestKeepReadOnly(t *testing.T) {
	from, to := tempDir(t), tempDir(t)
	for _, dir := range []string{"sub/vendor", "open"} {
		if err := os.MkdirAll(filepath.Join(from, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	elsewhere := tempDir(t)
	held := []event.Folder{rw(from), ro(filepath.Join(from, "sub", "vendor")), ro(filepath.Join(from, "gone")), rw(filepath.Join(from, "open")), ro(elsewhere), ro(filepath.Join(to, "already"))}
	got, err := KeepReadOnly([]event.Folder{rw(to), rw(filepath.Join(to, "sub", "vendor"))}, held, from, to)
	if err != nil {
		t.Fatal(err)
	}
	want := []event.Folder{rw(to), ro(filepath.Join(to, "sub", "vendor")), ro(filepath.Join(to, "gone"))}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A link can be swapped for a folder, which nothing would then hold read-only.
func TestKeepReadOnlyRefusesALink(t *testing.T) {
	from, to, out := tempDir(t), tempDir(t), tempDir(t)
	if err := os.Symlink(out, filepath.Join(to, "sub")); err != nil {
		t.Fatal(err)
	}
	if got, err := KeepReadOnly([]event.Folder{rw(to)}, []event.Folder{ro(filepath.Join(from, "sub", "vendor"))}, from, to); err == nil {
		t.Fatalf("%+v", got)
	}
}

// A worktree gets what the project has there, and no more of it.
func TestSessionFoldersAddOnlyWhatTheProjectCovers(t *testing.T) {
	repo := newRepo(t)
	sub := mkdir(t, filepath.Join(repo, "sub"))
	mkdir(t, filepath.Join(repo, "other"))
	writeFile(t, filepath.Join(sub, "x"))
	writeFile(t, filepath.Join(repo, "other", "x"))
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "two folders")
	wt := filepath.Join(tempDir(t), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "a", wt)

	got, err := SessionFolders(Project{Folders: []event.Folder{rw(sub)}}, filepath.Join(wt, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []event.Folder{rw(sub), rw(filepath.Join(wt, "sub"))}; !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A rule in the main checkout counts for a grant in a worktree of it, as it does for
// a session starting there.
func TestNarrowGrantInAWorktree(t *testing.T) {
	repo := newRepo(t)
	vendor := mkdir(t, filepath.Join(repo, "vendor"))
	writeFile(t, filepath.Join(vendor, "x"))
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "vendor")
	wt := filepath.Join(tempDir(t), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "a", wt)
	writeConf(t, repo, "read_only = [\"vendor\"]\n")

	copied := filepath.Join(wt, "vendor")
	g, _, err := NarrowGrant(nil, event.FolderGrant{Path: copied, Access: event.AccessRW})
	if err != nil {
		t.Fatal(err)
	}
	if g.Access != event.AccessRO {
		t.Fatalf("%+v", g)
	}
	g, _, err = NarrowGrant(nil, event.FolderGrant{Path: wt, Access: event.AccessRW})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.ReadOnly, []string{copied}) {
		t.Fatalf("%+v", g)
	}

	// The file can be in a folder of the repo, and only in the main checkout.
	writeFile(t, filepath.Join(vendor, "kept"))
	writeConf(t, vendor, "read_only = [\"kept\"]\n")
	g, _, err = NarrowGrant(nil, event.FolderGrant{Path: copied, Access: event.AccessRW})
	if err != nil {
		t.Fatal(err)
	}
	if g.Access != event.AccessRO {
		t.Fatalf("%+v", g)
	}
	writeConf(t, repo, "")
	g, _, err = NarrowGrant(nil, event.FolderGrant{Path: copied, Access: event.AccessRW})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(g.ReadOnly, []string{filepath.Join(copied, "kept")}) {
		t.Fatalf("%+v", g)
	}
}

func held(path string) event.Folder { return event.Folder{Path: path, Access: event.AccessName} }

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// A rule through a link pins what it leads to and holds the name, and with no link
// the two are one place and there is no name to hold.
func TestARuleThroughALinkHoldsItsName(t *testing.T) {
	repo := tempDir(t)
	mkdir(t, filepath.Join(repo, "public", "x"))
	mkdir(t, filepath.Join(repo, "plain"))
	link(t, "public", filepath.Join(repo, "vendor"))
	link(t, "public", filepath.Join(repo, "way"))
	writeConf(t, repo, `read_only = ["vendor", "way/x", "plain"]`)
	got, notice, err := Narrow([]event.Folder{rw(repo)})
	if err != nil || notice != "" {
		t.Fatalf("%v, %q", err, notice)
	}
	want := []event.Folder{rw(repo),
		ro(filepath.Join(repo, "public")), held(filepath.Join(repo, "vendor")),
		ro(filepath.Join(repo, "public", "x")), held(filepath.Join(repo, "way", "x")),
		ro(filepath.Join(repo, "plain"))}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// Nothing that goes by what a path gives it hears of a name.
	if access, _ := Access(got, filepath.Join(repo, "vendor")); access != event.AccessRW {
		t.Fatalf("a name decided access: %s", access)
	}
	// And one that leads out is still ignored, with nothing held.
	writeConf(t, repo, `read_only = ["out"]`)
	link(t, tempDir(t), filepath.Join(repo, "out"))
	got, notice, err = Narrow([]event.Folder{rw(repo)})
	if err != nil || notice == "" || len(got) != 1 {
		t.Fatalf("%+v, %q, %v", got, notice, err)
	}
}

func TestNarrowGrantHoldsTheName(t *testing.T) {
	repo := tempDir(t)
	mkdir(t, filepath.Join(repo, "public"))
	link(t, "public", filepath.Join(repo, "vendor"))
	writeConf(t, repo, `read_only = ["vendor"]`)
	got, _, err := NarrowGrant(nil, event.FolderGrant{Path: repo, Access: event.AccessRW})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ReadOnly, []string{filepath.Join(repo, "public")}) || !slices.Equal(got.Names, []string{filepath.Join(repo, "vendor")}) {
		t.Fatalf("%+v", got)
	}
	folders := WithGrants([]event.Folder{ro(repo)}, []event.Entry{{Item: event.Item{Body: got}}})
	if !slices.Contains(folders, held(filepath.Join(repo, "vendor"))) {
		t.Fatalf("%+v", folders)
	}
}

// In a linked worktree the main checkout's rule counts at the same place, and that
// has a name as well as a target.
func TestNarrowGrantInAWorktreeHoldsTheName(t *testing.T) {
	repo := newRepo(t)
	mkdir(t, filepath.Join(repo, "public"))
	writeFile(t, filepath.Join(repo, "public", "x"))
	link(t, "public", filepath.Join(repo, "vendor"))
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "a link")
	wt := filepath.Join(tempDir(t), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "a", wt)
	writeConf(t, repo, `read_only = ["vendor"]`)

	got, _, err := NarrowGrant(nil, event.FolderGrant{Path: wt, Access: event.AccessRW})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ReadOnly, []string{filepath.Join(wt, "public")}) || !slices.Equal(got.Names, []string{filepath.Join(wt, "vendor")}) {
		t.Fatalf("%+v", got)
	}
}

func TestKeepReadOnlyCarriesANameOver(t *testing.T) {
	from, to, other := tempDir(t), tempDir(t), tempDir(t)
	mkdir(t, filepath.Join(from, "public"))
	mkdir(t, filepath.Join(to, "public"))
	got, err := KeepReadOnly([]event.Folder{rw(to)}, []event.Folder{
		rw(from), ro(filepath.Join(from, "public")), held(filepath.Join(from, "vendor")), held(filepath.Join(other, "vendor")),
	}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if want := []event.Folder{rw(to), ro(filepath.Join(to, "public")), held(filepath.Join(to, "vendor"))}; !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A name is no folder, so a grant at the same path can't turn it into one.
func TestAGrantDoesntTurnANameIntoAFolder(t *testing.T) {
	name := held("/repo/vendor")
	got := WithGrants([]event.Folder{name}, []event.Entry{{Item: event.Item{Body: event.FolderGrant{Path: name.Path, Access: event.AccessRW}}}})
	if !slices.Contains(got, name) || !slices.Contains(got, rw(name.Path)) {
		t.Fatalf("%+v", got)
	}
}

func TestInherit(t *testing.T) {
	source := event.SessionMeta{
		Folders:   []event.Folder{rw("/a"), ro("/b"), ro("/c"), held("/a/name")},
		Inherited: []event.Folder{rw("/above"), rw("/a")},
	}
	granted := []event.Entry{
		{Item: event.Item{Body: event.FolderGrant{Path: "/b", Access: event.AccessRW}}},
		{Item: event.Item{Body: event.FolderGrant{Path: "/d", Access: event.AccessRW}}},
	}
	want := []event.Folder{rw("/above"), rw("/a"), rw("/b"), rw("/d")}
	if got := Inherit(source, granted); !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestMoved(t *testing.T) {
	dir := tempDir(t)
	real := mkdir(t, filepath.Join(dir, "real"))
	if _, moved, err := Moved(real); moved || err != nil {
		t.Fatalf("%v, %v", moved, err)
	}
	if _, moved, err := Moved(filepath.Join(real, "not", "there")); moved || err != nil {
		t.Fatalf("a missing path: %v, %v", moved, err)
	}
	via := filepath.Join(dir, "via")
	link(t, real, via)
	if got, moved, err := Moved(via); !moved || got != real || err != nil {
		t.Fatalf("%q, %v, %v", got, moved, err)
	}
	// macOS's data volume is another spelling of the same place.
	if long := "/System/Volumes/Data" + real; runtime.GOOS == "darwin" && dirExists(long) {
		if got, moved, err := Moved(long); moved || got != real || err != nil {
			t.Fatalf("through the data volume: %q, %v, %v", got, moved, err)
		}
	}
	// One name in two cases is one place or two links' worth of trouble, by volume.
	upper := filepath.Join(dir, "REAL")
	if _, err := os.Lstat(upper); err == nil {
		if _, moved, err := Moved(upper); moved || err != nil {
			t.Fatalf("spelling alone: %v, %v", moved, err)
		}
		return
	}
	link(t, real, upper)
	if _, moved, err := Moved(upper); !moved || err != nil {
		t.Fatalf("a link differing only in case: %v, %v", moved, err)
	}
}

// Where a volume tells case apart, a missing name isn't its neighbour in another case.
func TestARuleOnAMissingNameKeepsItsCase(t *testing.T) {
	repo := tempDir(t)
	mkdir(t, filepath.Join(repo, "SECRETS"))
	if _, err := os.Lstat(filepath.Join(repo, "secrets")); err == nil {
		return // this one folds case, and they are one place
	}
	writeConf(t, repo, `read_only = ["secrets"]`)
	got, _, err := Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	if want := []event.Folder{rw(repo), ro(filepath.Join(repo, "secrets"))}; !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got, err := NewLookup(100).Spelled(repo, "secrets"); err != nil || got != "secrets" {
		t.Fatalf("the walk landed on the neighbour: %q, %v", got, err)
	}
}

func TestTakenBringsAccessDownAndGivesNothing(t *testing.T) {
	name := func(p string) event.Folder { return event.Folder{Path: p, Access: event.AccessName} }
	for _, tt := range []struct {
		name      string
		have, now []event.Folder
		want      []event.FolderGrant
	}{
		{name: "the same", have: []event.Folder{rw("/a")}, now: []event.Folder{rw("/a")}},
		{name: "a folder taken down", have: []event.Folder{rw("/a")}, now: []event.Folder{ro("/a")},
			want: []event.FolderGrant{{Path: "/a", Access: event.AccessRO}}},
		{name: "a folder it never had", have: []event.Folder{rw("/a")}, now: []event.Folder{rw("/a"), ro("/b")}},
		{name: "already read-only", have: []event.Folder{ro("/a")}, now: []event.Folder{ro("/a"), ro("/a/b")}},
		{name: "given back since", have: []event.Folder{ro("/a")}, now: []event.Folder{rw("/a")}},
		{name: "a place inside", have: []event.Folder{rw("/a")}, now: []event.Folder{rw("/a"), ro("/a/b"), name("/a/c")},
			want: []event.FolderGrant{{Path: "/a", Access: event.AccessRW, ReadOnly: []string{"/a/b"}, Names: []string{"/a/c"}}}},
		{name: "the deepest holder", have: []event.Folder{rw("/a"), rw("/a/b")}, now: []event.Folder{rw("/a"), rw("/a/b"), ro("/a/b/c")},
			want: []event.FolderGrant{{Path: "/a/b", Access: event.AccessRW, ReadOnly: []string{"/a/b/c"}}}},
		{name: "inside a read-only place", have: []event.Folder{rw("/a"), ro("/a/b")}, now: []event.Folder{rw("/a"), ro("/a/b"), ro("/a/b/c")}},
		{name: "a name already held", have: []event.Folder{rw("/a"), name("/a/c")}, now: []event.Folder{rw("/a"), name("/a/c")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Taken(tt.have, tt.now)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func manyFiles(t *testing.T, dir string, n int) {
	t.Helper()
	for i := range n {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A repo chooses what a lookup costs, and each directory costs what it holds, once.
func TestALookupPaysForADirectoryOnceAndStops(t *testing.T) {
	a, err := Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b, err := Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manyFiles(t, a, 100)
	manyFiles(t, b, 100)
	l := NewLookup(1 << 20)
	if _, _, err := l.Moved(filepath.Join(a, "f0")); err != nil {
		t.Fatal(err)
	}
	left := l.sp.left
	if left > 1<<20-100 {
		t.Fatalf("listing a directory of 100 cost %d", 1<<20-left)
	}
	for i := range 50 {
		name := fmt.Sprintf("f%d", i)
		if got, err := l.Spelled(a, name); err != nil || got != name {
			t.Fatalf("%q, %v", got, err)
		}
		if _, moved, err := l.Moved(filepath.Join(a, name)); moved || err != nil {
			t.Fatalf("moved = %v, %v", moved, err)
		}
	}
	if l.sp.left != left {
		t.Fatalf("a directory it has listed cost %d more", left-l.sp.left)
	}

	l.sp.left = 50
	if got, err := l.Spelled(b, "missing"); err != nil || got != "missing" {
		t.Fatalf("a name that isn't there lists nothing: %q, %v", got, err)
	}
	if _, err := l.Spelled(b, "f0"); !errors.Is(err, ErrTooManyNames) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := l.Moved(filepath.Join(b, "f1")); !errors.Is(err, ErrTooManyNames) {
		t.Fatalf("a spent Lookup answered: %v", err)
	}
}

// A grant widens a session's folders when it reaches a new place, gives write where a
// folder of its own at that path doesn't, or touches a held name. Giving read where
// there is read, or taking write away, doesn't.
func TestWidens(t *testing.T) {
	have := []event.Folder{
		{Path: "/w", Access: event.AccessRW},
		{Path: "/w/docs", Access: event.AccessRO},
		{Path: "/r", Access: event.AccessRO},
		{Path: "/w/link", Access: event.AccessName},
	}
	for _, c := range []struct {
		path   string
		access event.FolderAccess
		want   bool
	}{
		{"/elsewhere", event.AccessRO, true},
		{"/r", event.AccessRW, true},
		{"/r/inner", event.AccessRW, true},
		{"/w/docs", event.AccessRW, true},
		{"/w/sub", event.AccessRW, true},
		{"/w/link", event.AccessRO, true},
		{"/w", event.AccessRW, false},
		{"/w", event.AccessRO, false},
		{"/w/sub", event.AccessRO, false},
		{"/r", event.AccessRO, false},
		{"/r/inner", event.AccessRO, false},
	} {
		if got := Widens(have, event.FolderGrant{Path: c.path, Access: c.access}); got != c.want {
			t.Errorf("%s %s: widens %v, want %v", c.access, c.path, got, c.want)
		}
	}
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}
