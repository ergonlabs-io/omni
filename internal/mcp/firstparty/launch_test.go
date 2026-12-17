package firstparty_test

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
)

const (
	// orphanFlag is a daemon that launches a server and waits to be killed.
	orphanFlag = "--first-party-orphan"
	name       = "omni.fake"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		// Run as a driver bundle's Node, the first argument is the server's script.
		if filepath.Base(os.Args[1]) == driverScript {
			firstpartytest.ServeFake(os.Args[2:])
			return
		}
		switch os.Args[1] {
		case firstpartytest.FakeFlag:
			firstpartytest.ServeFake(os.Args[2:])
			return
		case orphanFlag:
			orphan(os.Args[2:])
			return
		case reachFlag:
			reach(os.Args[2], os.Args[3])
			return
		}
	}
	os.Exit(m.Run())
}

func orphan(args []string) {
	def := firstparty.Definition{Name: name, Program: strings.TrimPrefix(name, firstparty.Prefix), SHA256: args[2], Args: append([]string{firstpartytest.FakeFlag}, args[3:]...), Level: enablement.Mock}
	l := firstparty.New(firstparty.Options{Dir: args[0], Root: args[1], Catalog: []firstparty.Definition{def}, Enabled: func() []string { return []string{name} }})
	if _, err := l.Launch(context.Background(), name); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// sleep: the orphan has to stay up until the test kills it
	time.Sleep(time.Hour)
}

// rig is a fake omni home.
type rig struct {
	home, dir, temp, root string
	on                    atomic.Pointer[[]string]
}

func newRig(t *testing.T) *rig {
	t.Helper()
	// A Unix socket's path has to be short, and t.TempDir's isn't.
	home, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if home, err = filepath.EvalSymlinks(home); err != nil {
		t.Fatal(err)
	}
	r := &rig{home: home, dir: filepath.Join(home, "run", "mcp"), temp: filepath.Join(home, "t"), root: filepath.Join(home, "servers")}
	for _, dir := range []string{r.dir, r.temp, r.root} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.on.Store(&[]string{name})
	return r
}

func (r *rig) launcher(t *testing.T, defs ...firstparty.Definition) *firstparty.Launcher {
	t.Helper()
	l := firstparty.New(firstparty.Options{Dir: r.dir, Temp: r.temp, Root: r.root, Catalog: defs, Enabled: func() []string { return *r.on.Load() }})
	t.Cleanup(l.Close)
	return l
}

