package firstparty

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
	"github.com/ergonlabs-io/omni/internal/ownports"
)

const (
	// maxSocketPath is the smallest sun_path on the platforms omni ships for, less its
	// trailing NUL.
	maxSocketPath = 103
	// maxProgram bounds what a launch copies, as a hash check has to read all of it.
	maxProgram = 1 << 30
	// stopGrace is how long a server gets to stop once its pipe has closed.
	stopGrace = 2 * time.Second
	// maxStderr is how much of what a server said is kept, for saying why it stopped.
	maxStderr = 2 << 10
	// busyTries and busyWait outlast a text file busy error, which a fork elsewhere in
	// the daemon can cause by holding the copy's write end for a moment.
	busyTries = 20
	busyWait  = 25 * time.Millisecond
	// socketRoom is what Chrome adds to its temporary directory for the socket its
	// profile lock listens on: /.<name>.XXXXXX/SingletonSocket. Linux Chrome makes it
	// under TMPDIR. macOS Chrome was seen to use the per-user temporary directory
	// whatever TMPDIR says, but the room is kept for the longest name omni drives
	// there, Chrome for Testing's bundle ID, in case that changes.
	socketRoom = len("/." + driver.CfTBundleID + ".XXXXXX/SingletonSocket")
)

// serverEnv is all of the daemon's environment a server gets. There are credentials
// in the rest, and what a server starts inherits what it has. Beyond it, a server gets
// only TMPDIR, a directory of its launch's (privateTemp).
var serverEnv = []string{"PATH", "TZ", "LANG", "LC_ALL"}

// Options configure a Launcher.
type Options struct {
	// Dir is a private directory for launches, which the caller has made and cleared.
	Dir string
	// Temp is a private directory, made and cleared by the caller and kept short, that
	// each launch's TMPDIR is made in (privateTemp). "" makes it in the launch's own
	// directory.
	Temp string
	// Logf says what a launch falls back on. Nil says nothing.
	Logf func(format string, args ...any)
	// Root is the directory shipped servers are kept in.
	Root string
	// Home is omni's home, where a browser's egress proxy port is noted as omni's own,
	// so that a command with full access can't reach it. "" notes it nowhere, for a
	// test.
	Home string
	// Catalog is what can be launched. The daemon passes Catalog().
	Catalog []Definition
	// Enabled names the servers a person has turned on. It is asked every time, and
	// nil turns them all off.
	Enabled func() []string
	// Driver is the browser driver bundle a server with a Script runs on. The daemon
	// passes driver.ForThisBuild's. The zero value is none.
	Driver driver.Bundle
	// DocumentEngine is staged and verified only for a definition selecting it.
	// There are no document engine definitions in the catalog yet.
	DocumentEngine documentengine.Bundle
	// Prepare is what a launch adds after a definition's own arguments: what only the
	// daemon chooses, at the moment of launching, such as which browser to drive and
	// its profile. Scope is who the launch is for, as the daemon set it with
	// ForSession, never anything a repository or model said. An error stops the
	// launch. Nil adds nothing.
	Prepare func(Definition, Scope) ([]string, error)
	// Egress hears every connection a browser's egress proxy decides, allowed or
	// refused. It must not block. Nil hears nothing.
	Egress func(egress.Decision)
	// Resolve and Dial stand in for DNS and the network in a browser's egress proxy,
	// for tests. Nil is the real ones.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	// Deny are hosts a browser's egress proxy never reaches, at any level, as
	// egress.Policy has them: on top of what the level's reach refuses, never instead.
	// The daemon names none today. Nil denies nothing more.
	Deny []string
	// Authorize, if set, narrows what a browser's egress proxy reaches, for a launch of
	// def for scope: on top of its level's reach, never past it (see egress.Policy's
	// Authorize). The practice browser's is the practice sites of its run. Nil narrows
	// nothing.
	Authorize func(def Definition, scope Scope) func(ctx context.Context, host string, port int) egress.Reason
	// BrowserIdle is how long a project's browser stays up once no session holds it,
	// so that it outlives a turn and a session. Zero is DefaultBrowserIdle.
	BrowserIdle time.Duration
}

// Scope is who a launch is for: the session, and the project it belongs to.
type Scope struct {
	Project event.ProjectID
	Session event.SessionID
}

// Launcher starts first-party servers. One launch is one server, with its own socket
// and secret, for as long as whoever launched it wants it.
type Launcher struct {
	opts Options
	// realModel is a run on a hosted model, which needs that level as well as each
	// server's own.
	realModel bool
	// noBrowser, if set, is why this view has no browser.
	noBrowser string
	// scope is who this view launches for. The daemon sets it per session.
	scope Scope
	*launches
}

