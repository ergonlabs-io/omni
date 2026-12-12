package skillrun

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// ErrOff is recorded skills turned off, which is the default: no practice browser, no
// skillrun session and no omni skill command.
var ErrOff = errors.New("recorded skills are off. A person turns them on with recorded_skills = true under [native] in omni.conf")

// Fixtures are the practice sites omni itself started: the only sites the practice
// browser reaches. A site is on loopback, on a port omni chose, and is one of these from
// Start to its Close.
type Fixtures struct {
	// Home is omni's home, where each site's port is noted as omni's own, so that a
	// command with full access can't reach it. "" notes it nowhere, for a test.
	Home string

	mu    sync.Mutex
	sites map[string]*Fixture // by origin
}

// Fixture is one practice site.
type Fixture struct {
	origin string
	srv    *http.Server
	ln     net.Listener
	owner  *Fixtures
	// release takes the port off omni's own. Under owner.mu.
	release func()
}

// Start serves h as a practice site on 127.0.0.1, on a port of its own.
func (f *Fixtures) Start(h http.Handler) (*Fixture, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	x := &Fixture{origin: "http://" + ln.Addr().String(), ln: ln, owner: f,
		srv: &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}}
	if f.Home != "" {
		if x.release, err = ownports.Hold(f.Home, ln.Addr().String()); err != nil {
			ln.Close()
			return nil, err
		}
	}
	f.mu.Lock()
	if f.sites == nil {
		f.sites = map[string]*Fixture{}
	}
	f.sites[x.origin] = x
	f.mu.Unlock()
	go func() { _ = x.srv.Serve(ln) }()
	return x, nil
}

// Origin is where the site is.
func (x *Fixture) Origin() string { return x.origin }

// Close stops the site, and the practice browser reaches it no more.
func (x *Fixture) Close() error {
	x.owner.mu.Lock()
	delete(x.owner.sites, x.origin)
	release := x.release
	x.release = nil
	x.owner.mu.Unlock()
	err := x.srv.Close()
	if release != nil {
		release()
	}
	return err
}

// Running reports whether origin is a practice site omni started and runs now.
func (f *Fixtures) Running(origin string) bool { return f != nil && f.started(origin) }

// Origins are the practice sites running now.
func (f *Fixtures) Origins() []string {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Collect(maps.Keys(f.sites))
	slices.Sort(out)
	return out
}

// started reports whether origin is a practice site running now.
func (f *Fixtures) started(origin string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.sites[origin]
	return ok
}

// HostOptions are what the daemon, or a test, gives the host of skill runs.
type HostOptions struct {
	// Enabled is native.recorded_skills, asked at every run. Nil is off.
	Enabled func() bool
	// Dir is a private directory for runs: each gets a folder with its launches, its
	// browser's fresh profile and its journal, removed when it closes.
	Dir string
	// Temp and Logf are the launcher's (firstparty.Options): a short private folder
	// for each launch's TMPDIR, and where a fallback is said. "" and nil are none.
	Temp string
	Logf func(format string, args ...any)
	// Root and Driver are where shipped servers are kept and the browser driver bundle,
	// as for the daemon's own launcher.
	Root   string
	Driver driver.Bundle
	// Chrome is the browser to drive. Empty is the one driver.FindChrome finds.
	Chrome string
	// Headed shows the practice browser in a window.
	Headed bool
	// Fixtures are the practice sites omni started.
	Fixtures *Fixtures
	// Egress hears what the practice browser's egress proxy decides. Nil hears nothing.
	Egress func(egress.Decision)
	// Rules are the layers above every run's own, the organization's and the owner's,
	// read as each run starts. An error refuses the run: an enrolled device with no
	// org policy it can trust runs nothing. Nil adds none.
	Rules func() (policy.Layers, error)
}

// Host starts skillrun sessions' browsers and servers.
type Host struct{ o HostOptions }

// NewHost is a host. Nothing starts yet.
func NewHost(o HostOptions) *Host { return &Host{o: o} }

// RunOptions say what one run is.
type RunOptions struct {
	// ID names the run, for its folder and its steps' call IDs.
	ID string
	// Session is the skillrun session hosting it, whose log Sink is and whose
	// questions Gate answers, by omni approve, as any session's are.
	Session event.SessionID
	Sink    event.Sink
	Gate    tools.Gate
	// Sites are the practice sites the run may reach, by origin. Each must be one omni
	// started (Fixtures), or the run doesn't start.
	Sites []string
	// Record makes the interceptor note requests rather than stop them, for a person's
	// own demonstration, and puts the recorder's listeners into every page. A trial or a
	// run never has it.
	Record bool
	// Headed shows this run's browser in a window, as a recording's is.
	Headed bool
	// Rules are the person's policy layers. The role's floor is added to them.
	Rules policy.Layers
}

// HostRun is one run's session as the interpreter steps in it.
type HostRun struct {
	Servers *mcp.Servers
	Env     tools.Env
	Server  string
	dir     string
	launch  *firstparty.Launcher
}

