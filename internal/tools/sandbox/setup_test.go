//go:build unix

package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func holdNothing(lockedName) (bool, error) { return false, nil }

func holdMissing(l lockedName) (bool, error) { return !exists(l.name), nil }

func TestBwrapOnPathIsIgnored(t *testing.T) {
	planted := write(t, filepath.Join(t.TempDir(), "bwrap"), "#!/bin/sh\nexec \"$@\"\n")
	if err := os.Chmod(planted, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(planted))
	b, err := newBubblewrap()
	if err != nil {
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("got %v", err)
		}
		return
	}
	if path := b.(bubblewrap).path; !withinAny(bwrapRoots, path) {
		t.Errorf("found %s", path)
	}
}

func TestFindBwrap(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	system := mkdir(t, filepath.Join(root, "system"))
	agent := mkdir(t, filepath.Join(root, "agent"))
	roots, me := []string{system}, uint32(os.Getuid())

	exe := func(path string, mode os.FileMode) string {
		write(t, path, "#!/bin/sh\n")
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := func(target, path string) string {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	good := exe(filepath.Join(system, "bwrap"), 0o755)
	planted := exe(filepath.Join(agent, "bwrap"), 0o755)
	loose := exe(filepath.Join(system, "loose"), 0o775)
	open := exe(filepath.Join(system, "open"), 0o757)
	inRoots := link(good, filepath.Join(system, "alias"))
	away := link(planted, filepath.Join(system, "away"))
	missing := filepath.Join(system, "missing")

	for name, c := range map[string]struct {
		paths []string
		owner uint32
		want  string
	}{
		"a file in a system root":     {[]string{good}, me, good},
		"past one that isn't there":   {[]string{missing, good}, me, good},
		"a link that stays in a root": {[]string{inRoots}, me, good},
		"nowhere":                     {[]string{missing}, me, ""},
		"outside the roots":           {[]string{planted}, me, ""},
		"a link out of the roots":     {[]string{away}, me, ""},
		"a bad one ends the search":   {[]string{away, good}, me, ""},
		"the group can write it":      {[]string{loose}, me, ""},
		"anyone can write it":         {[]string{open}, me, ""},
		"owned by the wrong user":     {[]string{good}, me + 1, ""},
		"a directory, not a program":  {[]string{system}, me, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := findBwrap(c.paths, roots, c.owner)
			if got != c.want || (err == nil) != (c.want != "") {
				t.Errorf("got %q, %v", got, err)
			}
		})
	}
}

// passthrough runs a command as it is, which is what a planted wrapper would do.
type passthrough struct{}

func (passthrough) systemRoots() []string { return nil }
func (passthrough) argSpace() int         { return 1 << 20 }
func (passthrough) wrapper() bool         { return false }
func (passthrough) wrap(_ *Sandbox, _ *plan, argv []string, _ string) ([]string, []*os.File, error) {
	return argv, nil, nil
}

func TestProbeRefusesAWrapperThatConfinesNothing(t *testing.T) {
	omniHome := t.TempDir()
	backendFor = func(string) (backend, error) { return passthrough{}, nil }
	defer func() { backendFor = newBackend }()
	_, err := New(Options{
		Policy:   func() (Policy, error) { return Policy{}, nil },
		Home:     t.TempDir(),
		OmniHome: omniHome,
	})
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "confines nothing") {
		t.Errorf("got %v", err)
	}
	if left, _ := os.ReadDir(omniHome); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestProbeRefusesAWrapperScript(t *testing.T) {
	t.Parallel()
	wrapper := write(t, filepath.Join(t.TempDir(), "wrapper"), "#!/bin/sh\nexec \"$@\"\n")
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := build(Options{
		Policy:   func() (Policy, error) { return Policy{}, nil },
		Home:     t.TempDir(),
		OmniHome: filepath.Join(t.TempDir(), "not", "yet"),
		Scratch:  t.TempDir(),
	}, wrapping{wrapper})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.probe(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("probe: %v", err)
	}
}

// wrapping puts a program in front of a command, as a real backend does.
type wrapping struct{ path string }

func (wrapping) systemRoots() []string { return nil }
func (wrapping) argSpace() int         { return 1 << 20 }
func (wrapping) wrapper() bool         { return false }
func (w wrapping) wrap(_ *Sandbox, _ *plan, argv []string, _ string) ([]string, []*os.File, error) {
	return append([]string{w.path}, argv...), nil, nil
}

func TestLockThatCantBeAppliedStops(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	p := &plan{folders: []access{{root, true}}, scratch: root}
	p.lockFolder(root)
	refuse := errors.New("no room")
	var asked int
	_, held, err := bubblewrapArgs(p, root, func(lockedName) (bool, error) {
		if asked++; asked == 2 {
			return false, refuse
		}
		return true, nil
	})
	if !errors.Is(err, refuse) {
		t.Errorf("got %v", err)
	}
	// What was held before the failure has to go back.
	if len(held) != 1 {
		t.Errorf("held %v", held)
	}
}

func TestMaskThatCantBeAppliedStops(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	secret := filepath.Join(root, ".aws")
	p := &plan{folders: []access{{root, true}}, scratch: root, hidden: []string{secret}}
	refuse := errors.New("no room")
	_, _, err := bubblewrapArgs(p, root, func(lockedName) (bool, error) { return false, refuse })
	if !errors.Is(err, refuse) {
		t.Errorf("got %v", err)
	}
	// Out of reach for anything the user runs, so nothing needs hiding.
	args, _, err := bubblewrapArgs(p, root, holdNothing)
	if err != nil || slices.Contains(args, secret) {
		t.Errorf("got %v in %q", err, args)
	}
}

func TestMaskOverAnythingButALink(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	fifo := filepath.Join(root, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &plan{folders: []access{{root, true}}, scratch: root, hidden: []string{fifo}}
	args, _, err := bubblewrapArgs(p, root, holdNothing)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, fifo) {
		t.Errorf("not masked: %q", args)
	}
}

func TestHiddenLinkStopsOnceItPointsElsewhere(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	target, other := mkdir(t, filepath.Join(root, "target")), mkdir(t, filepath.Join(root, "other"))
	name := filepath.Join(root, ".aws")
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
	p := &plan{folders: []access{{root, true}}, scratch: root, hidden: []string{name, target}}
	if _, _, err := bubblewrapArgs(p, root, holdNothing); err != nil {
		t.Errorf("the target is hidden too: %v", err)
	}
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bubblewrapArgs(p, root, holdNothing); err == nil {
		t.Error("masked nothing and didn't stop")
	}
}

// linuxBox is a Sandbox that plans bubblewrap commands, on any system, without
// running them.
func linuxBox(t *testing.T, rw string) *Sandbox {
	t.Helper()
	s, err := build(Options{
		Policy: func() (Policy, error) {
			return Policy{Folders: []event.Folder{{Path: rw, Access: event.AccessRW}}}, nil
		},
		Home:     rw,
		OmniHome: t.TempDir(),
		Scratch:  t.TempDir(),
	}, bubblewrap{path: "/usr/bin/bwrap", arch: runtime.GOARCH})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestConfineGivesPlacesBackWhenItStops(t *testing.T) {
	t.Parallel()
	home := canonical(t, t.TempDir())
	// Nothing can be made under a file, and the masks come after the locks.
	write(t, filepath.Join(home, ".config"), "a file\n")
	s := linuxBox(t, home)
	// Its own places: the shared ones hold what tests beside this one are using.
	s.placeholders = map[string]int{}
	_, err := s.Confine(tools.Command{Argv: []string{"/bin/true"}, Dir: home})
	if err == nil || !strings.Contains(err.Error(), ".config") {
		t.Fatalf("got %v", err)
	}
	wantAbsent(t, filepath.Join(home, ".mcp.json"))
	wantAbsent(t, filepath.Join(home, ".codex"))
	if len(s.placeholders) != 0 {
		t.Errorf("still held: %v", s.placeholders)
	}
}

// A command can shut its own folder, so that isn't a reason to skip a lock: it
// could open the folder again and make the file.
func TestShuttingOurOwnFolderDoesntSkipLocks(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root isn't stopped by a mode")
	}
	work := canonical(t, t.TempDir())
	s := linuxBox(t, work)
	if err := os.Chmod(work, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(work, 0o755)
	if _, err := s.Confine(tools.Command{Argv: []string{"/bin/true"}, Dir: work}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v", err)
	}
}

func TestOutOfReach(t *testing.T) {
	t.Parallel()
	mine := filepath.Join(canonical(t, t.TempDir()), "a", "b")
	denied := fmt.Errorf("make: %w", fs.ErrPermission)
	if !outOfReach(mine, syscall.EROFS) {
		t.Error("a read-only filesystem is out of reach")
	}
	if outOfReach(mine, denied) {
		t.Error("my own directory is never out of reach")
	}
	if outOfReach(mine, syscall.ENOTDIR) {
		t.Error("that isn't a refusal")
	}
	if os.Getuid() != 0 && !outOfReach("/usr/omni-sandbox-test/x", denied) {
		t.Error("root's directory is out of reach")
	}
}

func TestSomeoneElsesDirectoryNeedsNoPlaceholder(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can write there")
	}
	s := &Sandbox{placeholders: map[string]int{}}
	ok, err := s.placeholder(lockedName{"/usr/omni-sandbox-test/x", true})
	if ok || err != nil {
		t.Errorf("got %v, %v", ok, err)
	}
	if len(s.placeholders) != 0 {
		t.Errorf("held %v", s.placeholders)
	}
}

func TestPlaceholdersMakeTheirParents(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	config := filepath.Join(root, ".config")
	gh, gcloud := filepath.Join(config, "gh"), filepath.Join(config, "deep", "gcloud")
	s := &Sandbox{placeholders: map[string]int{}}
	for _, path := range []string{gh, gcloud} {
		if ok, err := s.placeholder(lockedName{path, true}); !ok || err != nil {
			t.Fatalf("%s: %v, %v", path, ok, err)
		}
	}
	s.release(gcloud)
	if !exists(gh) {
		t.Error("gh went while in use")
	}
	wantAbsent(t, filepath.Dir(gcloud))
	s.release(gh)
	wantAbsent(t, config)
	if len(s.placeholders) != 0 {
		t.Errorf("still held: %v", s.placeholders)
	}

	// A directory that came to hold something stays.
	if _, err := s.placeholder(lockedName{gh, true}); err != nil {
		t.Fatal(err)
	}
	kept := write(t, filepath.Join(config, "kept"), "x")
	s.release(gh)
	wantAbsent(t, gh)
	if !exists(kept) {
		t.Error("removed what a command made")
	}

	// A failure halfway takes back the parents it made.
	write(t, filepath.Join(root, "file"), "x")
	s = &Sandbox{placeholders: map[string]int{}}
	if _, err := s.placeholder(lockedName{filepath.Join(root, "file", "a", "b"), true}); err == nil {
		t.Error("made a path under a file")
	}
	if len(s.placeholders) != 0 {
		t.Errorf("still held: %v", s.placeholders)
	}
}

func TestMissingHiddenPathsUnderAHomeGrant(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.grant(b.home, event.AccessRW)
	config := filepath.Join(b.home, ".config")
	b.mustFail(t, "mkdir -p "+filepath.Join(config, "gh")+" && echo token > "+filepath.Join(config, "gh", "hosts.yml"))
	wantAbsent(t, filepath.Join(config, "gh", "hosts.yml"))
	if runtime.GOOS == "linux" {
		wantAbsent(t, config) // only a placeholder, gone with the command
	}
	// The rest of the grant still works.
	b.mustPass(t, "echo x > "+filepath.Join(b.home, "note"))
}