func (r *rig) launch(t *testing.T, l *firstparty.Launcher) *firstparty.Process {
	t.Helper()
	p, err := l.Launch(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	return p
}

// empty fails if a launch left anything behind.
func (r *rig) empty(t *testing.T) {
	t.Helper()
	left, err := os.ReadDir(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("left in %s: %v", r.dir, left)
	}
	if left, _ := os.ReadDir(r.temp); len(left) != 0 {
		t.Errorf("left in %s: %v", r.temp, left)
	}
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	// sleep: deadline-bounded poll on another process's state
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func readPid(t *testing.T, path string) int {
	t.Helper()
	var pid int
	eventually(t, "the pid in "+path, func() bool {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(string(data))
		return err == nil
	})
	return pid
}

func TestALaunchedServerAnswersItsOwnSecretAndNothingElse(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	first := r.launch(t, l)
	second := r.launch(t, l)

	firstpartytest.Refuses(t, first, second.Authorization())
	firstpartytest.Refuses(t, second, first.Authorization())
	if first.Authorization() == second.Authorization() {
		t.Error("two launches share a secret")
	}
	if first.Socket() == second.Socket() {
		t.Error("two launches share a socket")
	}
}

func TestASecretEndsWithItsLaunch(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	old := r.launch(t, l)
	stale := old.Authorization()
	old.Stop()
	next := r.launch(t, l)
	firstpartytest.Refuses(t, next, stale)
}

func TestALaunchIsPrivate(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	p := r.launch(t, l)

	if !strings.HasPrefix(p.Socket(), r.dir+string(filepath.Separator)) {
		t.Errorf("socket at %s", p.Socket())
	}
	for path, want := range map[string]os.FileMode{filepath.Dir(p.Socket()): 0o700, p.Socket(): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %o", path, info.Mode().Perm())
		}
	}
	if p.Transport().Proxy != nil {
		t.Error("a proxy in the environment would get the secret")
	}
}

// What a server inherits is what everything it starts inherits, and in the browser's
// case that is a lot of other people's code.
func TestASecretOrCredentialIsNotInWhatAServerInherits(t *testing.T) {
	r := newRig(t)
	t.Setenv("ANTHROPIC_API_KEY", "sk-fake")
	t.Setenv("OMNI_HOME", r.home)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	p := r.launch(t, l)
	secret := strings.TrimPrefix(p.Authorization(), "Bearer ")

	got := firstpartytest.Whoami(t, p)
	all := strings.Join(slices.Concat(got.Env, got.Args), "\n")
	for _, kept := range []string{secret, "sk-fake", "OMNI_HOME"} {
		if strings.Contains(all, kept) {
			t.Errorf("%s reached the server", kept)
		}
	}
	if got.Dir != "/" {
		t.Errorf("it runs in %s", got.Dir)
	}
	for _, v := range got.Env {
		key, _, _ := strings.Cut(v, "=")
		if !slices.Contains([]string{"PATH", "TZ", "LANG", "LC_ALL", "TMPDIR"}, key) {
			t.Errorf("%s reached the server", key)
		}
	}
}

// tmpdirOf is the TMPDIR a server was given, or "".
func tmpdirOf(t *testing.T, p *firstparty.Process) string {
	t.Helper()
	var tmp []string
	for _, v := range firstpartytest.Whoami(t, p).Env {
		if value, ok := strings.CutPrefix(v, "TMPDIR="); ok {
			tmp = append(tmp, value)
		}
	}
	if len(tmp) > 1 {
		t.Fatalf("TMPDIR %v", tmp)
	}
	if len(tmp) == 0 {
		return ""
	}
	return tmp[0]
}

// A server's temporary files are its launch's: TMPDIR is a private directory under
// the short folder the caller gave, not /tmp, and it goes when the launch does.
func TestAServersTemporaryDirectoryIsItsLaunchs(t *testing.T) {
	r := newRig(t)
	t.Setenv("TMPDIR", "/tmp")
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	p := r.launch(t, l)
	tmp := tmpdirOf(t, p)
	if tmp == "" || filepath.Dir(tmp) != r.temp {
		t.Fatalf("TMPDIR %q, want one in %s", tmp, r.temp)
	}
	info, err := os.Stat(tmp)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("%s: %v %v", tmp, info, err)
	}
	p.Stop()
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("%s outlived its launch: %v", tmp, err)
	}
}

// A temporary directory too long for Chrome's profile lock socket under it isn't
// given: the server keeps the system's, rather than a browser that can't start, and
// the launcher says so.
func TestATooLongTempKeepsTheSystemsAndSaysSo(t *testing.T) {
	r := newRig(t)
	long := filepath.Join(r.home, strings.Repeat("d", firstparty.MaxSocketPath))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	var said atomic.Int32
	l := firstparty.New(firstparty.Options{Dir: r.dir, Temp: long, Root: r.root, Catalog: []firstparty.Definition{firstpartytest.Install(t, r.root, name)},
		Enabled: func() []string { return *r.on.Load() }, Logf: func(string, ...any) { said.Add(1) }})
	t.Cleanup(l.Close)
	p := r.launch(t, l)
	if tmp := tmpdirOf(t, p); tmp != "" {
		t.Errorf("TMPDIR %q", tmp)
	}
	if said.Load() != 1 {
		t.Errorf("said %d times", said.Load())
	}
	if left, _ := os.ReadDir(long); len(left) != 0 {
		t.Errorf("made a directory it doesn't hand out: %v", left)
	}
}

// Chrome for Testing's lock socket under the omni home's default launch temp fits.
func TestTheDefaultTempLeavesRoomForChromesSocket(t *testing.T) {
	temp := "/Users/" + strings.Repeat("u", 12) + "/.omni/run/t/01234567"
	socket := temp + "/." + driver.CfTBundleID + ".XXXXXX/SingletonSocket"
	if len(socket) > firstparty.MaxSocketPath || len(temp)+firstparty.SocketRoom != len(socket) {
		t.Errorf("%s is %d bytes; room %d", socket, len(socket), firstparty.SocketRoom)
	}
}

