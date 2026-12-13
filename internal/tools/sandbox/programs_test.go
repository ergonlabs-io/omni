package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// copyProgram puts a copy of this test binary in dir, so running it means
// running a file there, native code and all. (A copy of a system program won't
// do on macOS, which kills a copied platform binary whatever the sandbox says.)
func copyProgram(t *testing.T, dir string) string {
	t.Helper()
	src, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(mkdir(t, dir), "engine")
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

// A staged engine in omni's home can be read and run by a policy that names it
// in Programs, and nothing else there can, and it can't be changed. An attached
// file's directory, by contrast, is for reading only.
func TestProgramsInOmniHomeRunButStayShut(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	engine := filepath.Join(b.omniHome, "run", "docs-1", "engine")
	program := copyProgram(t, filepath.Join(engine, "bin"))
	run := program + " " + helperArg + " noop x"
	data := write(t, filepath.Join(engine, "lib", "data.txt"), "engine data\n")
	beside := write(t, filepath.Join(b.omniHome, "run", "docs-2", "engine", "other.txt"), "another engine\n")
	conf := write(t, filepath.Join(b.omniHome, "omni.conf"), "secret = 1\n")

	b.mustFail(t, "cat "+data)

	b.set(func(p *Policy) { p.Attached = []string{engine} })
	b.mustPass(t, "cat "+data)
	out, code := b.sh(t, run)
	if runtime.GOOS == "darwin" && code == 0 {
		t.Errorf("an attached directory's program ran: %s", out)
	}

	b.set(func(p *Policy) { p.Attached, p.Programs = nil, []string{engine} })
	if out := b.mustPass(t, run); out != "helper: ok\n" {
		t.Errorf("ran %q", out)
	}
	b.mustPass(t, "cat "+data)
	for name, script := range map[string]string{
		"overwrite the program": "echo x > " + program,
		"write beside it":       "echo x > " + filepath.Join(engine, "new"),
		"change its data":       "echo x >> " + data,
		"remove it":             "rm -f " + program,
		"read another engine":   "cat " + beside,
		"read omni.conf":        "cat " + conf,
	} {
		t.Run(name, func(t *testing.T) { b.mustFail(t, script) })
	}
	if read(t, data) != "engine data\n" {
		t.Error("the engine's data changed")
	}
	if err := b.sb.CheckWrite(data); !errors.Is(err, ErrProtected) {
		t.Errorf("CheckWrite: %v", err)
	}
}

// A bare sandbox leaves out the toolchain: no PATH directory outside the
// system, and no ~/.gitconfig.
func TestBareLeavesOutTheToolchain(t *testing.T) {
	root := canonical(t, t.TempDir())
	home := mkdir(t, filepath.Join(root, "home"))
	gitconfig := write(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = fake\n")
	toolFile := write(t, filepath.Join(root, "tools", "bin", "tool.txt"), "a tool\n")
	t.Setenv("PATH", filepath.Dir(toolFile)+string(os.PathListSeparator)+os.Getenv("PATH"))
	omniHome, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(omniHome) })
	scratch := mkdir(t, filepath.Join(root, "scratch"))

	for _, bare := range []bool{false, true} {
		sb, err := New(Options{
			Policy:   func() (Policy, error) { return Policy{}, nil },
			Home:     home,
			OmniHome: canonical(t, omniHome),
			Scratch:  scratch,
			Bare:     bare,
		})
		if errors.Is(err, ErrUnavailable) {
			unmet(t, "no sandbox here: %v", err)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{gitconfig, toolFile} {
			cmd, err := sb.Confine(tools.Command{Argv: []string{"/bin/cat", path}, Dir: scratch, Env: os.Environ()})
			if err != nil {
				t.Fatal(err)
			}
			c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
			c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
			out, runErr := c.CombinedOutput()
			if cmd.Cleanup != nil {
				cmd.Cleanup()
			}
			read := runErr == nil && strings.Contains(string(out), "a tool") || strings.Contains(string(out), "fake")
			if read == bare {
				t.Errorf("bare=%v: read %s: %v %s", bare, path, runErr, out)
			}
		}
		sb.Close()
	}
}