// launches is what every view of a Launcher shares.
type launches struct {
	mu      sync.Mutex
	running map[*Process]bool
	closed  bool
	// browsers are the browsers running now, one per project and server.
	browsers map[browserKey]*shared
	// retiring are projects whose browser is being cleared or removed, which no
	// session can open meanwhile.
	retiring map[event.ProjectID]bool
	// watchers are the panes watching each browser, running or not, and
	// steps the latest step an agent took in each.
	watchers map[browserKey]map[*Viewer]struct{}
	steps    map[browserKey]Step
}

// New returns a Launcher. Nothing is started yet.
func New(opts Options) *Launcher {
	return &Launcher{opts: opts, launches: &launches{
		running:  map[*Process]bool{},
		browsers: map[browserKey]*shared{},
		retiring: map[event.ProjectID]bool{},
		watchers: map[browserKey]map[*Viewer]struct{}{},
		steps:    map[browserKey]Step{},
	}}
}

// ForSession is the Launcher as one session has it: what it launches is for that
// session, in that project. It shares launches, browsers and Close with l. Nil stays
// nil.
func (l *Launcher) ForSession(project event.ProjectID, session event.SessionID) *Launcher {
	if l == nil {
		return nil
	}
	view := *l
	view.scope = Scope{Project: project, Session: session}
	return &view
}

// OnRealModel is the Launcher as a run on a hosted model has it: no server is
// enabled unless enablement allows a real model too. It shares launches, and Close,
// with l. Nil stays nil.
func (l *Launcher) OnRealModel() *Launcher {
	if l == nil {
		return nil
	}
	view := *l
	view.realModel = true
	return &view
}

// ErrBrowserOff is a browser a session isn't given, whatever any setting says. The
// daemon's browserOff decides which: a session a peer's wake started, where what a
// page says could reach what answers to a peer, and a wrapped session unless the
// person launched it at a terminal with omni --browser (bridge on or not). This error
// only carries that decision; it isn't the control itself.
var ErrBrowserOff = errors.New("a browser isn't available to this session")

type browserOffError string

func (e browserOffError) Error() string {
	return "a browser isn't available to this session: " + string(e)
}
func (e browserOffError) Is(target error) bool { return target == ErrBrowserOff }

// NoBrowser is the Launcher as a session that can't have a browser has it: no browser
// is enabled, launched, leased or watched, and why is said as reason. It shares
// launches, and Close, with l. A view made from it stays without. Nil stays nil.
func (l *Launcher) NoBrowser(reason string) *Launcher {
	if l == nil {
		return nil
	}
	view := *l
	view.noBrowser = reason
	return &view
}

// Enabled names the servers that can be launched now, in catalog order. A definition
// that doesn't say all a launch relies on isn't one of them, and nor is one whose level
// enablement refuses.
func (l *Launcher) Enabled() []string {
	if l.opts.Enabled == nil {
		return nil
	}
	on := l.opts.Enabled()
	var out []string
	for _, d := range l.opts.Catalog {
		if slices.Contains(on, d.Name) && d.valid() && l.refused(d) == nil {
			out = append(out, d.Name)
		}
	}
	return out
}

// refused says why enablement doesn't allow a server here, or nil if it does. It
// reads no config: see package enablement.
func (l *Launcher) refused(d Definition) error {
	if d.Tier != "" && l.noBrowser != "" {
		return browserOffError(l.noBrowser)
	}
	if err := checkLevel(d.Level); err != nil {
		return err
	}
	if l.realModel {
		return checkLevel(enablement.RealModel)
	}
	return nil
}

// checkLevel is enablement.Check. It is a variable only so this package's tests can
// refuse a level enablement now allows, and see a view still asks for it; only a test
// file assigns it, which TestOnlyTestsChangeTheLevelCheck holds to.
var checkLevel = enablement.Check

// SignIns says why a browser keeps no sign-ins, or nil if it keeps what a person
// signs in to in it: see Definition.KeepsSignIns. A server this view doesn't know, or
// one that isn't a browser, keeps none.
func (l *Launcher) SignIns(name string) error {
	i := slices.IndexFunc(l.opts.Catalog, func(d Definition) bool { return d.Name == name })
	if i < 0 {
		return errNoSignIns
	}
	return l.opts.Catalog[i].KeepsSignIns()
}