// An empty list is not no list: to exec.Cmd, nil is the whole environment.
func TestAnEmptyEnvironmentStaysEmpty(t *testing.T) {
	r := newRig(t)
	t.Setenv("OMNI_FAKE_MARK", "seen")
	for _, key := range []string{"PATH", "TZ", "LANG", "LC_ALL"} {
		value, ok := os.LookupEnv(key)
		os.Unsetenv(key)
		if ok {
			t.Cleanup(func() { os.Setenv(key, value) })
		}
	}
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	got := firstpartytest.Whoami(t, r.launch(t, l))
	if len(got.Env) != 1 || !strings.HasPrefix(got.Env[0], "TMPDIR=") {
		t.Errorf("got %v, want only the launch's TMPDIR", got.Env)
	}
}

func TestOnlyWhatShippedRuns(t *testing.T) {
	other := []byte("#!/bin/sh\necho swapped\n")
	for name_, swap := range map[string]func(t *testing.T, path string){
		"another file": func(t *testing.T, path string) {
			if err := os.WriteFile(path, other, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"one byte more": func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.Write([]byte{0}); err != nil {
				t.Fatal(err)
			}
		},
		"one bit off": func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			b := make([]byte, 1)
			if _, err := f.ReadAt(b, 1000); err != nil {
				t.Fatal(err)
			}
			b[0] ^= 1
			if _, err := f.WriteAt(b, 1000); err != nil {
				t.Fatal(err)
			}
		},
		"nothing in it": func(t *testing.T, path string) {
			if err := os.Truncate(path, 0); err != nil {
				t.Fatal(err)
			}
		},
		"gone": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		},
		// Even to the right bytes. A link is someone having been here.
		"a link": func(t *testing.T, path string) {
			if err := os.Rename(path, path+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+".real", path); err != nil {
				t.Fatal(err)
			}
		},
		// Opening one of these for reading waits for a writer, for ever.
		"a pipe": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a directory": func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name_, func(t *testing.T) {
			r := newRig(t)
			started := filepath.Join(r.home, "started")
			def := firstpartytest.Install(t, r.root, name, "started="+started)
			swap(t, filepath.Join(r.root, def.Program))
			l := r.launcher(t, def)

			done := make(chan error, 1)
			go func() {
				p, err := l.Launch(context.Background(), name)
				if err == nil {
					p.Stop()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("it launched")
				}
				if !strings.Contains(err.Error(), name) {
					t.Errorf("that doesn't say which server: %v", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("still waiting on it")
			}
			if _, err := os.Stat(started); err == nil {
				t.Error("what was there ran")
			}
			r.empty(t)
		})
	}
}

