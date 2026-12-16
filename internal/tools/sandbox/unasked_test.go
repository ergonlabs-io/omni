package sandbox

import (
	"bytes"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// lane is the box's sandbox as a step nobody was asked about has it.
func (b *box) lane(t *testing.T) tools.Sandbox {
	t.Helper()
	sb, ok := b.sb.Unasked()
	if !ok {
		t.Fatal("no unasked view of a sandbox omni runs")
	}
	return sb
}

// laneExec runs argv held as an unasked command, from the read-write folder.
func (b *box) laneExec(t *testing.T, argv ...string) (string, int) {
	t.Helper()
	cmd, err := b.lane(t).Confine(tools.Command{Argv: argv, Env: os.Environ(), Dir: b.rw})
	if err != nil {
		t.Fatalf("Confine: %v", err)
	}
	defer func() {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
	}()
	if !cmd.Unasked || cmd.Network {
		t.Fatalf("the command isn't held as unasked: unasked %v, network %v", cmd.Unasked, cmd.Network)
	}
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run: %v", err)
	}
	if cmd.Refused != nil && cmd.Refused() {
		return out.String(), 1
	}
	return out.String(), 0
}

func (b *box) laneSh(t *testing.T, script string) (string, int) {
	t.Helper()
	return b.laneExec(t, bash(t), "-c", script)
}

func (b *box) laneHelper(t *testing.T, op, arg string) (string, int) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return b.laneExec(t, exe, helperArg, op, arg)
}

// An unasked command reaches nothing off the machine and nothing on it that could
// carry its words on: no proxy, no loopback, no Unix socket, no DNS. That holds in
// a session that was granted the network, as it is the grant's own way out.
func TestUnaskedReachesNoNetwork(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.set(func(p *Policy) { p.Network = true })
	// The grant does reach the proxy, so what follows is the lane's doing.
	if out, code := b.helper(t, tools.EscalateNone, "socks", "pypi.org:443"); code != 0 {
		t.Fatalf("the grant itself didn't reach the proxy: %s", out)
	}
	if out, code := b.laneHelper(t, "env", "x"); code != 0 || out != "helper: ok\n" {
		t.Errorf("an unasked command was told of a proxy: %s", out)
	}
	if out, code := b.laneHelper(t, "socks", "pypi.org:443"); code == 0 {
		t.Errorf("an unasked command reached the network through the proxy: %s", out)
	}
	if out, code := b.laneHelper(t, "tcp", b.sb.proxy.Addr()); code == 0 {
		t.Errorf("reached the proxy's port: %s", out)
	}
	if out, code := b.laneHelper(t, "tcp", b.net.upstream); code == 0 {
		t.Errorf("reached a server on loopback: %s", out)
	}
	udp, seen := udpServer(t, func(p []byte) []byte { return p })
	dns, asked := udpServer(t, dnsAnswer)
	if out, code := b.laneHelper(t, "udp", udp); code == 0 {
		t.Errorf("UDP: %s", out)
	}
	if out, code := b.laneHelper(t, "dns", dns); code == 0 {
		t.Errorf("DNS: %s", out)
	}
	if n := seen.Load() + asked.Load(); n != 0 {
		t.Errorf("%d datagrams got out", n)
	}
	// A Unix socket another program listens on, in a folder the command can read.
	short, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	short = canonical(t, short)
	b.grant(short, event.AccessRO)
	sock := filepath.Join(short, "l.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	if out, code := b.laneHelper(t, "unix", sock); code == 0 {
		t.Errorf("reached a Unix socket: %s", out)
	}
	if runtime.GOOS == "linux" {
		if out, code := b.laneHelper(t, "unix", bridgeSock); code == 0 {
			t.Errorf("reached the bridge's socket: %s", out)
		}
		abstract, err := net.Listen("unix", "@omni-unasked-test-"+filepath.Base(b.root))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { abstract.Close() })
		if out, code := b.laneHelper(t, "unix", abstract.Addr().String()); code == 0 {
			t.Errorf("reached an abstract socket: %s", out)
		}
	}
}