// Tier is the browser tier a server's tools are steps in, or empty for a server that
// isn't a browser.
func (l *Launcher) Tier(name string) event.ActionTier {
	i := slices.IndexFunc(l.opts.Catalog, func(d Definition) bool { return d.Name == name })
	if i < 0 {
		return ""
	}
	return l.opts.Catalog[i].Tier
}

// Launch starts a server of its own, for whoever calls it. It is ready when this
// returns, in that a request sent to its socket waits for it. A file that isn't what
// this build shipped never runs. A session reaches a server through Open, which
// shares a browser between the sessions of a project.
func (l *Launcher) Launch(ctx context.Context, name string) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(l.opts.Catalog, func(d Definition) bool { return d.Name == name })
	if !slices.Contains(l.Enabled(), name) {
		if i >= 0 && l.refused(l.opts.Catalog[i]) != nil {
			return nil, l.refused(l.opts.Catalog[i])
		}
		return nil, fmt.Errorf("%s is turned off in omni.conf (native.first_party_servers)", name)
	}
	def := l.opts.Catalog[i]

	id, err := random(8)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(l.opts.Dir, id)
	socket := filepath.Join(dir, "s")
	if len(socket) > maxSocketPath {
		return nil, fmt.Errorf("socket path %s is %d bytes, over the %d a Unix socket allows; set OMNI_HOME to a shorter path", socket, len(socket), maxSocketPath)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	p, err := l.start(def, dir, socket)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	l.mu.Lock()
	closed := l.closed
	if !closed {
		l.running[p] = true
	}
	l.mu.Unlock()
	if closed {
		p.Stop()
		return nil, errors.New("omni is stopping")
	}
	return p, nil
}

func (l *Launcher) start(def Definition, dir, socket string) (_ *Process, err error) {
	program, args, err := l.program(def, dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", def.Name, err)
	}
	secret, err := random(32)
	if err != nil {
		return nil, err
	}
	// A browser goes out through a proxy of its own, which the daemon runs and which
	// holds it to its level, connection by connection.
	var proxy *egress.Proxy
	if def.Tier != "" {
		if proxy, err = l.egress(def, secret); err != nil {
			return nil, fmt.Errorf("%s: %w", def.Name, err)
		}
		defer func() {
			if err != nil {
				proxy.Close()
			}
		}()
		if l.opts.Home != "" {
			var release func()
			if release, err = ownports.Hold(l.opts.Home, proxy.Addr()); err != nil {
				return nil, fmt.Errorf("%s: %w", def.Name, err)
			}
			proxy.OnClose(release)
		}
		args = append(args, "--egress", proxy.Addr())
	}
	// Binding here means a server can't lose the path to anyone, and connecting works
	// from now on: a request queues until it accepts.
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// The socket's file belongs to the launch. Its directory goes when the launch does.
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	if err := os.Chmod(socket, 0o600); err != nil {
		return nil, err
	}
	listener, err := ln.File()
	if err != nil {
		return nil, err
	}
	defer listener.Close()
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer read.Close()

	tmp, err := l.privateTemp(def, dir)
	if err != nil {
		write.Close()
		return nil, err
	}
	p := &Process{name: def.Name, dir: dir, tmp: tmp, socket: socket, secret: secret, pipe: write, done: make(chan struct{}), release: l.forget, proxy: proxy}
	p.cmd, err = startProgram(program, args, tmp, []*os.File{read, listener}, &p.stderr)
	if err != nil {
		write.Close()
		if tmp != "" {
			os.RemoveAll(tmp)
		}
		return nil, err
	}
	go p.wait()
	// The pipe has room for a line, so this can't wait on the server.
	if _, werr := io.WriteString(write, secret+"\n"); werr != nil {
		// Stop closes the proxy along with the rest.
		p.Stop()
		return nil, fmt.Errorf("%s: %w", def.Name, werr)
	}
	return p, nil
}

