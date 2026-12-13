//go:build unix

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A command's network is what the plan it was confined by gives it, which is what
// taints a session: its grant, an escalation, or no sandbox of omni's at all.
func TestAConfinedCommandSaysWhetherItHasTheNetwork(t *testing.T) {
	t.Parallel()
	dir := canonical(t, t.TempDir())
	for name, c := range map[string]struct {
		granted, external bool
		esc               tools.Escalation
		want, proxied     bool
	}{
		"no grant":           {},
		"a network grant":    {granted: true, want: true, proxied: true},
		"escalated":          {esc: tools.EscalateNetwork, want: true, proxied: true},
		"escalated in full":  {esc: tools.EscalateFull, want: true},
		"no sandbox of ours": {external: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Sandbox{
				backend: passthrough{},
				policy: func() (Policy, error) {
					return Policy{Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}, Network: c.granted}, nil
				},
				home:     dir,
				omniHome: filepath.Join(dir, ".omni"),
			}
			if c.external {
				s.backend = external{}
			} else {
				giveProxy(t, s)
			}
			cmd, err := s.Confine(tools.Command{Argv: []string{"/bin/true"}, Dir: dir, Escalation: c.esc})
			if err != nil {
				t.Fatal(err)
			}
			if cmd.Cleanup != nil {
				cmd.Cleanup()
			}
			if cmd.Network != c.want || cmd.Proxied != c.proxied {
				t.Fatalf("network %v, through the proxy %v", cmd.Network, cmd.Proxied)
			}
		})
	}
}

// The project is the folders a session started with, its scratch, and what a person
// attached. A folder granted later, the system, and a link out of the project aren't.
func TestOutsideIsAnythingButTheProject(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	work := mkdir(t, filepath.Join(root, "work"))
	docs := mkdir(t, filepath.Join(root, "docs"))
	granted := mkdir(t, filepath.Join(root, "granted"))
	scratch := mkdir(t, filepath.Join(root, "scratch"))
	attached := mkdir(t, filepath.Join(root, "omni", "uploads", "a1"))
	write(t, filepath.Join(work, "main.go"), "package main\n")
	write(t, filepath.Join(docs, "a.md"), "docs\n")
	write(t, filepath.Join(granted, "b.txt"), "theirs\n")
	write(t, filepath.Join(scratch, "out.txt"), "output\n")
	write(t, filepath.Join(attached, "c.pdf"), "attached\n")
	if err := os.Symlink(filepath.Join(granted, "b.txt"), filepath.Join(work, "link.txt")); err != nil {
		t.Fatal(err)
	}
	project := []event.Folder{{Path: work, Access: event.AccessRW}, {Path: docs, Access: event.AccessRO}}
	s := &Sandbox{
		backend: passthrough{},
		policy: func() (Policy, error) {
			return Policy{
				Folders:  append(project, event.Folder{Path: granted, Access: event.AccessRO}),
				Project:  project,
				Attached: []string{attached},
			}, nil
		},
		home:    root,
		scratch: scratch,
	}
	for path, want := range map[string]bool{
		filepath.Join(work, "main.go"):    false,
		filepath.Join(work, "new.go"):     false,
		filepath.Join(docs, "a.md"):       false,
		filepath.Join(scratch, "out.txt"): false,
		filepath.Join(attached, "c.pdf"):  false,
		filepath.Join(granted, "b.txt"):   true,
		filepath.Join(work, "link.txt"):   true,
		"/etc/hosts":                      true,
		filepath.Join(root, "elsewhere"):  true,
	} {
		got, err := s.Outside(path)
		if err != nil || got != want {
			t.Errorf("%s: outside %v, %v", path, got, err)
		}
	}
}

// A project folder that a link has come to stand on the way to isn't the project.
func TestAProjectFolderThatMovedIsOutside(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	elsewhere := mkdir(t, filepath.Join(root, "elsewhere"))
	write(t, filepath.Join(elsewhere, "x.txt"), "x\n")
	work := filepath.Join(root, "work")
	if err := os.Symlink(elsewhere, work); err != nil {
		t.Fatal(err)
	}
	s := &Sandbox{
		backend: passthrough{},
		policy: func() (Policy, error) {
			return Policy{Project: []event.Folder{{Path: work, Access: event.AccessRW}}}, nil
		},
		home: root,
	}
	if got, err := s.Outside(filepath.Join(work, "x.txt")); err != nil || !got {
		t.Fatal(got, err)
	}
}

func TestTheLogNamesTheProject(t *testing.T) {
	t.Parallel()
	folders := []event.Folder{{Path: "/work", Access: event.AccessRW}}
	p, err := FromLog(emptyLog{}, folders, false, nil)()
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Project) != 1 || p.Project[0] != folders[0] {
		t.Fatalf("%+v", p.Project)
	}
}

type emptyLog struct{}

func (emptyLog) Read(context.Context, uint64, int) ([]event.Entry, error) { return nil, nil }