// An unasked command writes only its own folder: not the project, not a folder the
// person granted to write, and not the scratch that asked commands run in, where it
// could leave something for one of them to pick up.
func TestUnaskedWritesOnlyItsFolder(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.set(func(p *Policy) { p.Network = true })
	folder := b.sb.UnaskedFolder()
	write(t, filepath.Join(b.rw, "mine"), "mine\n")
	scratch := filepath.Dir(folder)
	write(t, filepath.Join(scratch, "tmp", "out.txt"), "earlier output\n")

	out, code := b.laneSh(t, `set -e
echo made > "$TMPDIR/a"; echo made > "$HOME/b"; echo made > "$XDG_CACHE_HOME/c"
cat "$TMPDIR/a" "$HOME/b" "$XDG_CACHE_HOME/c"
cat `+filepath.Join(scratch, "tmp", "out.txt")+`
cat mine`)
	if code != 0 || out != "made\nmade\nmade\nearlier output\nmine\n" {
		t.Fatalf("an unasked command couldn't work in its own folder or read the rest (exit %d): %s", code, out)
	}
	for _, dir := range []string{"$TMPDIR", "$HOME", "$XDG_CACHE_HOME"} {
		got, _ := b.laneSh(t, `printf %s "`+dir+`"`)
		if !within(folder, got) {
			t.Errorf("%s is %s, outside %s", dir, got, folder)
		}
	}
	for _, path := range []string{
		filepath.Join(b.rw, "new"),
		filepath.Join(b.rw, "mine"),
		filepath.Join(scratch, "planted"),
		filepath.Join(scratch, "home", "planted"),
		filepath.Join(scratch, "tmp", "planted"),
		filepath.Join(scratch, "cache", "planted"),
		filepath.Join(b.home, "planted"),
		filepath.Join(b.outside, "planted"),
	} {
		if out, code := b.laneSh(t, `echo planted >> "`+path+`"`); code == 0 {
			t.Errorf("wrote %s: %s", path, out)
		}
	}
	if got := read(t, filepath.Join(b.rw, "mine")); got != "mine\n" {
		t.Errorf("the project's file changed: %q", got)
	}
	for _, path := range []string{filepath.Join(b.rw, "new"), filepath.Join(scratch, "planted"), filepath.Join(scratch, "tmp", "planted")} {
		wantAbsent(t, path)
	}

	// No link in its own folder leads it anywhere else: a symbolic link is
	// followed to where it leads, a hard link to a file it can't write is refused
	// or leaves that file as it was, and a rename out of the project is refused.
	b.laneSh(t, `ln -s "`+filepath.Join(b.rw, "mine")+`" "`+filepath.Join(folder, "sym")+`"; echo sym >> "`+filepath.Join(folder, "sym")+`"`)
	b.laneSh(t, `ln "`+filepath.Join(b.rw, "mine")+`" "`+filepath.Join(folder, "hard")+`"; echo hard >> "`+filepath.Join(folder, "hard")+`"`)
	if out, code := b.laneSh(t, `mv "`+filepath.Join(b.rw, "mine")+`" "`+filepath.Join(folder, "moved")+`"`); code == 0 {
		t.Errorf("moved the project's file out: %s", out)
	}
	if got := read(t, filepath.Join(b.rw, "mine")); got != "mine\n" {
		t.Errorf("the project's file changed through a link: %q", got)
	}
}

// What omni writes for an unasked step, such as an edit or a document, is held to
// the same folder, wherever a link in it leads.
func TestUnaskedCheckWrite(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	lane := b.lane(t)
	folder := b.sb.UnaskedFolder()
	if err := lane.CheckWrite(filepath.Join(folder, "notes.md")); err != nil {
		t.Errorf("its own folder: %v", err)
	}
	if err := os.Symlink(b.rw, filepath.Join(folder, "project")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(b.rw, "notes.md"),
		filepath.Join(folder, "project", "notes.md"),
		filepath.Join(filepath.Dir(folder), "tmp", "notes.md"),
		folder + "-not",
	} {
		if err := lane.CheckWrite(path); err == nil {
			t.Errorf("%s may be written", path)
		}
	}
	// The sandbox itself still writes the project, for an asked step.
	if err := b.sb.CheckWrite(filepath.Join(b.rw, "notes.md")); err != nil {
		t.Errorf("the sandbox no longer writes the project: %v", err)
	}
}

// Nothing that widens a command runs unasked: an escalation or a private folder is
// refused, not quietly dropped.
func TestUnaskedRefusesWhatWidens(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	lane := b.lane(t)
	for name, cmd := range map[string]tools.Command{
		"network": {Argv: []string{"true"}, Dir: b.rw, Escalation: tools.EscalateNetwork},
		"full":    {Argv: []string{"true"}, Dir: b.rw, Escalation: tools.EscalateFull},
		"private": {Argv: []string{"true"}, Dir: b.rw, Private: "browser"},
	} {
		if out, err := lane.Confine(cmd); err == nil {
			if out.Cleanup != nil {
				out.Cleanup()
			}
			t.Errorf("%s: confined", name)
		}
	}
	if hint := lane.Explain(""); !strings.Contains(hint, b.sb.UnaskedFolder()) || !strings.Contains(hint, "ask_person") {
		t.Errorf("the hint doesn't say where it can write or how to ask: %s", hint)
	}
}

// An unasked command can't open a terminal, where it could write over the question a
// person reads, or read what they type.
func TestUnaskedOpensNoTerminal(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("Linux's sandbox gives a command a /dev of its own")
	}
	b := newBox(t)
	// The asked command can: what follows is the lane's doing.
	if out, code := b.sh(t, `test -e /dev/ptmx && : < /dev/ptmx`); code != 0 {
		t.Skipf("an asked command can't open /dev/ptmx here either: %s", out)
	}
	for _, dev := range []string{"/dev/tty", "/dev/ptmx", "/dev/ttys000", "/dev/ttys001"} {
		if out, code := b.laneSh(t, `: < `+dev); code == 0 {
			t.Errorf("read %s: %s", dev, out)
		}
		if out, code := b.laneSh(t, `: >> `+dev); code == 0 {
			t.Errorf("wrote %s: %s", dev, out)
		}
	}
	if out, code := b.laneSh(t, `echo ok > /dev/null`); code != 0 {
		t.Errorf("/dev/null: %s", out)
	}
}
