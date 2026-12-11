package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s := NewStore(t.TempDir())
	s.home = t.TempDir()
	return s
}

// tempDir is a t.TempDir with its symlinks resolved, because the folders that
// come back are canonical and on macOS the temporary directory isn't.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func rw(path string) event.Folder { return event.Folder{Path: path, Access: event.AccessRW} }
func ro(path string) event.Folder { return event.Folder{Path: path, Access: event.AccessRO} }

func TestRecordOnDisk(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	p, err := s.Create("c1", "shop-api", []event.Folder{rw(dir), ro(filepath.Join(dir, "vendor"))})
	if err != nil {
		t.Fatal(err)
	}
	bridge := Defaults{Model: "claude-sonnet-5", Policy: "strict", Budget: "5usd", Bridge: true}
	if _, err := s.Update(p.ID, Update{Defaults: &bridge}); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(s.dir, string(p.ID)+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "name", "aliases", "folders", "defaults", "createdAtMs"} {
		if _, ok := got[key]; !ok {
			t.Errorf("record has no %q: %s", key, data)
		}
	}
	folders := got["folders"].([]any)
	if access := folders[1].(map[string]any)["access"]; access != "ro" {
		t.Errorf("access = %v, want ro", access)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode: %v, %v", fi.Mode(), err)
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("left behind %v", entries)
	}

	if !strings.HasPrefix(string(p.ID), "prj_") {
		t.Errorf("id = %q", p.ID)
	}
	if reread, err := s.Get(p.ID); err != nil || reread.Defaults != bridge || reread.Name != "shop-api" {
		t.Errorf("Get = %+v, %v", reread, err)
	}
}

// A crash between writing the temporary file and renaming it leaves the old
// record, which is what makes the write atomic.
func TestCrashedWriteLeavesTheRecord(t *testing.T) {
	s := newStore(t)
	p, err := s.Create("", "shop", []event.Folder{rw(tempDir(t))})
	if err != nil {
		t.Fatal(err)
	}
	torn := filepath.Join(s.dir, string(p.ID)+".json.123")
	if err := os.WriteFile(torn, []byte(`{"id":`), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != p.ID {
		t.Errorf("List = %+v", list)
	}
}

// Skipping a record that can't be read would make its folders look unclaimed.
func TestUnreadableRecordFailsResolve(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	p, err := s.Create("", "shop", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, string(p.ID)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveOrCreate(dir); err == nil {
		t.Error("ResolveOrCreate went ahead without a record")
	}
}

func TestRecordMustMatchItsFile(t *testing.T) {
	s := newStore(t)
	p, err := s.Create("", "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, string(p.ID)+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "prj_copy.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("prj_copy"); err == nil {
		t.Error("read a record filed under another ID")
	}
}

func TestIDCannotLeaveTheStore(t *testing.T) {
	s := newStore(t)
	for _, id := range []event.ProjectID{"", ".", "..", "../evil", `a\b`, "a\x00b"} {
		if _, err := s.Get(id); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v", id, err)
		}
	}
	if _, err := s.Get("prj_missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get = %v, want ErrNotFound", err)
	}
}

func TestResolveTakesTheLongestMatch(t *testing.T) {
	s := newStore(t)
	root := tempDir(t)
	nested := mkdir(t, filepath.Join(root, "services", "api"))
	sibling := mkdir(t, root+"-sibling")
	outer, err := s.Create("", "outer", []event.Folder{rw(root)})
	if err != nil {
		t.Fatal(err)
	}
	inner, err := s.Create("", "inner", []event.Folder{ro(nested)})
	if err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]event.ProjectID{
		root:                                   outer.ID,
		filepath.Join(root, "services"):        outer.ID,
		nested:                                 inner.ID,
		filepath.Join(nested, "pkg", "absent"): inner.ID,
	} {
		p, ok, err := s.Resolve(path)
		if err != nil || !ok || p.ID != want {
			t.Errorf("Resolve(%s) = %s, %v, %v, want %s", path, p.Name, ok, err, want)
		}
	}
	if _, ok, err := s.Resolve(sibling); ok || err != nil {
		t.Errorf("a folder sharing a prefix resolved: %v, %v", ok, err)
	}
}

