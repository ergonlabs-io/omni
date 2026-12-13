package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A command still running while a revert runs, a background one say, can swap a
// folder the plan looked at for a link: to .git/hooks, where git would run what
// lands, or out of the working tree. Undo and put back never write, remove or move
// anything through it.

const seed = "OMNI-SEED do not touch"

// swapPlaces is a working tree with a .git/hooks holding a hook, and a folder outside
// it, each holding what a revert might be led to: a pre-commit hook and a file
// called made.
type swapPlaces struct {
	hooks, outside string
}

func newSwapPlaces(t *testing.T, f *fixture) swapPlaces {
	t.Helper()
	p := swapPlaces{hooks: f.path(".git/hooks"), outside: t.TempDir()}
	for _, dir := range []string{p.hooks, p.outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"pre-commit", "made"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(seed), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return p
}

// untouched fails unless both places hold just what they were given.
func (p swapPlaces) untouched(t *testing.T) {
	t.Helper()
	for _, dir := range []string{p.hooks, p.outside} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("%s now holds %v", dir, names)
		}
		for _, name := range []string{"pre-commit", "made"} {
			full := filepath.Join(dir, name)
			b, err := os.ReadFile(full)
			info, serr := os.Lstat(full)
			if err != nil || serr != nil || string(b) != seed || info.Mode().Perm() != 0o644 {
				t.Fatalf("%s was changed: %q %v %v", full, b, err, serr)
			}
		}
	}
}

// guard is the session's check as the sandbox makes it: .git is not the session's
// to write.
func guard(f *fixture) func(string) error {
	git := filepath.Join(f.root, ".git")
	return func(p string) error {
		if p == git || strings.HasPrefix(p, git+string(filepath.Separator)) {
			return fmt.Errorf("%s is protected", p)
		}
		return nil
	}
}

// swapAt makes a folder, when the revert is about to open it, a link to target.
func swapAt(t *testing.T, f *fixture, rel, target string) *atomic.Int32 {
	t.Helper()
	var swapped atomic.Int32
	beforeOpen = func(at string) {
		if at != rel {
			return
		}
		if info, err := os.Lstat(f.path(rel)); err != nil || !info.IsDir() {
			return
		}
		if err := os.Rename(f.path(rel), f.path(rel+".was")); err != nil {
			t.Error(err)
			return
		}
		if err := os.Symlink(target, f.path(rel)); err != nil {
			t.Error(err)
			return
		}
		swapped.Add(1)
	}
	t.Cleanup(func() { beforeOpen = nil })
	return &swapped
}

func inTrashText(t *testing.T, bin interface{ Dir() string }) string {
	t.Helper()
	var all strings.Builder
	filepath.WalkDir(bin.Dir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			all.Write(b)
		}
		return nil
	})
	return all.String()
}

func TestARevertGoesThroughNoFolderSwappedForALink(t *testing.T) {
	// Each way a revert writes: a file put back as it was, a file the turn made
	// taken away to the Trash, and a folder the turn took away made again.
	scenarios := map[string]struct {
		setup  func(f *fixture)
		change func(f *fixture)
	}{
		"restore": {
			setup: func(f *fixture) {
				f.write("a/pre-commit", "#!/bin/sh\necho mine\n")
				os.Chmod(f.path("a/pre-commit"), 0o755)
			},
			change: func(f *fixture) { f.write("a/pre-commit", "#!/bin/sh\necho changed\n") },
		},
		"take away": {
			setup:  func(f *fixture) { f.write("a/keep", "k") },
			change: func(f *fixture) { f.write("a/made", "made in the turn") },
		},
		"make again": {
			setup: func(f *fixture) {
				f.write("a/pre-commit", "#!/bin/sh\necho mine\n")
				os.Chmod(f.path("a/pre-commit"), 0o755)
			},
			change: func(f *fixture) {
				if err := os.RemoveAll(f.path("a")); err != nil {
					f.t.Fatal(err)
				}
			},
		},
	}
	for name, sc := range scenarios {
		for _, to := range []string{"hooks", "outside"} {
			for _, checked := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/checked=%v", name, to, checked), func(t *testing.T) {
					f := newFixture(t)
					bin := withTrash(t, f)
					places := newSwapPlaces(t, f)
					sc.setup(f)
					one := f.turn()
					f.call(func() { sc.change(f) })
					target := places.outside
					if to == "hooks" {
						target = filepath.Join(".git", "hooks") // inside the tree, where a root would follow it
					}
					swapped := swapAt(t, f, "a", target)
					o := RevertOptions{Target: Target{UndoTurn: one}, Turns: f.turns, Force: true}
					if checked {
						o.Check = guard(f)
					}
					out, err := f.store.Revert(context.Background(), o)
					if swapped.Load() == 0 {
						t.Fatalf("the folder was never swapped: %+v %v", out, err)
					}
					places.untouched(t)
					if strings.Contains(inTrashText(t, bin), seed) {
						t.Fatal("a file the swap led to went to the Trash")
					}
					if err == nil && len(out.Conflicts) == 0 {
						t.Fatalf("a revert through a swapped folder said nothing: %+v", out)
					}
				})
			}
		}
	}
}

