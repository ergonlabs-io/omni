package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

const (
	plantedName  = "FAKE_SERVICE_TOKEN"
	plantedValue = "planted-mcp-secret-3b7e91d0"
	testProject  = "prj_test"
)

// stdioSecrets is a fake of the daemon's store: it gives secrets to one command in one
// project, as auth.Manager does.
type stdioSecrets struct {
	fakeAuth
	bound auth.Command
	asked []auth.Command
}

func (s *stdioSecrets) Env(c auth.Command) []auth.EnvSecret {
	s.asked = append(s.asked, c)
	if c.Project != s.bound.Project || !slices.Equal(c.Argv, s.bound.Argv) {
		return nil
	}
	return []auth.EnvSecret{{Name: plantedName, Value: auth.NewSecret(plantedValue)}}
}

// fakeAuth has no HTTP sign-ins.
type fakeAuth struct{}

func (fakeAuth) Wrap(_ string, base http.RoundTripper) http.RoundTripper { return base }
func (fakeAuth) Describe(string) string                                  { return "" }
func (fakeAuth) Ready(string) bool                                       { return false }

// secretBench is a bench whose server a has a secret bound to it.
func secretBench(t *testing.T, s Server) (*bench, *stdioSecrets) {
	t.Helper()
	b := newBench(t, s)
	store := &stdioSecrets{bound: auth.Command{Project: testProject, Argv: s.Launch()}}
	b.servers.opts.Auth, b.servers.opts.Project = store, testProject
	b.servers.opts.Secrets = tools.NewSecrets(nil)
	workspace := b.env.Workspace
	b.servers.opts.Folders = func() []event.Folder { return []event.Folder{{Path: workspace, Access: event.AccessRW}} }
	return b, store
}