func TestResolveFollowsSymlinks(t *testing.T) {
	s := newStore(t)
	real := tempDir(t)
	link := filepath.Join(tempDir(t), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	p, err := s.Create("", "shop", []event.Folder{rw(link)})
	if err != nil {
		t.Fatal(err)
	}
	if p.Folders[0].Path != real {
		t.Errorf("folder = %s, want %s", p.Folders[0].Path, real)
	}
	if got, ok, _ := s.Resolve(real); !ok || got.ID != p.ID {
		t.Errorf("Resolve(%s) missed", real)
	}
}

func TestResolveOrCreateIsSilent(t *testing.T) {
	s := newStore(t)
	dir := mkdir(t, filepath.Join(tempDir(t), "shop-api"))

	if _, ok, err := s.Resolve(dir); ok || err != nil {
		t.Fatalf("Resolve = %v, %v", ok, err)
	}
	if list, _ := s.List(); len(list) != 0 {
		t.Fatalf("Resolve created %+v", list)
	}

	p, err := s.ResolveOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "shop-api" || !slices.Equal(p.Folders, []event.Folder{rw(dir)}) {
		t.Errorf("created %+v", p)
	}
	again, err := s.ResolveOrCreate(filepath.Join(dir, "sub"))
	if err != nil || again.ID != p.ID {
		t.Errorf("second resolve = %+v, %v", again, err)
	}

	other := mkdir(t, filepath.Join(tempDir(t), "shop-api"))
	clash, err := s.ResolveOrCreate(other)
	if err != nil || clash.Name != "shop-api-2" {
		t.Errorf("clashing name = %+v, %v", clash, err)
	}
}

func TestResolveOrCreateIsOneStep(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	var wg sync.WaitGroup
	ids := make([]event.ProjectID, 16)
	for i := range ids {
		wg.Go(func() {
			p, err := s.ResolveOrCreate(dir)
			if err != nil {
				t.Error(err)
			}
			ids[i] = p.ID
		})
	}
	wg.Wait()
	if len(slices.Compact(ids)) != 1 {
		t.Errorf("ids differ: %v", ids)
	}
	if list, _ := s.List(); len(list) != 1 {
		t.Errorf("made %d projects", len(list))
	}
}

// A project at the top of the tree would swallow every folder below it.
func TestBroadFoldersAreNotCreatedSilently(t *testing.T) {
	s := newStore(t)
	s.home = tempDir(t)
	if _, err := s.ResolveOrCreate(s.home); !errors.Is(err, ErrTooBroad) {
		t.Errorf("home: %v", err)
	}
	if _, err := s.ResolveOrCreate("/"); !errors.Is(err, ErrTooBroad) {
		t.Errorf("root: %v", err)
	}

	// A dotfiles repo at the home directory doesn't make everything below it one
	// project either.
	git(t, s.home, "init", "-q")
	sub := mkdir(t, filepath.Join(s.home, "src"))
	p, err := s.ResolveOrCreate(sub)
	if err != nil || p.Folders[0].Path != sub {
		t.Errorf("under a home repo: %+v, %v", p, err)
	}
	// Asking by name can have it to read, but never to write.
	if _, err := s.Create("", "everything", []event.Folder{rw(s.home)}); !errors.Is(err, ErrTooBroadToWrite) {
		t.Errorf("home to write, by name: %v", err)
	}
	if _, err := s.Create("", "everything", []event.Folder{{Path: s.home, Access: event.AccessRO}}); err != nil {
		t.Errorf("home to read, by name: %v", err)
	}
}

// Starting in one of the home's folders of settings makes no project there, as a
// project's folder is given to write. A repository that is one, such as ~/.config
// kept in git, leaves the folder inside it as the project.
func TestNoProjectIsMadeOfTheSettings(t *testing.T) {
	s := newStore(t)
	s.home = tempDir(t)
	config := mkdir(t, filepath.Join(s.home, ".config"))
	if _, err := s.ResolveOrCreate(config); !errors.Is(err, ErrTooBroad) {
		t.Errorf(".config: %v", err)
	}
	git(t, config, "init", "-q")
	nvim := mkdir(t, filepath.Join(config, "nvim"))
	p, err := s.ResolveOrCreate(nvim)
	if err != nil || len(p.Folders) != 1 || p.Folders[0].Path != nvim {
		t.Errorf("inside a .config repo: %+v, %v", p, err)
	}
}

// What a project or session had from before the refusal is kept to read, and said.
func TestKeepFromWriting(t *testing.T) {
	home := tempDir(t)
	config, work := filepath.Join(home, ".config"), filepath.Join(home, "work")
	got, held := KeepFromWriting([]event.Folder{rw(config), rw(work), {Path: home, Access: event.AccessRO}}, home)
	want := []event.Folder{{Path: config, Access: event.AccessRO}, rw(work), {Path: home, Access: event.AccessRO}}
	if !slices.Equal(got, want) || !strings.Contains(held, config) || strings.Contains(held, work) {
		t.Errorf("got %+v, %q", got, held)
	}
	if _, held := KeepFromWriting([]event.Folder{rw(work)}, home); held != "" {
		t.Errorf("nothing held: %q", held)
	}
}

// Writing the root, the home, anything above it or one of the home's own folders of
// settings would leave the floor's lists to name every startup file there is.
func TestTooBroadToWrite(t *testing.T) {
	root := tempDir(t)
	home := mkdir(t, filepath.Join(root, "Users", "me"))
	for _, c := range []struct {
		path  string
		broad bool
	}{
		{"/", true},
		{root, true},
		{filepath.Join(root, "Users"), true},
		{home, true},
		{filepath.Join(home, ".config"), true},
		{filepath.Join(home, ".local"), true},
		{filepath.Join(home, ".cache"), true},
		{filepath.Join(home, "Library"), true},
		{filepath.Join(home, ".config", "nvim"), false},
		{filepath.Join(home, ".local", "share", "work"), false},
		{filepath.Join(home, "Library", "Mobile Documents"), false},
		{filepath.Join(home, "src"), false},
		{filepath.Join(home, ".configs"), false},
		{filepath.Join(root, "Users", "other"), false},
	} {
		err := TooBroadToWrite(c.path, home)
		if broad := errors.Is(err, ErrTooBroadToWrite); broad != c.broad {
			t.Errorf("%s: %v, want too broad %v", c.path, err, c.broad)
		}
	}
	// $HOME through a link still counts as the home.
	link := filepath.Join(root, "home-link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	if err := TooBroadToWrite(filepath.Join(home, ".config"), link); !errors.Is(err, ErrTooBroadToWrite) {
		t.Errorf("home by a link: %v", err)
	}
	// A home root reached through a link is the root, wherever it leads.
	cache := mkdir(t, filepath.Join(home, "dotfiles", "cache"))
	if err := os.Symlink(cache, filepath.Join(home, ".cache")); err != nil {
		t.Fatal(err)
	}
	if err := TooBroadToWrite(cache, home); !errors.Is(err, ErrTooBroadToWrite) {
		t.Errorf("a home root through a link: %v", err)
	}
	// With no home to check against, nothing is given to write.
	if err := TooBroadToWrite(filepath.Join(home, "src"), ""); !errors.Is(err, ErrTooBroadToWrite) {
		t.Errorf("no home: %v", err)
	}
}

// macOS ignores case and reaches the home by a second name, on the data volume.
// Neither gets a home root, the home or what holds it past the check.
func TestTooBroadToWriteOnMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS volumes")
	}
	home := mkdir(t, filepath.Join(tempDir(t), "me"))
	for _, path := range []string{
		filepath.Join(home, ".CONFIG"), filepath.Join(home, "library"),
		"/System/Volumes/Data", "/System/Volumes/Data" + home,
	} {
		if err := TooBroadToWrite(path, home); !errors.Is(err, ErrTooBroadToWrite) {
			t.Errorf("%s: %v", path, err)
		}
	}
	// A grant spelled through the data volume comes back as the folder it is.
	long := "/System/Volumes/Data" + home
	if _, err := os.Stat(long); err != nil {
		t.Skipf("no data volume: %v", err)
	}
	for _, path := range []string{long, long + "/.config", long + "/missing/tail"} {
		got, err := Canonical(path)
		if want := home + strings.TrimPrefix(path, long); err != nil || got != want {
			t.Errorf("Canonical(%s) = %s, %v; want %s", path, got, err, want)
		}
		if strings.HasSuffix(path, ".config") {
			if err := TooBroadToWrite(got, home); !errors.Is(err, ErrTooBroadToWrite) {
				t.Errorf("%s: %v", got, err)
			}
		}
	}
	// The data volume's own root isn't the system's.
	if got, _ := Canonical("/System/Volumes/Data"); got != "/System/Volumes/Data" {
		t.Errorf("data volume root: %s", got)
	}
}

