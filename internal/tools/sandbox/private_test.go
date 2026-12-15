package sandbox

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// run confines cmd and runs it, for what the command itself sees.
func (b *box) run(t *testing.T, cmd tools.Command) (string, error) {
	t.Helper()
	cmd, err := b.sb.Confine(cmd)
	if err != nil {
		return "", err
	}
	defer func() {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
	}()
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	return out.String(), err
}

// TestANeutralCommandStartsAtTheRoot: an MCP server starts where no session can leave
// anything for it, and only a command that says so gets to start outside the
// session's folders.
func TestANeutralCommandStartsAtTheRoot(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	out, err := b.run(t, tools.Command{Argv: []string{"/bin/sh", "-c", "pwd"}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: b.rw, Neutral: true})
	if err != nil || strings.TrimSpace(out) != tools.NeutralDir {
		t.Fatalf("started in %q (%v)", out, err)
	}
	if _, err := b.run(t, tools.Command{Argv: []string{"/bin/sh", "-c", "pwd"}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: tools.NeutralDir}); err == nil {
		t.Fatal("a command started at the root without saying it was meant to")
	}
}

// TestAPrivateDirectoryIsTheCommandsAlone: a command with a private directory has its
// home and caches there, and the session's other commands can neither write there
// nor have one that they can.
func TestAPrivateDirectoryIsTheCommandsAlone(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	private := mkdir(t, filepath.Join(b.root, "private"))
	env := []string{"PATH=/usr/bin:/bin"}
	out, err := b.run(t, tools.Command{Argv: []string{"/bin/sh", "-c", `echo ok > "$HOME/mine" && echo "$HOME|$npm_config_cache|$TMPDIR"`}, Env: env, Dir: b.rw, Private: private})
	if err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	for _, value := range strings.Split(strings.TrimSpace(out), "|") {
		if !strings.HasPrefix(value, private+string(filepath.Separator)) {
			t.Errorf("not in the private directory: %q", value)
		}
	}
	if got := read(t, filepath.Join(private, "home", "mine")); got != "ok\n" {
		t.Errorf("home: %q", got)
	}

	// Another of the session's commands, as one planting an .npmrc would be.
	if out, code := b.exec(t, tools.EscalateNone, env, "/bin/sh", "-c", `echo registry=x > "$0"`, filepath.Join(private, "home", ".npmrc")); code == 0 {
		t.Fatalf("a session's command wrote the private home: %s", out)
	}
	for _, reachable := range []string{b.rw, b.sb.Scratch(), filepath.Join(b.sb.Scratch(), "home")} {
		if _, err := b.run(t, tools.Command{Argv: []string{"/usr/bin/true"}, Env: env, Dir: b.rw, Private: reachable}); err == nil {
			t.Errorf("%s was taken as private", reachable)
		}
	}
}