// Nothing is remembered about a file, so it is as good as its last check.
func TestAFileSwappedBetweenLaunchesDoesNotRun(t *testing.T) {
	r := newRig(t)
	def := firstpartytest.Install(t, r.root, name)
	l := r.launcher(t, def)
	r.launch(t, l).Stop()
	if err := os.WriteFile(filepath.Join(r.root, def.Program), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Launch(context.Background(), name); err == nil {
		t.Fatal("it launched")
	}
}

// The check and the run are of the same bytes, so changing the shipped file once it
// has been read does nothing, and swapping it while a server runs doesn't reach that
// server.
func TestWhatRunsIsTheCopyThatWasChecked(t *testing.T) {
	r := newRig(t)
	def := firstpartytest.Install(t, r.root, name)
	l := r.launcher(t, def)
	p := r.launch(t, l)
	got := firstpartytest.Whoami(t, p)
	if filepath.Dir(got.Executable) != filepath.Dir(p.Socket()) {
		t.Errorf("it runs from %s, not the launch's own directory %s", got.Executable, filepath.Dir(p.Socket()))
	}
	if err := os.WriteFile(filepath.Join(r.root, def.Program), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	firstpartytest.Whoami(t, p)
	info, err := os.Stat(got.Executable)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Errorf("the copy has mode %o", info.Mode().Perm())
	}
}

func TestADefinitionThatSaysTooLittleIsNotOnOffer(t *testing.T) {
	r := newRig(t)
	good := firstpartytest.Install(t, r.root, name)
	for why, change := range map[string]func(*firstparty.Definition){
		"no hash":          func(d *firstparty.Definition) { d.SHA256 = "" },
		"short hash":       func(d *firstparty.Definition) { d.SHA256 = d.SHA256[:40] },
		"hash in capitals": func(d *firstparty.Definition) { d.SHA256 = strings.ToUpper(d.SHA256) },
		"no program":       func(d *firstparty.Definition) { d.Program = "" },
		"not a first-party name": func(d *firstparty.Definition) {
			d.Name = "browser"
			r.on.Store(&[]string{"browser"})
		},
	} {
		t.Run(why, func(t *testing.T) {
			def := good
			r.on.Store(&[]string{name})
			change(&def)
			l := r.launcher(t, def)
			if got := l.Enabled(); len(got) != 0 {
				t.Errorf("enabled: %v", got)
			}
			if _, err := l.Launch(context.Background(), def.Name); err == nil {
				t.Error("it launched")
			}
		})
	}
}

func TestOnlyWhatsTurnedOnStarts(t *testing.T) {
	r := newRig(t)
	started := filepath.Join(r.home, "started")
	def := firstpartytest.Install(t, r.root, name, "started="+started)

	for what, l := range map[string]*firstparty.Launcher{
		"nothing to ask": firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def}}),
		"turned off": firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def},
			Enabled: func() []string { return nil }}),
		"another name": firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def},
			Enabled: func() []string { return []string{"omni.other"} }}),
		"not in the catalog": firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root,
			Enabled: func() []string { return []string{name} }}),
	} {
		if _, err := l.Launch(context.Background(), name); err == nil {
			t.Errorf("%s: it launched", what)
		}
		if len(l.Enabled()) != 0 {
			t.Errorf("%s: it's on offer", what)
		}
	}
	if _, err := os.Stat(started); err == nil {
		t.Error("it ran")
	}
	r.empty(t)

	// Turning it off is noticed by the next launch.
	l := r.launcher(t, def)
	r.launch(t, l).Stop()
	r.on.Store(&[]string{})
	if _, err := l.Launch(context.Background(), name); err == nil {
		t.Error("it launched after being turned off")
	}
}

// A server is on offer only at a level enablement allows, whatever omni.conf turns on,
// and on a hosted model it needs that level too. A refusal says why in the person's
// words, and nothing runs. A hosted model is allowed now, so this refuses it while it
// shows a view on one asking for it, then shows it allowed.
func TestOnlyWhatEnablementAllowsStarts(t *testing.T) {
	r := newRig(t)
	allowRealModel := firstparty.RefuseForTest(t, enablement.RealModel)
	started := filepath.Join(r.home, "started")
	mock := firstpartytest.Install(t, r.root, name, "started="+started)
	on := func() []string { return []string{name} }

	for what, c := range map[string]struct {
		level enablement.Level
		real  bool
	}{
		"no level":         {level: 0},
		"signed-in sites":  {level: enablement.SignedIn},
		"computer use":     {level: enablement.ComputerUse},
		"on a real model":  {level: enablement.Mock, real: true},
		"public, and real": {level: enablement.PublicSites, real: true},
	} {
		def := mock
		def.Level = c.level
		l := firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def}, Enabled: on})
		if c.real {
			l = l.OnRealModel()
		}
		if len(l.Enabled()) != 0 {
			t.Errorf("%s: it's on offer", what)
		}
		_, err := l.Launch(context.Background(), name)
		if err == nil || !strings.Contains(err.Error(), "no setting") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := os.Stat(started); err == nil {
		t.Error("it ran")
	}
	r.empty(t)

	// The same server, at a level it's allowed, starts, and a view on a real model
	// shares what it started. Real websites are allowed, so a server at that level is
	// on offer too.
	public := mock
	public.Level = enablement.PublicSites
	if got := r.launcher(t, public).Enabled(); !slices.Equal(got, []string{name}) {
		t.Fatalf("public sites: %v", got)
	}
	l := r.launcher(t, mock)
	if got := l.Enabled(); !slices.Equal(got, []string{name}) {
		t.Fatalf("mock: %v", got)
	}
	r.launch(t, l).Stop()

	// With the real model level allowed, as it is, a view on a real model is offered
	// what its level allows and starts it, and still not a level that is refused.
	allowRealModel()
	for _, level := range []enablement.Level{enablement.Mock, enablement.PublicSites} {
		def := mock
		def.Level = level
		if got := r.launcher(t, def).OnRealModel().Enabled(); !slices.Equal(got, []string{name}) {
			t.Errorf("%s on a real model: %v", level, got)
		}
	}
	r.launch(t, r.launcher(t, mock).OnRealModel()).Stop()
	signedIn := mock
	signedIn.Level = enablement.SignedIn
	if _, err := r.launcher(t, signedIn).OnRealModel().Launch(context.Background(), name); err == nil || !strings.Contains(err.Error(), "no setting") {
		t.Errorf("signed-in sites on a real model: %v", err)
	}
	var none *firstparty.Launcher
	if none.OnRealModel() != nil {
		t.Error("nil isn't nil on a real model")
	}
}