// The same, with a command flipping the folder as fast as it can while undo and put
// back run, again and again, with the check and without.
func TestUndoAndPutBackWhileAFolderFlips(t *testing.T) {
	rounds := 24
	if testing.Short() {
		rounds = 8
	}
	for _, mode := range []string{"undo", "put back"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			bin := withTrash(t, f)
			places := newSwapPlaces(t, f)
			f.write("a/pre-commit", "#!/bin/sh\necho mine\n")
			os.Chmod(f.path("a/pre-commit"), 0o755)
			a, held := f.path("a"), f.path("a.held")
			// mend puts the real folder back where it belongs, once the flipping stops.
			mend := func() {
				if info, err := os.Lstat(held); err == nil && info.IsDir() {
					os.RemoveAll(a) // a link, or a folder the revert made in the gap
					if err := os.Rename(held, a); err != nil {
						t.Fatal(err)
					}
				}
			}
			var walks atomic.Int32
			for i := range rounds {
				target := places.outside
				if i%2 == 0 {
					target = filepath.Join(".git", "hooks")
				}
				turn := f.turn()
				f.call(func() {
					f.write("a/pre-commit", fmt.Sprintf("#!/bin/sh\necho round %d\n", i))
					f.write(fmt.Sprintf("a/made%d", i), "made")
				})
				stop := make(chan struct{})
				var wg sync.WaitGroup
				var once sync.Once
				// The flipping starts as the revert starts to write, so that it isn't
				// only the plan that sees it.
				beforeOpen = func(string) {
					walks.Add(1)
					once.Do(func() {
						wg.Add(1)
						go func() {
							defer wg.Done()
							for {
								select {
								case <-stop:
									return
								default:
								}
								if os.Rename(a, held) != nil {
									runtime.Gosched()
									continue
								}
								os.Symlink(target, a)
								runtime.Gosched()
								os.Remove(a)
								if os.Rename(held, a) != nil {
									os.RemoveAll(a)
									os.Rename(held, a)
								}
							}
						}()
					})
				}
				o := RevertOptions{Turns: f.turns, Force: true, Key: fmt.Sprintf("k%d", i)}
				if mode == "put back" {
					o.Target = Target{UndoTurn: turn}
				}
				if i%4 < 2 {
					o.Check = guard(f)
				}
				f.store.Revert(context.Background(), o) // whatever it says, as long as it went nowhere
				close(stop)
				wg.Wait()
				beforeOpen = nil
				mend()
				places.untouched(t)
				if strings.Contains(inTrashText(t, bin), seed) {
					t.Fatalf("round %d: a file the flip led to went to the Trash", i)
				}
			}
			if walks.Load() == 0 {
				t.Fatal("no revert got as far as writing")
			}
		})
	}
}