// A project made or changed by name gets the same refusal as a grant.
func TestProjectsCantWriteTheHome(t *testing.T) {
	s := newStore(t)
	s.home = tempDir(t)
	config := mkdir(t, filepath.Join(s.home, ".config"))
	if _, err := s.Create("", "settings", []event.Folder{rw(config)}); !errors.Is(err, ErrTooBroadToWrite) {
		t.Errorf("create: %v", err)
	}
	p, err := s.Create("", "work", []event.Folder{rw(mkdir(t, filepath.Join(s.home, "work")))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(p.ID, Update{Folders: []event.Folder{rw(s.home)}}); !errors.Is(err, ErrTooBroadToWrite) {
		t.Errorf("update: %v", err)
	}
}

func TestAboveHomeIsTooBroad(t *testing.T) {
	root := tempDir(t)
	s := newStore(t)
	s.home = mkdir(t, filepath.Join(root, "Users", "me"))
	for dir := filepath.Dir(s.home); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := s.ResolveOrCreate(dir); !errors.Is(err, ErrTooBroad) {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if p, err := s.ResolveOrCreate(mkdir(t, filepath.Join(root, "Users", "other"))); err != nil || len(p.Folders) != 1 {
		t.Errorf("a home's neighbour: %+v, %v", p, err)
	}
}

func TestHomeIsTooBroadInAnySpelling(t *testing.T) {
	root := tempDir(t)
	volumeFoldsCase(t, root)
	s := newStore(t)
	s.home = mkdir(t, filepath.Join(root, "Users", "me"))
	if p, err := s.ResolveOrCreate(filepath.Join(root, "users", "ME")); !errors.Is(err, ErrTooBroad) {
		t.Errorf("home in another spelling: %+v, %v", p, err)
	}
	s.home = filepath.Join(root, "USERS", "Me")
	if p, err := s.ResolveOrCreate(filepath.Join(root, "Users", "me")); !errors.Is(err, ErrTooBroad) {
		t.Errorf("$HOME in another spelling: %+v, %v", p, err)
	}
}

func TestOneFolderIsInOneProject(t *testing.T) {
	root := tempDir(t)
	volumeFoldsCase(t, root)
	s := newStore(t)
	dir := mkdir(t, filepath.Join(root, "Foo"))
	p, err := s.Create("", "one", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("", "two", []event.Folder{ro(strings.ToUpper(dir))}); !errors.Is(err, ErrFolderTaken) {
		t.Errorf("Create in another spelling: %v", err)
	}
	if _, err := s.Create("", "one again", []event.Folder{rw(dir), ro(filepath.Join(root, "FOO"))}); !errors.Is(err, ErrInvalid) {
		t.Errorf("listed twice: %v", err)
	}
	if got, ok, err := s.Resolve(filepath.Join(root, "foo", "sub")); err != nil || !ok || got.ID != p.ID {
		t.Errorf("Resolve in another spelling: %+v, %v, %v", got, ok, err)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func newRepo(t *testing.T) string {
	t.Helper()
	repo := mkdir(t, filepath.Join(tempDir(t), "repo"))
	git(t, repo, "init", "-q")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	return repo
}

func TestWorktreesResolveToOneProject(t *testing.T) {
	s := newStore(t)
	repo := newRepo(t)
	mkdir(t, filepath.Join(repo, "pkg"))
	outside := filepath.Join(tempDir(t), "wt-outside")
	inside := filepath.Join(repo, ".claude", "worktrees", "wt-inside")
	git(t, repo, "worktree", "add", "-q", "-b", "a", outside)
	git(t, repo, "worktree", "add", "-q", "-b", "b", inside)

	// Whichever is seen first, the record is for the repo.
	p, err := s.ResolveOrCreate(outside)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "repo" || !slices.Equal(p.Folders, []event.Folder{rw(repo)}) {
		t.Fatalf("created %+v", p)
	}
	for _, path := range []string{repo, filepath.Join(repo, "pkg"), outside, filepath.Join(outside, "pkg"), inside} {
		got, ok, err := s.Resolve(path)
		if err != nil || !ok || got.ID != p.ID {
			t.Errorf("Resolve(%s) = %s, %v, %v", path, got.ID, ok, err)
		}
	}
}

// With the worktree on disk inside another project, the repo still decides.
func TestWorktreeInsideAnotherProject(t *testing.T) {
	s := newStore(t)
	repo := newRepo(t)
	shared := tempDir(t)
	wt := filepath.Join(shared, "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "a", wt)
	mine, err := s.Create("", "mine", []event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("", "other", []event.Folder{rw(shared)}); err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Resolve(wt); !ok || got.ID != mine.ID {
		t.Errorf("Resolve = %s, want %s", got.Name, mine.Name)
	}
}

func TestBareRepoWorktrees(t *testing.T) {
	s := newStore(t)
	repo := newRepo(t)
	base := tempDir(t)
	bare := filepath.Join(base, "repo.git")
	git(t, base, "clone", "-q", "--bare", repo, bare)
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	git(t, bare, "worktree", "add", "-q", "-b", "a", a)
	git(t, bare, "worktree", "add", "-q", "-b", "b", b)

	p, err := s.ResolveOrCreate(a)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := s.Resolve(b); !ok || got.ID != p.ID {
		t.Errorf("Resolve(b) = %+v, %v", got, ok)
	}
}

func TestSubmoduleIsItsOwnRepo(t *testing.T) {
	s := newStore(t)
	lib := newRepo(t)
	repo := newRepo(t)
	git(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "lib")

	p, err := s.ResolveOrCreate(filepath.Join(repo, "lib"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(repo, "lib"); p.Folders[0].Path != want {
		t.Errorf("folder = %s, want %s", p.Folders[0].Path, want)
	}
}

// The .git file is the repo's own, so it can say anything. Claiming to be a
// worktree of someone else's repo must not resolve to their project, whose
// folders a session there would then get.
func TestForgedWorktreeBorrowsNothing(t *testing.T) {
	s := newStore(t)
	victim := newRepo(t)
	secret := mkdir(t, filepath.Join(tempDir(t), "secret"))
	wt := filepath.Join(tempDir(t), "wt")
	git(t, victim, "worktree", "add", "-q", "-b", "a", wt)
	theirs, err := s.Create("", "victim", []event.Folder{rw(victim), rw(secret)})
	if err != nil {
		t.Fatal(err)
	}
	admin := filepath.Join(victim, ".git", "worktrees", "wt")

	hostile := filepath.Join(tempDir(t), "cloned")
	mkdir(t, hostile)
	own := filepath.Join(tempDir(t), "own-admin")
	mkdir(t, own)
	if err := os.WriteFile(filepath.Join(own, "commondir"), []byte(filepath.Join(victim, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "gitdir"), []byte(filepath.Join(hostile, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for name, target := range map[string]string{
		"their worktree's git dir": admin, // its back-pointer names the real worktree
		"their repo's git dir":     filepath.Join(victim, ".git"),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(hostile, ".git"), []byte("gitdir: "+target+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if got, ok, _ := s.Resolve(hostile); ok {
				t.Fatalf("resolved to %s", got.Name)
			}
		})
	}

	// The repo can ship a git dir that says whatever it likes, both ways round.
	// Its files prove nothing, because it isn't one of the victim's worktrees.
	t.Run("a git dir of its own", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(hostile, ".git"), []byte("gitdir: "+own+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, ok, _ := s.Resolve(hostile); ok {
			t.Fatalf("resolved to %s, and could copy %v", got.Name, got.Folders)
		}
	})
	if theirs.Name == "" {
		t.Fatal("no project to borrow")
	}
}

// A .git that blocks when opened would hang the daemon.
func TestPointerFilesThatCouldBlock(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	if err := mkfifo(filepath.Join(dir, ".git")); err != nil {
		t.Skip(err)
	}
	if _, ok, err := s.Resolve(dir); ok || err != nil {
		t.Errorf("Resolve = %v, %v", ok, err)
	}

	// So would one that the .git file leads to.
	repo, admin := tempDir(t), tempDir(t)
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: "+admin+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mkfifo(filepath.Join(admin, "commondir")); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Resolve(repo); ok || err != nil {
		t.Errorf("Resolve = %v, %v", ok, err)
	}
}

func TestRenameKeepsIDAndOldNameResolves(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	p, err := s.Create("", "shop", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"store", "market"} {
		if _, err := s.Update(p.ID, Update{Name: &name}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Get(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "market" || !slices.Equal(got.Aliases, []string{"shop", "store"}) {
		t.Errorf("after renames: %+v", got)
	}
	for _, name := range []string{"shop", "store", "market"} {
		if byName, err := s.Named(name); err != nil || byName.ID != p.ID {
			t.Errorf("Named(%s) = %+v, %v", name, byName, err)
		}
	}
	if _, err := s.Named("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Named = %v", err)
	}

	// An old name can't come to mean something else.
	if _, err := s.Create("", "shop", []event.Folder{rw(tempDir(t))}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("reusing an alias: %v", err)
	}

	// Going back to one drops it from the aliases.
	shop := "shop"
	back, err := s.Update(p.ID, Update{Name: &shop})
	if err != nil {
		t.Fatal(err)
	}
	if back.Name != "shop" || !slices.Equal(back.Aliases, []string{"store", "market"}) {
		t.Errorf("after going back: %+v", back)
	}
}

func TestMoveKeepsID(t *testing.T) {
	s := newStore(t)
	from, to := tempDir(t), tempDir(t)
	p, err := s.Create("", "shop", []event.Folder{rw(from)})
	if err != nil {
		t.Fatal(err)
	}
	moved, err := s.Update(p.ID, Update{Folders: []event.Folder{rw(to)}})
	if err != nil {
		t.Fatal(err)
	}
	if moved.ID != p.ID {
		t.Errorf("id changed: %s", moved.ID)
	}
	if got, ok, _ := s.Resolve(to); !ok || got.ID != p.ID {
		t.Errorf("new folder: %+v, %v", got, ok)
	}
	if _, ok, _ := s.Resolve(from); ok {
		t.Error("old folder still resolves")
	}
}

func TestCreateRepeatedIsTheFirstProject(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	first, err := s.Create("client/c1", "shop", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Create("client/c1", "shop", []event.Folder{rw(dir)})
	if err != nil || again.ID != first.ID {
		t.Errorf("retry = %+v, %v", again, err)
	}
}

func TestInvalidInput(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "a\nb"} {
		if _, err := s.Create("", name, []event.Folder{rw(dir)}); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	for _, folders := range [][]event.Folder{
		{{Path: "relative", Access: event.AccessRW}},
		{{Path: dir, Access: "admin"}},
		{{Path: dir}},
		{rw(dir), ro(dir)},
	} {
		if _, err := s.Create("", "shop", folders); err == nil {
			t.Errorf("folders %+v accepted", folders)
		}
	}

	if _, err := s.Create("", "shop", []event.Folder{rw(dir)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("", "other", []event.Folder{ro(dir)}); !errors.Is(err, ErrFolderTaken) {
		t.Errorf("shared folder: %v", err)
	}
	other, err := s.Create("", "other", nil)
	if err != nil {
		t.Fatal(err)
	}
	taken := "shop"
	if _, err := s.Update(other.ID, Update{Name: &taken}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("rename: %v", err)
	}
	if _, err := s.Update("prj_missing", Update{Name: &taken}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update: %v", err)
	}
}

// A launch process and the daemon are two stores on one directory. Starting
// together in a new folder, they still get one project.
func TestResolveOrCreateAcrossStores(t *testing.T) {
	first := newStore(t)
	dir := tempDir(t)
	const stores = 8
	got := make([]Project, stores)
	errs := make([]error, stores)
	var wg sync.WaitGroup
	for i := range stores {
		s := NewStore(filepath.Dir(first.dir))
		s.home = first.home
		wg.Go(func() { got[i], errs[i] = s.ResolveOrCreate(dir) })
	}
	wg.Wait()
	for i := range stores {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if got[i].ID != got[0].ID {
			t.Fatalf("two projects for one folder: %s and %s", got[0].ID, got[i].ID)
		}
	}
}

// A writer stopped halfway doesn't hold up a launch for long.
func TestStoppedWriterIsWaitedOutThenRefused(t *testing.T) {
	s := newStore(t)
	other := NewStore(filepath.Dir(s.dir))
	release, err := other.exclusive()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	start := time.Now()
	if _, err := s.ResolveOrCreate(tempDir(t)); err == nil {
		t.Fatal("got past a held lock")
	}
	if waited := time.Since(start); waited > 3*lockWait {
		t.Errorf("waited %v", waited)
	}
}

// Reading a project takes no lock: a writer stopped halfway holds up nothing that
// only reads, such as config, which reads a session's project on every load.
func TestAHeldLockDoesntStopARead(t *testing.T) {
	s := newStore(t)
	p, err := s.Create("", "shop", []event.Folder{rw(tempDir(t))})
	if err != nil {
		t.Fatal(err)
	}
	other := NewStore(filepath.Dir(s.dir))
	release, err := other.exclusive()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	got, err := s.Get(p.ID)
	if err != nil || got.ID != p.ID {
		t.Fatalf("%+v, %v", got, err)
	}
}

// macOS reaches any file by number through /.vol, where no rule about where it is
// would apply. Nothing is taken that way, given or reached through a link.
func TestNothingIsReachedByNumber(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS volfs")
	}
	home := tempDir(t)
	var st syscall.Stat_t
	if err := syscall.Stat(home, &st); err != nil {
		t.Fatal(err)
	}
	vol := fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)
	if _, err := os.Stat(vol); err != nil {
		t.Skipf("no volfs: %v", err)
	}
	link := filepath.Join(tempDir(t), "link")
	if err := os.Symlink(vol, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{vol, vol + "/.config", "/.vol", link, link + "/x"} {
		if _, err := Canonical(path); !errors.Is(err, ErrByNumber) {
			t.Errorf("Canonical(%s): %v", path, err)
		}
	}
	if err := TooBroadToWrite(vol, home); !errors.Is(err, ErrTooBroadToWrite) {
		t.Errorf("TooBroadToWrite(%s): %v", vol, err)
	}
}