func TestStopLeavesNothing(t *testing.T) {
	r := newRig(t)
	started := filepath.Join(r.home, "started")
	child := filepath.Join(r.home, "child")
	l := r.launcher(t, firstpartytest.Install(t, r.root, name, "started="+started, "child="+child))
	p := r.launch(t, l)
	server, kid := readPid(t, started), readPid(t, child)
	p.Stop()
	p.Stop()
	if firstpartytest.Alive(server) {
		t.Error("the server is still running")
	}
	eventually(t, "its child gone", func() bool { return !firstpartytest.Alive(kid) })
	r.empty(t)
}

func TestAServerThatWontStopIsStopped(t *testing.T) {
	r := newRig(t)
	started := filepath.Join(r.home, "started")
	l := r.launcher(t, firstpartytest.Install(t, r.root, name, "started="+started, "stubborn"))
	p := r.launch(t, l)
	server := readPid(t, started)
	p.Stop()
	if firstpartytest.Alive(server) {
		t.Error("the server is still running")
	}
	r.empty(t)
}

// A browser driver that ignores SIGTERM, and a Chrome it started in a process group of
// its own that ignores it too, both go, and within a few seconds: the pipe, then
// SIGTERM, then SIGKILL, to each group.
func TestStopReachesWhatTheServerStartedInAGroupOfItsOwn(t *testing.T) {
	r := newRig(t)
	started := filepath.Join(r.home, "started")
	detached := filepath.Join(r.home, "detached")
	l := r.launcher(t, firstpartytest.Install(t, r.root, name, "started="+started, "ignore-term", "detached="+detached, "stubborn"))
	p := r.launch(t, l)
	server, chrome := readPid(t, started), readPid(t, detached)
	// Only what this test started is ever signalled by hand, and only if it's left.
	t.Cleanup(func() {
		if firstpartytest.Alive(chrome) {
			_ = syscall.Kill(chrome, syscall.SIGKILL)
		}
	})
	began := time.Now()
	p.Stop()
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("stopping took %v", took)
	}
	if firstpartytest.Alive(server) {
		t.Error("the server is still running")
	}
	eventually(t, "the detached child gone", func() bool { return !firstpartytest.Alive(chrome) })
	r.empty(t)
}

// Nothing gets to clean up after a kill -9, and a server left running would be a
// browser with nobody in charge of it.
func TestAServerGoesWhenTheDaemonDies(t *testing.T) {
	r := newRig(t)
	started := filepath.Join(r.home, "started")
	def := firstpartytest.Install(t, r.root, name, "started="+started)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	daemon := newCommand(self, orphanFlag, r.dir, r.root, def.SHA256, "started="+started)
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { daemon.Process.Kill(); daemon.Wait() })
	server := readPid(t, started)
	if !firstpartytest.Alive(server) {
		t.Fatal("it isn't running to begin with")
	}
	if err := daemon.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	daemon.Wait()
	eventually(t, "the server gone", func() bool { return !firstpartytest.Alive(server) })
}

