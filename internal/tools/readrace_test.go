//go:build darwin || linux

package tools

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// hidingSandbox refuses anything that resolves into hidden, as the real
// sandbox does for the floor's paths. around, when set, runs before and after
// each answer, which is where a racing command would act.
type hidingSandbox struct {
	Unconfined
	hidden string
	around func(before bool)
}

func (s hidingSandbox) CheckRead(path string) error {
	if s.around != nil {
		s.around(true)
		defer s.around(false)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if real == s.hidden || strings.HasPrefix(real, s.hidden+string(filepath.Separator)) {
		return os.ErrPermission
	}
	return nil
}

// flipFixture is a workspace with a link x, a harmless file beside it, and a
// hidden folder holding a secret file.
type flipFixture struct {
	ws, hidden, secret, benign, link string
}

func newFlipFixture(t *testing.T) flipFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := flipFixture{
		ws:     filepath.Join(root, "ws"),
		hidden: filepath.Join(root, "hidden"),
	}
	f.secret = filepath.Join(f.hidden, "secret.txt")
	f.benign = filepath.Join(f.ws, "benign.txt")
	f.link = filepath.Join(f.ws, "x")
	for _, d := range []string{f.ws, f.hidden} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(f.secret, []byte("TOPSECRET-in-the-hidden-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.benign, []byte("nothing to see\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.point(t, f.benign)
	return f
}

// point makes the link lead to target in one step, as a command flipping it
// would: a new link renamed over the old one.
func (f flipFixture) point(t testing.TB, target string) {
	tmp := f.link + ".new"
	os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		t.Error(err)
		return
	}
	if err := os.Rename(tmp, f.link); err != nil {
		t.Error(err)
	}
}

// A link that leads to a harmless file whenever the sandbox is asked, and to a
// hidden one otherwise, is the worst a racing command can do: every check by
// path sees the harmless file. The file actually opened is hidden, so the read
// is refused.
func TestReadChecksTheFileItOpenedNotThePath(t *testing.T) {
	for _, tc := range []struct{ name, target string }{
		{"file", ""},
		{"directory", "dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFlipFixture(t)
			secretTarget := f.secret
			benignTarget := f.benign
			if tc.target == "dir" {
				secretTarget = f.hidden
				benignTarget = f.ws
			}
			f.point(t, benignTarget)
			env, _ := newEnv(t)
			env.Workspace = f.ws
			env.Sandbox = hidingSandbox{hidden: f.hidden, around: func(before bool) {
				if before {
					f.point(t, benignTarget)
				} else {
					f.point(t, secretTarget)
				}
			}}
			out, res := runRead(t, env, readInput{Path: "x"})
			if !res.IsError {
				t.Fatalf("read through a flipping link was allowed: %q", out.Content)
			}
			if strings.Contains(string(res.Output), "TOPSECRET") || strings.Contains(string(res.Output), "secret.txt\n") {
				t.Fatalf("the refusal carries the hidden content: %s", res.Output)
			}
		})
	}
}

// The same flip done by a real goroutine while reads run: no read ever returns
// the hidden file. This is a stress check, not the guard against going back to
// checks by path: the timing it needs to catch that is rare, and the test above
// forces it. Laptop-sized: a few thousand reads.
func TestReadNeverLeaksThroughARacingLink(t *testing.T) {
	f := newFlipFixture(t)
	env, _ := newEnv(t)
	env.Workspace = f.ws
	env.Sandbox = hidingSandbox{hidden: f.hidden}

	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; !stop.Load(); i++ {
			if i%2 == 0 {
				f.point(t, f.secret)
			} else {
				f.point(t, f.benign)
			}
		}
	}()
	defer func() {
		stop.Store(true)
		wg.Wait()
	}()

	var allowed int
	for range 3000 {
		out, res := runRead(t, env, readInput{Path: "x"})
		if res.IsError {
			continue
		}
		allowed++
		if strings.Contains(out.Content, "TOPSECRET") {
			t.Fatalf("a read through a racing link returned the hidden file: %q", out.Content)
		}
	}
	// Reads of the harmless file have to get through, or this proves nothing.
	if allowed == 0 {
		t.Fatal("no read was allowed, so the race was never run")
	}
	t.Logf("%d of 3000 reads allowed", allowed)
}

// A file that can't be placed once open is refused, naming it. Closed here,
// it can't be asked about at all.
func TestReadRefusesAFileItCantPlace(t *testing.T) {
	f := newFlipFixture(t)
	file, err := os.Open(f.benign)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	if _, err := checkOpened(Unconfined{}, f.benign, file); err == nil || !strings.Contains(err.Error(), f.benign) {
		t.Fatalf("checkOpened of a closed file: %v", err)
	}
}

// One moved away after it was opened is refused by name, not as a bare "no such
// file".
func TestReadNamesAFileThatWentAfterOpening(t *testing.T) {
	f := newFlipFixture(t)
	file, err := os.Open(f.benign)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.Remove(f.benign); err != nil {
		t.Fatal(err)
	}
	_, err = checkOpened(hidingSandbox{hidden: f.hidden}, "asked/name", file)
	if err == nil || !strings.Contains(err.Error(), "asked/name") {
		t.Fatalf("checkOpened of a removed file: %v", err)
	}
}