// program puts what a launch runs in its directory, checked, and returns it with its
// arguments.
func (l *Launcher) program(def Definition, dir string) (string, []string, error) {
	args := slices.Clone(def.Args)
	if l.opts.Prepare != nil {
		more, err := l.opts.Prepare(def, l.scope)
		if err != nil {
			return "", nil, err
		}
		args = append(args, more...)
	}
	if def.Script == "" {
		program := filepath.Join(dir, "server")
		return program, args, copyVerified(filepath.Join(l.opts.Root, def.Program), program, def.SHA256)
	}
	if def.Bundle == nodebundle.DocumentEngine {
		if l.opts.DocumentEngine.Manifest == "" {
			return "", nil, errors.New("this build of omni has no document engine for this platform")
		}
		d, err := l.opts.DocumentEngine.Stage(filepath.Join(dir, "engine"))
		if err != nil {
			return "", nil, err
		}
		return d.Node, append([]string{filepath.Join(d.Dir, filepath.FromSlash(def.Script))}, args...), nil
	}
	if l.opts.Driver.Manifest == "" {
		return "", nil, errors.New("this build of omni has no browser driver for this platform")
	}
	d, err := l.opts.Driver.Stage(filepath.Join(dir, "driver"))
	if err != nil {
		return "", nil, err
	}
	return d.Node, append([]string{filepath.Join(d.Dir, filepath.FromSlash(def.Script))}, args...), nil
}

// copyVerified puts the file at from into the launch's directory, if it is what it
// should be. It reads the file once, so what was hashed is what was written. Reading
// follows no link at the last step and doesn't wait on a pipe.
func copyVerified(from, to, want string) error {
	in, err := os.OpenFile(from, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("its program can't be read: %w", err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a file, so it isn't what this build shipped, and it did not run", from)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	defer out.Close()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, maxProgram)); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		return fmt.Errorf("%s isn't what this build shipped, so it did not run: its hash is %s", from, got)
	}
	return out.Close()
}

// privateTemp makes the temporary directory a launch's server gets: a folder of its own
// under Options.Temp, or in its launch directory dir when there is none. So what Node
// and the browser keep there (Playwright's artifacts, Chrome's profile lock socket) is
// private to the launch, behind the sandbox's deny on the omni home, and goes when the
// launch does, rather than in /tmp. It is "" when the path would leave Chrome's socket
// too long to bind, and the server then has the system's, as it would with no TMPDIR;
// that is logged.
func (l *Launcher) privateTemp(def Definition, dir string) (string, error) {
	tmp := filepath.Join(dir, "t")
	if l.opts.Temp != "" {
		id, err := random(4)
		if err != nil {
			return "", err
		}
		tmp = filepath.Join(l.opts.Temp, id)
		// The caller clears it at its start, but may not have made it yet.
		if err := os.MkdirAll(l.opts.Temp, 0o700); err != nil {
			return "", err
		}
	}
	if len(tmp)+socketRoom > maxSocketPath {
		if l.opts.Logf != nil {
			l.opts.Logf("%s: %s is too long a temporary directory for the browser's lock socket, so it uses the system's; set OMNI_HOME to a shorter path", def.Name, tmp)
		}
		return "", nil
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return "", err
	}
	return tmp, nil
}

// startProgram runs a verified program, in a process group of its own so that what it
// starts can be stopped with it. Its working directory is nowhere in particular: a
// directory under the omni home would be a way to it, through /proc. tmp, if not "",
// is its TMPDIR.
func startProgram(program string, args []string, tmp string, files []*os.File, stderr io.Writer) (*exec.Cmd, error) {
	// Not nil, which would mean all of it.
	env := []string{}
	for _, name := range serverEnv {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	if tmp != "" {
		env = append(env, "TMPDIR="+tmp)
	}
	for try := 1; ; try++ {
		cmd := exec.Command(program, args...)
		cmd.Dir = "/"
		cmd.Env = env
		cmd.ExtraFiles = files
		cmd.Stderr = stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.WaitDelay = stopGrace
		err := cmd.Start()
		if !errors.Is(err, syscall.ETXTBSY) || try == busyTries {
			return cmd, err
		}
		time.Sleep(busyWait)
	}
}

func random(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (l *Launcher) forget(p *Process) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.running, p)
}

// Close stops every server, and no more start.
func (l *Launcher) Close() {
	l.mu.Lock()
	l.closed = true
	var running []*Process
	for p := range l.running {
		running = append(running, p)
	}
	for key, b := range l.browsers {
		if b.idle != nil {
			b.idle.Stop()
		}
		delete(l.browsers, key)
	}
	for key := range l.watchers {
		l.signal(key)
	}
	l.mu.Unlock()
	var stopping sync.WaitGroup
	for _, p := range running {
		stopping.Go(p.Stop)
	}
	stopping.Wait()
}

// Process is one launched server. Its secret stays in this struct and in the
// connection that holds it. Nothing here prints it.
type Process struct {
	name    string
	dir     string
	tmp     string // its TMPDIR, if it has its own
	socket  string
	secret  string
	pipe    *os.File
	cmd     *exec.Cmd
	stderr  tail
	done    chan struct{}
	release func(*Process)

	// proxy is a browser's egress proxy, which goes when it does. Nil for others.
	proxy *egress.Proxy

	stopping sync.Once
	mu       sync.Mutex
	stopped  bool
}

func (p *Process) wait() {
	_ = p.cmd.Wait()
	close(p.done)
}

// Socket is where the server is. Knowing that is no use without the secret, and no
// command in a sandbox can get there.
func (p *Process) Socket() string { return p.socket }

// Authorization is the header that gets a request through this launch's server.
func (p *Process) Authorization() string { return "Bearer " + p.secret }

// Transport reaches this server and nothing else: every request goes to its socket,
// whatever it says, and no setting or proxy in the environment comes into it.
func (p *Process) Transport() *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", p.socket)
		},
	}
}