func TestAServerThatExitsSaysWhy(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name, "exit"))
	p := r.launch(t, l)
	eventually(t, "a failure", func() bool { return p.Failure() != nil })
	if err := p.Failure(); !strings.Contains(err.Error(), "no business running") {
		t.Errorf("got %v", err)
	}
	p.Stop()
	r.empty(t)
}

func TestAStoppedServerHasNotFailed(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	p := r.launch(t, l)
	if err := p.Failure(); err != nil {
		t.Errorf("running: %v", err)
	}
	p.Stop()
	if err := p.Failure(); err != nil {
		t.Errorf("stopped: %v", err)
	}
}

func TestCloseStopsEverythingAndNothingStartsAfter(t *testing.T) {
	r := newRig(t)
	started := filepath.Join(r.home, "started")
	l := r.launcher(t, firstpartytest.Install(t, r.root, name, "started="+started))
	r.launch(t, l)
	server := readPid(t, started)
	l.Close()
	if firstpartytest.Alive(server) {
		t.Error("the server is still running")
	}
	if _, err := l.Launch(context.Background(), name); err == nil {
		t.Error("it launched after Close")
	}
	r.empty(t)
}

func TestACancelledLaunchStartsNothing(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.Launch(ctx, name); err == nil {
		t.Error("it launched")
	}
	r.empty(t)
}

func TestAHomeTooDeepForASocketSaysSo(t *testing.T) {
	r := newRig(t)
	deep := filepath.Join(t.TempDir(), strings.Repeat("d", 100))
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	l := firstparty.New(firstparty.Options{Dir: deep, Root: r.root, Catalog: []firstparty.Definition{firstpartytest.Install(t, r.root, name)},
		Enabled: func() []string { return []string{name} }})
	if _, err := l.Launch(context.Background(), name); err == nil || !strings.Contains(err.Error(), "OMNI_HOME") {
		t.Errorf("got %v", err)
	}
}

// A blank secret would make "Bearer " a password, so a guard with one refuses the lot.
func TestGuardWithNoSecretAdmitsNobody(t *testing.T) {
	guard := firstparty.Guard("", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("let through") }))
	for _, auth := range []string{"", "Bearer ", "Bearer"} {
		req := httptest.NewRequest(http.MethodPost, firstparty.URL, nil)
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		guard.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%q: %d", auth, rec.Code)
		}
	}
}

// Sending it twice can't be a way of being read differently by two layers.
func TestGuardTakesOneHeader(t *testing.T) {
	secret := strings.Repeat("a", 64)
	guard := firstparty.Guard(secret, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("let through") }))
	req := httptest.NewRequest(http.MethodPost, firstparty.URL, nil)
	req.Header.Add("Authorization", "Bearer "+secret)
	req.Header.Add("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("got %d", rec.Code)
	}
}

func TestNamesAreReservedInAnyCase(t *testing.T) {
	for _, n := range []string{"omni.browser", "OMNI.browser", "Omni.Browser", "oMnI.x", "omni."} {
		if !firstparty.Reserved(n) {
			t.Errorf("%s isn't reserved", n)
		}
	}
	for _, n := range []string{"browser", "omni", "omni-browser", "my.omni.browser", ""} {
		if firstparty.Reserved(n) {
			t.Errorf("%s is reserved", n)
		}
	}
}

// Whatever ships has to be launchable under the rules above: an entry that says too
// little would be left out without a word.
func TestTheCatalogPinsEverything(t *testing.T) {
	hash := regexp.MustCompile(`^[0-9a-f]{64}$`)
	seen := map[string]bool{}
	for _, d := range firstparty.Catalog() {
		pinned := hash.MatchString(d.SHA256) && filepath.IsLocal(d.Program)
		// A server on the driver is pinned by the bundle's manifest, which has to hold it.
		if d.Script != "" {
			pinned = d.Program == "" && d.SHA256 == "" && fs.ValidPath(d.Script) && inBundle(t, d.Script)
		}
		if !firstparty.Reserved(d.Name) || !pinned || d.Level == 0 || seen[d.Name] {
			t.Errorf("%+v", d)
		}
		seen[d.Name] = true
	}
}

// inBundle reports whether the build puts a script in every bundle.
func inBundle(t *testing.T, script string) bool {
	t.Helper()
	_, err := fs.Stat(driver.Servers, script)
	return err == nil
}
