package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// A session's bare `omni` is the daemon's own, whatever the PATH it inherited has
// first, and whether or not it has one: an older omni earlier on PATH lacks the
// commands a session is told about, and a Mac with only the app has none on PATH.
// The daemon's binary lives in the home here, as one in ~/.local/bin does, which
// the sandbox doesn't otherwise open: the binary alone is opened, not its folder.
func TestSessionsRunTheDaemonsOwnOmni(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stale bool
	}{{"an older omni earlier on PATH", true}, {"no omni on PATH", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var own, sibling, stale string
			b := newBoxOver(t, func(b *box) {
				bin := mkdir(t, filepath.Join(b.home, ".local", "bin"))
				own = script(t, filepath.Join(bin, "omni"), "echo daemons-own")
				sibling = script(t, filepath.Join(bin, "other"), "echo sibling")
				stale = script(t, filepath.Join(mkdir(t, filepath.Join(b.root, "stale")), "omni"), "echo stale")
			})
			link := linkTo(t, filepath.Join(b.root, "self"), own)
			sb := b.withOmni(t, link)
			path := filepath.Dir(sibling) + ":/usr/bin:/bin"
			if !tc.stale {
				path = "/usr/bin:/bin"
			}
			if tc.stale {
				path = filepath.Dir(stale) + ":" + path
			}
			wantFirst := canonical(t, filepath.Dir(link))
			env := append(os.Environ(), "PATH="+path)
			out, code := b.execIn(t, sb, env, bash(t), "-c", `echo "$PATH"; omni`)
			if code != 0 || !strings.Contains(out, "daemons-own") {
				t.Fatalf("a session's omni wasn't the daemon's (exit %d):\n%s", code, out)
			}
			if first := strings.SplitN(strings.SplitN(out, "\n", 2)[0], ":", 2)[0]; first != wantFirst {
				t.Errorf("PATH starts with %s, not the daemon's link", first)
			}
			// The binary's folder isn't opened with it, and nothing in it comes first.
			if out, code := b.execIn(t, sb, env, bash(t), "-c", "cat "+sibling+"; "+sibling); code == 0 || strings.Contains(out, "sibling") {
				t.Errorf("a program beside the daemon's omni could be read or run:\n%s", out)
			}
		})
	}
}

// A PATH that already finds the daemon's omni first is left as it is, and a bare
// sandbox, which runs nothing of the person's, gets no omni.
func TestOmniFirstOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	bin := mkdir(t, filepath.Join(b.root, "self"))
	own := script(t, filepath.Join(mkdir(t, filepath.Join(b.root, "bin")), "omni"), "echo own")
	link := linkTo(t, bin, own)
	bin = canonical(t, bin)
	path := "/usr/bin:" + bin + ":/bin"
	sb := b.withOmni(t, link)
	if got := pathOf(sb.stripEnv([]string{"PATH=" + path})); got != path {
		t.Errorf("PATH that found the right omni moved: %s", got)
	}
	if got := pathOf(sb.stripEnv([]string{"PATH=/usr/bin:/bin"})); got != bin+":/usr/bin:/bin" {
		t.Errorf("PATH = %s", got)
	}
	if got := pathOf(sb.stripEnv(nil)); got != "" {
		t.Errorf("a command with no PATH got one: %s", got)
	}
	bare, err := New(Options{Policy: b.current, Home: b.home, OmniHome: b.omniHome, Scratch: mkdir(t, filepath.Join(b.root, "bare")), Bare: true, Omni: link})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bare.Close() })
	if got := pathOf(bare.stripEnv([]string{"PATH=/usr/bin:/bin"})); got != "/usr/bin:/bin" {
		t.Errorf("a bare sandbox's PATH = %s", got)
	}
}

// A daemon's omni in a folder the session can write, as one built in the folder a
// session works on is, isn't put first, nor opened: a program the session put beside
// it would come first on PATH, and the binary swapped for a link would choose what
// commands can read. The same for one swapped after the sandbox was made.
func TestOmniInAWritableFolderIsHeldBack(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	own := script(t, filepath.Join(mkdir(t, filepath.Join(b.rw, "bin")), "omni"), "echo own")
	sb := b.withOmni(t, linkTo(t, filepath.Join(b.root, "self"), own))
	env := append(os.Environ(), "PATH=/usr/bin:/bin")
	if out, _ := b.execIn(t, sb, env, bash(t), "-c", `echo "$PATH"`); strings.TrimSpace(out) != "/usr/bin:/bin" {
		t.Errorf("an omni the session can write went first: %s", out)
	}

	// Outside the session's folders, then swapped for a link to the home.
	outside := mkdir(t, filepath.Join(b.root, "built"))
	own = script(t, filepath.Join(outside, "omni"), "echo own")
	write(t, filepath.Join(b.home, "private"), "private\n")
	sb = b.withOmni(t, linkTo(t, filepath.Join(b.root, "self2"), own))
	if out, code := b.execIn(t, sb, env, bash(t), "-c", "omni"); code != 0 || !strings.Contains(out, "own") {
		t.Fatalf("the daemon's omni didn't run: %s", out)
	}
	if err := os.Remove(own); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.home, own); err != nil {
		t.Fatal(err)
	}
	if out, code := b.execIn(t, sb, env, bash(t), "-c", `echo "$PATH"; cat `+filepath.Join(own, "private")); code == 0 || strings.Contains(out, "private\n") {
		t.Errorf("a swapped omni opened what it leads to:\n%s", out)
	}
}

func linkTo(t *testing.T, dir, target string) string {
	t.Helper()
	link := filepath.Join(mkdir(t, dir), "omni")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func pathOf(env []string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			return v
		}
	}
	return ""
}

func script(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// withOmni is the box's sandbox made again with omni as the daemon's binary.
func (b *box) withOmni(t *testing.T, omni string) *Sandbox {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sb, err := New(Options{
		Policy:    b.current,
		Home:      b.home,
		OmniHome:  b.omniHome,
		Scratch:   mkdir(t, filepath.Join(b.root, "scratch-"+filepath.Base(filepath.Dir(omni)))),
		ReadPaths: []string{filepath.Dir(canonical(t, exe))},
		Omni:      omni,
	})
	if errors.Is(err, ErrUnavailable) {
		unmet(t, "no sandbox here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	return sb
}

// execIn is exec in another of the box's sandboxes.
func (b *box) execIn(t *testing.T, sb *Sandbox, env []string, argv ...string) (string, int) {
	t.Helper()
	was := b.sb
	b.sb = sb
	defer func() { b.sb = was }()
	return b.exec(t, tools.EscalateNone, env, argv...)
}