// Start makes a run's session: no model, tainted by pages from birth, with the practice
// browser alone among its servers, a fresh profile, and the browser leased to the
// session itself. Its policy is the person's, with the skillrun role's floor.
func (h *Host) Start(ctx context.Context, r RunOptions) (*HostRun, error) {
	if h.o.Enabled == nil || !h.o.Enabled() {
		return nil, ErrOff
	}
	if h.o.Rules != nil {
		base, err := h.o.Rules()
		if err != nil {
			return nil, err
		}
		// The org's and the owner's go in under whatever the run brought, which can
		// only add to them.
		r.Rules.Org = append(slices.Clone(base.Org), r.Rules.Org...)
		r.Rules.User = append(slices.Clone(base.User), r.Rules.User...)
	}
	if r.Sink == nil {
		return nil, errors.New("a skill run needs a session log for its questions")
	}
	if len(r.Sites) == 0 {
		return nil, errors.New("a skill run needs a practice site")
	}
	for _, s := range r.Sites {
		if h.o.Fixtures == nil || !h.o.Fixtures.started(s) {
			return nil, fmt.Errorf("%s isn't a practice site omni started, so the practice browser won't open it", s)
		}
	}
	if !validID(r.ID) {
		return nil, errors.New("a run's ID is letters, digits and dashes")
	}
	dir := filepath.Join(h.o.Dir, r.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	launches := filepath.Join(dir, "l")
	if err := os.Mkdir(launches, 0o700); err != nil {
		return nil, err
	}
	sites := slices.Clone(r.Sites)
	ports := map[int]bool{}
	for _, s := range sites {
		u, _ := url.Parse(s)
		p, _ := strconv.Atoi(u.Port())
		ports[p] = true
	}
	def := firstparty.Practice()
	home := ""
	if h.o.Fixtures != nil {
		home = h.o.Fixtures.Home
	}
	launcher := firstparty.New(firstparty.Options{
		Home: home, Dir: launches, Temp: h.o.Temp, Logf: h.o.Logf, Root: h.o.Root, Catalog: []firstparty.Definition{def}, Driver: h.o.Driver,
		Enabled: func() []string {
			if h.o.Enabled == nil || !h.o.Enabled() {
				return nil
			}
			return []string{def.Name}
		},
		Prepare: func(d firstparty.Definition, _ firstparty.Scope) ([]string, error) {
			chrome := h.o.Chrome
			if chrome == "" {
				c, err := driver.FindChrome()
				if err != nil {
					return nil, err
				}
				chrome = c.Path
			}
			mode := "--headless"
			if h.o.Headed || r.Headed {
				mode = "--headed"
			}
			intercept := "block"
			if r.Record {
				intercept = "record"
			}
			// A fresh profile, the run's own: nothing a site left in another run, a
			// service worker included, is in it.
			args := []string{"--profile", filepath.Join(dir, "profile"), "--chrome", chrome, mode, "--intercept", intercept}
			for _, s := range sites {
				args = append(args, "--allow-origin", s)
			}
			return args, nil
		},
		// Behind the interceptor, the egress proxy holds it to the run's ports.
		Authorize: func(firstparty.Definition, firstparty.Scope) func(context.Context, string, int) egress.Reason {
			return func(_ context.Context, host string, port int) egress.Reason {
				if (host == "127.0.0.1" || host == "localhost") && ports[port] {
					return ""
				}
				return egress.ReasonNotPractice
			}
		},
		Egress: h.o.Egress,
	}).ForSession(event.ProjectID("skillrun-"+r.ID), r.Session)
	// Tainted by pages from birth: every question it asks is about page data, and is
	// a person's to answer.
	if err := r.Sink.Emit(event.Item{ID: event.ItemID("taint:skillrun"), Version: event.Version,
		Body: event.Taint{Reason: "a recorded skill's run reads pages from its first step", Source: "skillrun", By: event.TaintPage, Via: event.TaintViaSkill}}); err != nil {
		launcher.Close()
		return nil, err
	}
	page := func() []event.TaintKind { return []event.TaintKind{event.TaintPage} }
	servers := mcp.New(mcp.Options{
		Load:      func() ([]mcp.Server, error) { return mcp.Shipped(launcher), nil },
		OutputDir: dir,
		Tainted:   func() bool { return true },
		TaintedBy: page,
	})
	layers := r.Rules
	layers.Role = event.RoleSkillrun
	rules := policy.New(layers)
	env := tools.Env{
		Sink: r.Sink,
		Gate: r.Gate,
		Policy: func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
			q.Tainted, q.TaintedBy = true, page()
			return rules.Check(ctx, q)
		},
	}
	return &HostRun{Servers: servers, Env: env, Server: def.Name, dir: dir, launch: launcher}, nil
}

// Options are a run's Options as this host has them, for Run to complete.
func (r *HostRun) Options() Options {
	return Options{Stepper: r.Servers, Server: r.Server, Env: r.Env}
}

// View is the run's browser as a person's pane has it. A recording drives the browser
// through it, with the server's own record op, which no session's tool can name.
func (r *HostRun) View() (*firstparty.Viewer, error) { return r.launch.View(r.Server) }

// JournalPath is where the run's journal goes.
func (r *HostRun) JournalPath() string { return filepath.Join(r.dir, "journal") }

// Close stops the run's browser and removes its folder, profile and all.
func (r *HostRun) Close() {
	r.Servers.Close()
	r.launch.Close()
	_ = os.RemoveAll(r.dir)
}

func validID(id string) bool {
	if id == "" || len(id) > 40 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