// A dependency folder under any folder the session has is a dependency, a granted one
// too, and so is a toolchain's cache. Nothing else outside the project is, and a link
// out of one isn't.
func TestDependenciesAreForReading(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	work := mkdir(t, filepath.Join(root, "work"))
	granted := mkdir(t, filepath.Join(root, "granted"))
	cache := mkdir(t, filepath.Join(root, "gomod"))
	elsewhere := mkdir(t, filepath.Join(root, "elsewhere"))
	write(t, filepath.Join(granted, "node_modules", "x", "index.js"), "x\n")
	write(t, filepath.Join(granted, "notes.txt"), "theirs\n")
	write(t, filepath.Join(cache, "lib.go"), "package lib\n")
	write(t, filepath.Join(elsewhere, "vendor", "y.go"), "package y\n")
	write(t, filepath.Join(elsewhere, "secret.txt"), "out\n")
	if err := os.Symlink(filepath.Join(elsewhere, "secret.txt"), filepath.Join(cache, "link.txt")); err != nil {
		t.Fatal(err)
	}
	was := tools.Caches
	tools.Caches = func() []string { return []string{cache} }
	t.Cleanup(func() { tools.Caches = was })
	project := []event.Folder{{Path: work, Access: event.AccessRW}}
	s := &Sandbox{
		backend: passthrough{},
		policy: func() (Policy, error) {
			return Policy{Folders: append(project, event.Folder{Path: granted, Access: event.AccessRO}), Project: project}, nil
		},
		home: root,
	}
	for path, want := range map[string]bool{
		filepath.Join(granted, "node_modules", "x", "index.js"): true,
		filepath.Join(cache, "lib.go"):                          true,
		filepath.Join(granted, "notes.txt"):                     false,
		filepath.Join(elsewhere, "vendor", "y.go"):              false,
		filepath.Join(cache, "link.txt"):                        false,
	} {
		got, err := s.Dependency(path)
		if err != nil || got != want {
			t.Errorf("%s: dependency %v, %v", path, got, err)
		}
		// Still outside the project, for whatever isn't only reading.
		if out, err := s.Outside(path); err != nil || !out {
			t.Errorf("%s: outside %v, %v", path, out, err)
		}
	}
}

// What a confined command can read of a person's beyond the project is the folders
// granted since the session started, a folder that holds the project included, and
// all of it under a full escalation or with no sandbox of omni's. The project, a
// folder inside it, scratch, attachments and the system aren't in it.
func TestAConfinedCommandSaysWhatItCanReadOutsideTheProject(t *testing.T) {
	t.Parallel()
	root := canonical(t, t.TempDir())
	work := mkdir(t, filepath.Join(root, "home", "work"))
	inside := mkdir(t, filepath.Join(work, "vendor-copy"))
	downloads := mkdir(t, filepath.Join(root, "home", "Downloads"))
	sibling := mkdir(t, filepath.Join(root, "home", "lib"))
	scratch := mkdir(t, filepath.Join(root, "scratch"))
	attached := mkdir(t, filepath.Join(root, "omni", "uploads", "a1"))
	project := []event.Folder{{Path: work, Access: event.AccessRW}}
	for name, c := range map[string]struct {
		grants   []event.Folder
		esc      tools.Escalation
		external bool
		want     []string
	}{
		"no grant":                {},
		"a folder in the project": {grants: []event.Folder{{Path: inside, Access: event.AccessRO}}},
		"granted folders": {
			grants: []event.Folder{{Path: downloads, Access: event.AccessRO}, {Path: sibling, Access: event.AccessRW}},
			want:   []string{downloads, sibling},
		},
		"a folder that holds the project": {
			grants: []event.Folder{{Path: filepath.Join(root, "home"), Access: event.AccessRO}},
			want:   []string{filepath.Join(root, "home")},
		},
		"escalated in full":  {esc: tools.EscalateFull, want: []string{"/"}},
		"no sandbox of ours": {external: true, want: []string{"/"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Sandbox{
				backend: passthrough{},
				policy: func() (Policy, error) {
					return Policy{
						Folders:  append(slices.Clone(project), c.grants...),
						Project:  project,
						Attached: []string{attached},
					}, nil
				},
				home:      filepath.Join(root, "home"),
				omniHome:  filepath.Join(root, "omni"),
				scratch:   scratch,
				readRoots: []string{"/usr"},
			}
			if c.external {
				s.backend = external{system: []string{"/usr"}}
			}
			cmd, err := s.Confine(tools.Command{Argv: []string{"/bin/true"}, Dir: work, Escalation: c.esc})
			if err != nil {
				t.Fatal(err)
			}
			if cmd.Cleanup != nil {
				cmd.Cleanup()
			}
			got := slices.Clone(cmd.Reads)
			slices.Sort(got)
			slices.Sort(c.want)
			if !slices.Equal(got, c.want) {
				t.Fatalf("reads %v, want %v", got, c.want)
			}
		})
	}
}