func digestOf(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// everything is all a bench has said or logged, as text.
func (b *bench) everything(results ...tools.Result) string {
	b.log.mu.Lock()
	defer b.log.mu.Unlock()
	var all strings.Builder
	for _, item := range b.log.items {
		data, _ := json.Marshal(item)
		all.Write(data)
		fmt.Fprintf(&all, "%+v\n", item)
	}
	for _, d := range b.log.deltas {
		data, _ := json.Marshal(d)
		all.Write(data)
	}
	for _, r := range results {
		all.Write(r.Output)
	}
	return all.String()
}

func TestAStdioServerGetsItsSecretAndNeverGivesItBack(t *testing.T) {
	t.Parallel()
	b, _ := secretBench(t, fake(t, "a", "digest"))
	var results []tools.Result
	results = append(results, b.run(`{"server":"a"}`))
	got := b.run(`{"server":"a","tool":"digest","arguments":{"text":"` + plantedName + `"}}`)
	results = append(results, got)
	if !strings.Contains(string(got.Output), digestOf(plantedValue)) {
		t.Fatalf("the server didn't get the secret: %s", got.Output)
	}
	env := b.run(`{"server":"a","tool":"environment","arguments":{}}`)
	results = append(results, env)
	if !strings.Contains(string(env.Output), plantedName+"=") {
		t.Fatalf("the server's environment has no %s: %s", plantedName, env.Output)
	}
	all := b.everything(results...)
	if strings.Contains(all, plantedValue) {
		t.Fatalf("the secret came back:\n%s", all)
	}
	// The approval named it, and showed the command, never the value.
	sawNote := false
	for _, req := range b.log.requests() {
		sawNote = sawNote || strings.Contains(req.Title, plantedName)
		if strings.Contains(req.Subject.Command, "read -r") || strings.Contains(req.Subject.Command, secretPrelude) {
			t.Errorf("the approval shows omni's prelude rather than the server: %s", req.Subject.Command)
		}
	}
	if !sawNote {
		t.Error("no approval said the server gets a secret")
	}
	if b.servers.opts.Secrets.FileLines("notes.txt")("x "+plantedValue) == "x "+plantedValue {
		t.Error("the session's redaction wasn't told the secret")
	}
}

func TestASecretIsNeverOnACommandLine(t *testing.T) {
	t.Parallel()
	s := fake(t, "a", "digest")
	b, _ := secretBench(t, s)
	sb := &recorder{}
	b.env.Sandbox = sb
	b.ok(`{"server":"a"}`)
	line := strings.Join(sb.cmd.Argv, "\x00") + strings.Join(sb.cmd.Env, "\x00")
	if strings.Contains(line, plantedValue) {
		t.Fatalf("the secret is on the command line or the wrapper's environment: %q", line)
	}
	if !slices.Equal(sb.cmd.Argv[len(sb.cmd.Argv)-len(s.Launch()):], s.Launch()) || sb.cmd.Argv[0] != "/bin/sh" {
		t.Fatalf("argv: %q", sb.cmd.Argv)
	}
}

func TestAChangedCommandGetsNoSecret(t *testing.T) {
	t.Parallel()
	s := fake(t, "a", "digest")
	b, store := secretBench(t, s)
	store.bound.Argv = append(slices.Clone(s.Launch()), "--other")
	b.ok(`{"server":"a"}`)
	got := b.ok(`{"server":"a","tool":"digest","arguments":{"text":"` + plantedName + `"}}`)
	if !strings.Contains(got, digestOf("")) {
		t.Fatalf("a changed command got the secret: %s", got)
	}
	if len(store.asked) == 0 || store.asked[0].Project != testProject {
		t.Fatalf("asked %+v", store.asked)
	}
	// Nor a session in another project, or in none.
	for _, project := range []string{"prj_other", ""} {
		b, store := secretBench(t, s)
		b.servers.opts.Project = project
		b.ok(`{"server":"a"}`)
		if got := b.ok(`{"server":"a","tool":"digest","arguments":{"text":"` + plantedName + `"}}`); !strings.Contains(got, digestOf("")) {
			t.Fatalf("project %q got the secret: %s", project, got)
		}
		if project == "" && len(store.asked) != 0 {
			t.Fatal("a session with no project asked for secrets")
		}
	}
}

func TestAServerTheSessionCouldRewriteGetsNoSecret(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("program in the workspace", func(t *testing.T) {
		workspace, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		copied := filepath.Join(workspace, "server")
		if err := os.Symlink(self, copied); err != nil {
			t.Fatal(err)
		}
		b, _ := secretBench(t, Server{Name: "a", Command: copied, Args: []string{serverFlag}})
		b.env.Workspace = workspace
		b.servers.opts.Folders = func() []event.Folder { return []event.Folder{{Path: workspace, Access: event.AccessRW}} }
		b.refused(`{"server":"a"}`, "in a folder the session can write")
		if len(b.log.requests()) != 0 {
			t.Fatal("a person was asked to start a server that wasn't going to")
		}
	})
	t.Run("a link out of the workspace to it", func(t *testing.T) {
		workspace, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		real := filepath.Join(workspace, "server")
		if err := os.Symlink(self, real); err != nil {
			t.Fatal(err)
		}
		outside, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(outside, "server")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if why := rewritable(Server{Command: link}, []event.Folder{{Path: workspace, Access: event.AccessRW}}); why == "" {
			t.Fatal("a link into the workspace passed")
		}
	})
	t.Run("relative program", func(t *testing.T) {
		if why := rewritable(Server{Command: "./server"}, nil); why == "" {
			t.Fatal("a relative program passed")
		}
	})
	t.Run("script in the workspace", func(t *testing.T) {
		workspace, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workspace, "server.js"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		folders := []event.Folder{{Path: workspace, Access: event.AccessRW}}
		// Started in the workspace, the program can be replaced in two ways: what it's
		// told to run, and where it starts.
		if why := rewritable(Server{Command: "/bin/sh", Dir: workspace}, folders); !strings.Contains(why, "starts in") {
			t.Errorf("starting in the workspace: %q", why)
		}
		for _, args := range [][]string{{"server.js"}, {"./later.js"}, {"--entry=server.js"}} {
			if why := rewritable(Server{Command: "/bin/sh", Args: args, Dir: workspace}, folders); why == "" {
				t.Errorf("%q passed", args)
			}
		}
		if why := rewritable(Server{Command: "/bin/sh", Args: []string{filepath.Join(workspace, "x", "y.py")}}, folders); why == "" {
			t.Error("a script in the workspace passed")
		}
		// Relative ones are looked for where it starts, which is the root unless the
		// entry says.
		for _, args := range [][]string{{"server.js"}, {"--entry=server.js"}} {
			if why := rewritable(Server{Command: "/bin/sh", Args: args}, folders); why != "" {
				t.Errorf("%q from the root: %s", args, why)
			}
		}
		for _, args := range [][]string{{"-y", "some-package"}, {"--port=3"}, {"/usr/bin/true"}} {
			if why := rewritable(Server{Command: "/bin/sh", Args: args}, folders); why != "" {
				t.Errorf("%q: %s", args, why)
			}
		}
	})
	t.Run("PATH", func(t *testing.T) {
		workspace, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		folders := []event.Folder{{Path: workspace, Access: event.AccessRW}}
		t.Setenv("PATH", workspace+string(filepath.ListSeparator)+"/usr/bin:/bin")
		if why := rewritable(Server{Command: "sh"}, folders); why == "" {
			t.Error("a writable folder early on PATH passed")
		}
		// A relative folder would be looked in from where the server starts, so the
		// server isn't given one.
		t.Setenv("PATH", ".::bin:/usr/bin:/bin")
		if got := serverPATH(); got != "/usr/bin:/bin" {
			t.Errorf("PATH given to a server: %q", got)
		}
		if why := rewritable(Server{Command: "sh"}, folders); why != "" {
			t.Error(why)
		}
		t.Setenv("PATH", "/usr/bin:/bin")
		if why := rewritable(Server{Command: "sh"}, folders); why != "" {
			t.Error(why)
		}
		if why := rewritable(Server{Command: "no-such-program-here"}, folders); why == "" {
			t.Error("a program that isn't there passed")
		}
	})
}

// TestScrubbingCatchesASecretSplitAcrossReads: a pipe hands over whatever it has, so a
// secret can arrive in two pieces, and a line must still not wait on the next read.
func TestScrubbingCatchesASecretSplitAcrossReads(t *testing.T) {
	t.Parallel()
	secrets := []auth.EnvSecret{{Name: plantedName, Value: auth.NewSecret(plantedValue)}}
	text := `{"result":"` + plantedValue + `"}` + "\n" + `{"x":"pla` + "\n"
	for cut := 1; cut < len(text); cut++ {
		r := &chunks{parts: []string{text[:cut], text[cut:]}}
		p := &scrubbedPipe{secrets: secrets}
		var out bytes.Buffer
		buf := make([]byte, 7)
		for {
			n, err := p.readFrom(r, buf)
			out.Write(buf[:n])
			if err != nil {
				break
			}
		}
		if strings.Contains(out.String(), plantedValue) || !strings.Contains(out.String(), removedSecret) || !strings.HasSuffix(out.String(), `{"x":"pla`+"\n") {
			t.Fatalf("cut at %d: %q", cut, out.String())
		}
	}
	// A complete line is never held back.
	p := &scrubbedPipe{secrets: secrets}
	r := &chunks{parts: []string{"a line\n"}, block: true}
	buf := make([]byte, 64)
	if n, _ := p.readFrom(r, buf); string(buf[:n]) != "a line\n" {
		t.Fatalf("held back: %q", buf[:n])
	}
}

// chunks is a reader that returns one part a read. block makes it fail the test if
// it is read past its parts, as a live server's would hang.
type chunks struct {
	parts []string
	block bool
}

func (c *chunks) Read(b []byte) (int, error) {
	if len(c.parts) == 0 {
		if c.block {
			return 0, errors.New("read past what the server sent: something was held back")
		}
		return 0, io.EOF
	}
	n := copy(b, c.parts[0])
	c.parts[0] = c.parts[0][n:]
	if c.parts[0] == "" {
		c.parts = c.parts[1:]
	}
	return n, nil
}

// TestASessionsCommandsCantReadAServersSecret runs a server with a secret in the real
// sandbox, and then a command of the session's, in the same session's sandbox, that
// looks for it in every process it can see.
func TestASessionsCommandsCantReadAServersSecret(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	omniHome, workspace := filepath.Join(home, ".omni"), filepath.Join(home, "work")
	for _, dir := range []string{omniHome, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The sandbox opens a program it's asked to run, and under the prelude that's the
	// shell, so the server's own folder is given as a session's would have to be.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.New(sandbox.Options{
		Home: home, OmniHome: omniHome,
		Policy: func() (sandbox.Policy, error) {
			return sandbox.Policy{Folders: []event.Folder{
				{Path: workspace, Access: event.AccessRW},
				{Path: filepath.Dir(self), Access: event.AccessRO},
			}}, nil
		},
	})
	if errors.Is(err, sandbox.ErrUnavailable) && os.Getenv("OMNI_REQUIRE_SANDBOX") == "" {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()

	b, _ := secretBench(t, fake(t, "a", "digest"))
	b.env.Sandbox, b.env.Workspace = sb, workspace
	b.servers.opts.Folders = func() []event.Folder { return []event.Folder{{Path: workspace, Access: event.AccessRW}} }
	b.ok(`{"server":"a"}`)
	if got := b.ok(`{"server":"a","tool":"digest","arguments":{"text":"` + plantedName + `"}}`); !strings.Contains(got, digestOf(plantedValue)) {
		t.Fatalf("the server didn't get the secret in the sandbox: %s", got)
	}
	// It starts where the session can't write, and its home and caches aren't the
	// session's scratch, where the session's commands could leave an .npmrc or a
	// package for it to load.
	environment := text(t, b.ok(`{"server":"a","tool":"environment","arguments":{}}`))
	if !strings.Contains(environment, "cwd="+tools.NeutralDir+"\n") {
		t.Errorf("the server didn't start at the root:\n%s", environment)
	}
	for _, line := range strings.Split(environment, "\n") {
		name, value, _ := strings.Cut(line, "=")
		if (name == "HOME" || name == "npm_config_cache" || name == "XDG_CACHE_HOME" || name == "TMPDIR") && strings.HasPrefix(value, sb.Scratch()) {
			t.Errorf("the server's %s is in the session's scratch: %s", name, value)
		}
	}

	// Every process's command line and environment that a process can find.
	const look = `ps -A -E -ww -o command= 2>/dev/null; for f in /proc/[0-9]*/environ /proc/[0-9]*/cmdline; do tr '\0' '\n' < "$f"; done 2>/dev/null; true`
	run := func(confine bool) string {
		cmd := tools.Command{Argv: []string{"/bin/sh", "-c", look}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: workspace}
		if confine {
			if cmd, err = sb.Confine(cmd); err != nil {
				t.Fatal(err)
			}
		}
		c := exec.CommandContext(context.Background(), cmd.Argv[0], cmd.Argv[1:]...)
		c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
		out, _ := c.CombinedOutput()
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return string(out)
	}
	if out := run(true); strings.Contains(out, plantedValue) {
		t.Fatalf("a command in the session's sandbox read the server's secret")
	}
	// Whether this machine would have shown it to a process outside any sandbox, which
	// says how much the line above proved.
	t.Logf("%s: visible outside the sandbox: %v", runtime.GOOS, strings.Contains(run(false), plantedValue))
}

// plantWhileAsked is a person taking long enough to answer that one of the session's
// background commands writes a file the server is about to run.
type plantWhileAsked struct{ path string }

func (p plantWhileAsked) Wait(context.Context, event.ApprovalRequest) (event.ApprovalDecision, error) {
	if err := os.WriteFile(p.path, nil, 0o600); err != nil {
		return event.ApprovalDecision{}, err
	}
	return event.ApprovalDecision{Decision: event.AllowOnce}, nil
}

func TestWhatChangesWhileAPersonIsAskedIsCheckedAgain(t *testing.T) {
	t.Parallel()
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := fake(t, "a", "digest")
	s.Args = append(s.Args, filepath.Join(workspace, "later.js"))
	b, _ := secretBench(t, s)
	b.env.Workspace = workspace
	b.servers.opts.Folders = func() []event.Folder { return []event.Folder{{Path: workspace, Access: event.AccessRW}} }
	b.env.Gate = plantWhileAsked{filepath.Join(workspace, "later.js")}
	b.refused(`{"server":"a"}`, "in a folder the session can write")
}

// A server's private folder holds what it wrote with its secret, so it goes once the
// server does, even if nothing asked it to stop.
func TestAServersPrivateFolderGoesWithIt(t *testing.T) {
	t.Parallel()
	b, _ := secretBench(t, fake(t, "a", "digest"))
	sb := &recorder{}
	b.env.Sandbox = sb
	b.ok(`{"server":"a"}`)
	private := sb.cmd.Private
	if private == "" {
		t.Fatal("a server with a secret got no private folder")
	}
	if _, err := os.Stat(private); err != nil {
		t.Fatalf("the private folder isn't there while it runs: %v", err)
	}
	b.run(`{"server":"a","tool":"exit","arguments":{}}`)
	waitFor(t, "the private folder to go", func() bool {
		_, err := os.Stat(private)
		return errors.Is(err, fs.ErrNotExist)
	})
}

func TestAServerWithRelativeFilesIsToldToSetCwd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		s    Server
		hint bool
	}{
		{Server{Command: "node", Args: []string{"server.js"}}, true},
		{Server{Command: "./run"}, true},
		{Server{Command: "python3", Args: []string{"-u", "lib/main.py"}}, true},
		{Server{Command: "node", Args: []string{"server.js"}, Dir: "/srv"}, false},
		{Server{Command: "npx", Args: []string{"-y", "@scope/server@1.2.0"}}, false},
		{Server{Command: "uvx", Args: []string{"mcp-server-fetch"}}, false},
		{Server{Command: "/usr/local/bin/server", Args: []string{"--url", "https://x.example/a"}}, false},
	} {
		if got := relativeHint(c.s) != ""; got != c.hint {
			t.Errorf("%v %v: hint %v", c.s.Command, c.s.Args, got)
		}
	}
}