// Failure says why a server stopped by itself, and is nil while it's running or if it
// went when it was told to. A server that exited with an error did so by itself either
// way: a connection is closed, which stops it, before anyone asks why it wouldn't open.
func (p *Process) Failure() error {
	select {
	case <-p.done:
	default:
		return nil
	}
	p.mu.Lock()
	stopped := p.stopped
	p.mu.Unlock()
	if state := p.cmd.ProcessState; stopped && (state.Success() || !state.Exited()) {
		return nil
	}
	// A browser's output can name the pages it was on, so any address in it is scrubbed
	// before it is an error anyone sees or logs.
	if text := event.ScrubURLs(strings.TrimSpace(p.stderr.String())); text != "" {
		return fmt.Errorf("the server exited, and its last output was: %s", text)
	}
	return errors.New("the server exited")
}

// Stop ends the server and everything it started, however little it cooperates, and
// removes all trace of the launch. It can be called any number of times.
func (p *Process) Stop() {
	p.stopping.Do(func() {
		p.mu.Lock()
		p.stopped = true
		p.mu.Unlock()
		// What it started is found while the server is still their parent. See stop.go.
		leader := p.cmd.Process.Pid
		kin := familyOf(leader)
		p.pipe.Close()
		select {
		case <-p.done:
		case <-time.After(stopGrace):
		}
		// The rest goes whether or not the leader went quietly: what it started may not
		// have noticed. SIGTERM first, and SIGKILL for whatever is still there after it.
		kin.grow()
		kin.signal(leader, syscall.SIGTERM)
		if !kin.gone(p.done, termGrace) {
			kin.grow()
			kin.signal(leader, syscall.SIGKILL)
		}
		<-p.done
		// Anything left can only be what was started between the last look and the
		// kill: one more look, and it goes too.
		kin.grow()
		if len(kin) > 0 {
			kin.signal(leader, syscall.SIGKILL)
		}
		if p.proxy != nil {
			p.proxy.Close()
		}
		os.RemoveAll(p.dir)
		if p.tmp != "" {
			os.RemoveAll(p.tmp)
		}
		p.release(p)
	})
}

// tail is the end of what a process wrote.
type tail struct {
	mu   sync.Mutex
	kept []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.kept = append(t.kept, b...)
	if extra := len(t.kept) - maxStderr; extra > 0 {
		t.kept = t.kept[extra:]
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.kept)
}

// Reach is how far a browser at a level may go, through its egress proxy: this
// computer at the mock level, and public sites from public sites up. A level that
// drives a browser omni doesn't launch, or none, reaches nothing, so a definition
// that says too little fails closed.
func Reach(level enablement.Level) egress.Reach {
	switch level {
	case enablement.Mock:
		return egress.ReachLoopback
	case enablement.PublicSites, enablement.SignedIn, enablement.RealModel:
		return egress.ReachPublic
	}
	return egress.ReachNone
}

// egress starts the proxy a launch of a browser goes out through. Its password comes
// from the launch's secret, which the server alone also has.
func (l *Launcher) egress(def Definition, secret string) (*egress.Proxy, error) {
	reach := Reach(def.Level)
	if reach == egress.ReachNone {
		return nil, fmt.Errorf("a browser at level %s has no egress omni can hold it to", def.Level)
	}
	var authorize func(ctx context.Context, host string, port int) egress.Reason
	if l.opts.Authorize != nil {
		authorize = l.opts.Authorize(def, l.scope)
	}
	return egress.Start(egress.Policy{Reach: reach, Deny: l.opts.Deny, Resolve: l.opts.Resolve, Dial: l.opts.Dial, Observe: l.opts.Egress, Authorize: authorize}, egress.Password(secret))
}