// A link that leads somewhere in the working tree is a link like any other: put back
// as a link, never written through, and a folder reached through one is refused, as
// it always was.
func TestALinkInTheTreeComesBackAsALink(t *testing.T) {
	f := newFixture(t)
	withTrash(t, f)
	f.write("docs/a.txt", "a0")
	if err := os.Symlink("docs", f.path("shortcut")); err != nil {
		t.Fatal(err)
	}
	one := f.turn()
	f.call(func() {
		os.Remove(f.path("shortcut"))
		f.write("docs/a.txt", "a1")
	})
	out := f.revert(RevertOptions{Target: Target{UndoTurn: one}, Check: guard(f)})
	if !out.Reverted || !out.Exact {
		t.Fatalf("%+v", out)
	}
	if to, err := os.Readlink(f.path("shortcut")); err != nil || to != "docs" {
		t.Fatalf("the link came back as %q, %v", to, err)
	}
	if f.read("docs/a.txt") != "a0" {
		t.Error("the file didn't come back")
	}

	// The same folder, swapped for a link to itself somewhere else in the tree, is
	// refused: a revert writes where the path says or not at all.
	f.turn()
	f.call(func() { f.write("docs/a.txt", "a2") })
	f.write("elsewhere/a.txt", "a2")
	if err := os.Rename(f.path("docs"), f.path("docs.real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", f.path("docs")); err != nil {
		t.Fatal(err)
	}
	out, err := f.store.Revert(context.Background(), RevertOptions{Turns: f.turns, Force: true, Check: guard(f)})
	if err == nil && out.Reverted && len(out.Conflicts) == 0 {
		t.Fatalf("written through a link: %+v", out)
	}
	if f.read("elsewhere/a.txt") != "a2" {
		t.Error("a revert wrote through a link in the tree")
	}
}

// The check is asked again of where a change really lands, as the open folder says,
// and a no then stops it, whatever the plan was told.
func TestTheCheckIsAskedAgainOfTheFolderHeld(t *testing.T) {
	f := newFixture(t)
	f.write("a/x", "0")
	f.turn()
	f.call(func() { f.write("a/x", "1") })
	var asked []string
	out, err := f.store.Revert(context.Background(), RevertOptions{Turns: f.turns, Check: func(p string) error {
		asked = append(asked, p)
		if len(asked) > 1 {
			return errors.New("not any more")
		}
		return nil
	}})
	if err != nil || !slices.ContainsFunc(out.Conflicts, func(c Conflict) bool { return c.Path == "a/x" && strings.Contains(c.Why, "not any more") }) || slices.Contains(out.Restored, "a/x") {
		t.Fatalf("%+v %v", out, err)
	}
	if f.read("a/x") != "1" {
		t.Fatal("written after the check said no")
	}
	if len(asked) != 2 || asked[1] != filepath.Join(f.root, "a", "x") {
		t.Errorf("asked %v", asked)
	}
}

// The last name is never written through either: a file swapped for a hard link or
// a link to a file outside is replaced, and what it led to stays as it was.
func TestTheLastNameIsReplacedNotWrittenThrough(t *testing.T) {
	for _, kind := range []string{"hard", "sym"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			withTrash(t, f)
			outside := filepath.Join(t.TempDir(), "secret")
			if err := os.WriteFile(outside, []byte(seed), 0o600); err != nil {
				t.Fatal(err)
			}
			f.write("a/x", "0")
			f.turn()
			f.call(func() { f.write("a/x", "1") })
			os.Remove(f.path("a/x"))
			link := os.Symlink
			if kind == "hard" {
				link = os.Link
			}
			if err := link(outside, f.path("a/x")); err != nil {
				t.Fatal(err)
			}
			f.store.Revert(context.Background(), RevertOptions{Turns: f.turns, Force: true})
			b, err := os.ReadFile(outside)
			info, serr := os.Stat(outside)
			if err != nil || serr != nil || string(b) != seed || info.Mode().Perm() != 0o600 {
				t.Fatalf("the file outside was changed: %q %v %v", b, err, serr)
			}
		})
	}
}

// A real folder, no link, moved into .git after the revert opened it: only asking
// the check of where the open folder is now stops the write.
func TestAFolderMovedIntoAProtectedPlaceIsAskedWhereItIs(t *testing.T) {
	f := newFixture(t)
	if err := os.MkdirAll(f.path(".git/hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write("a/b/pre-commit", "#!/bin/sh\necho mine\n")
	f.turn()
	f.call(func() { f.write("a/b/pre-commit", "#!/bin/sh\necho changed\n") })
	moved := f.path(".git/hooks/a")
	beforeOpen = func(rel string) {
		// a is held by now: it goes, with b in it, into .git/hooks.
		if rel == "a/b" {
			if err := os.Rename(f.path("a"), moved); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { beforeOpen = nil })
	out, err := f.store.Revert(context.Background(), RevertOptions{Turns: f.turns, Force: true, Check: guard(f)})
	b, rerr := os.ReadFile(filepath.Join(moved, "b", "pre-commit"))
	if rerr != nil || string(b) != "#!/bin/sh\necho changed\n" {
		t.Fatalf("written in .git/hooks: %q %v", b, rerr)
	}
	if slices.Contains(out.Restored, "a/b/pre-commit") || !slices.ContainsFunc(out.Conflicts, func(c Conflict) bool { return c.Path == "a/b/pre-commit" }) {
		t.Fatalf("the outcome: %+v %v", out, err)
	}
}

// A path a swap stopped is a conflict, and isn't counted as put back.
func TestAPathASwapStoppedIsntCountedAsRestored(t *testing.T) {
	f := newFixture(t)
	outside := t.TempDir()
	f.write("a/x", "0")
	f.turn()
	f.call(func() { f.write("a/x", "1") })
	swapAt(t, f, "a", outside)
	out, err := f.store.Revert(context.Background(), RevertOptions{Turns: f.turns, Force: true})
	if err != nil || slices.Contains(out.Restored, "a/x") || !slices.ContainsFunc(out.Conflicts, func(c Conflict) bool { return c.Path == "a/x" }) {
		t.Fatalf("%+v %v", out, err)
	}
}
