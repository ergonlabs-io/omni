package firstparty

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// DefaultBrowserIdle is how long a project's browser stays up with no session
// holding it.
const DefaultBrowserIdle = 10 * time.Minute

// LeaseHeader carries a lease's token on every request a session sends its browser.
// A browser that sees a new one starts afresh: refs, plans and a pause belong to the
// session that made them (see server/browser.js).
const LeaseHeader = "Omni-Lease"

// A project has one browser for each browser server, which the daemon owns. Chrome
// opens a profile once, and the profile is the project's, so sessions in a
// project take turns: one holds the browser at a time, and another is told so. The
// browser outlives whoever held it, for DefaultBrowserIdle, so that a turn, a session
// or a pane can come back to it.
type browserKey struct {
	name    string
	project event.ProjectID
}

// shared is one project's browser.
type shared struct {
	p *Process
	// holder is the session holding it, and holds how many leases it has. Empty
	// and zero, it's free.
	holder event.SessionID
	holds  int
	// token is the holder's, on every request it sends. A new holder gets a new one.
	// last is the session the token is for, which keeps it while it takes the browser
	// back between its turns and nobody else has had it.
	token string
	last  event.SessionID
	// starting is closed once a launch in progress has finished, either way.
	starting chan struct{}
	// idle stops it once it has been free for long enough.
	idle *time.Timer
}

// Lease is a connection's hold on a server: its own, or its project's browser. It
// reaches the server with Headers and Transport, and Close gives it up.
type Lease struct {
	p       *Process
	token   string
	release func()
	once    sync.Once
	// l and key are the project's browser this lease is on, for Step. Nil for a
	// server of its own.
	l   *Launcher
	key browserKey
}

// Step tells whoever is watching the browser, such as the desktop app's pane, what
// the agent's step is doing. It's for a browser lease only, and does nothing on any
// other.
func (c *Lease) Step(s Step) {
	if c.l == nil {
		return
	}
	if s.At.IsZero() {
		s.At = time.Now()
	}
	c.l.mu.Lock()
	defer c.l.mu.Unlock()
	c.l.steps[c.key] = s
	c.l.signal(c.key)
}

// Headers are what every request to the server carries: the secret, and for a
// browser the lease's token.
func (c *Lease) Headers() map[string]string {
	h := map[string]string{"Authorization": c.p.Authorization()}
	if c.token != "" {
		h[LeaseHeader] = c.token
	}
	return h
}

// Transport reaches the server and nothing else. See Process.Transport.
func (c *Lease) Transport() *http.Transport { return c.p.Transport() }

// Failure says why the server stopped by itself. See Process.Failure.
func (c *Lease) Failure() error { return c.p.Failure() }

// Close gives the lease up. A server of its own stops. A browser stays up for the
// project, and the next session in it can hold it. It can be called any number of
// times.
func (c *Lease) Close() { c.once.Do(c.release) }

// Open is how a session reaches one of omni's servers. A browser is its project's,
// held by this session until the lease is closed. Any other server is launched for
// this lease alone and stops with it.
func (l *Launcher) Open(ctx context.Context, name string) (*Lease, error) {
	if l.Tier(name) == "" {
		p, err := l.Launch(ctx, name)
		if err != nil {
			return nil, err
		}
		return &Lease{p: p, release: p.Stop}, nil
	}
	// A browser already running for the project is nobody's to use that a launch
	// would refuse, so this asks before the lease does: a view with no browser, and
	// every level the view needs, the real model's included, as Launch would.
	if l.noBrowser != "" {
		return nil, browserOffError(l.noBrowser)
	}
	if i := slices.IndexFunc(l.opts.Catalog, func(d Definition) bool { return d.Name == name }); i >= 0 {
		if err := l.refused(l.opts.Catalog[i]); err != nil {
			return nil, err
		}
	}
	return l.lease(ctx, name)
}

// ErrBrowserBusy is a project's browser that another session holds, or that is being
// cleared. What it says is a sentence for a person or a model.
var ErrBrowserBusy = errors.New("this project's browser is busy")

type busyError string

func (e busyError) Error() string        { return string(e) }
func (e busyError) Is(target error) bool { return target == ErrBrowserBusy }

// busy is the sentence a second session in a project hears, which a person may read
// too: it names no session, as an ID means nothing to a person. A session holds the
// browser only while one of its turns is running (Servers.LetGoOfBrowser), so it is
// free again once that turn ends.
func busy() error {
	return busyError("Another session in this folder is using this project's browser right now. It is free again as soon as that session's turn ends, or once the person stops it there. Don't wait and try again: tell the person.")
}

func (l *Launcher) lease(ctx context.Context, name string) (*Lease, error) {
	key := browserKey{name: name, project: l.scope.Project}
	me := l.scope.Session
	fresh, err := random(16)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	for {
		if l.closed {
			l.mu.Unlock()
			return nil, errors.New("omni is stopping")
		}
		if l.retiring[key.project] {
			l.mu.Unlock()
			return nil, busyError("This project's browser is being cleared. Try again in a moment.")
		}
		b := l.browsers[key]
		if b == nil {
			b = &shared{}
			l.browsers[key] = b
		}
		if b.holds > 0 && b.holder != me {
			l.mu.Unlock()
			return nil, busy()
		}
		if b.starting != nil {
			// The same session, opening twice at once: wait for the first.
			wait := b.starting
			l.mu.Unlock()
			select {
			case <-wait:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			l.mu.Lock()
			continue
		}
		if b.holds == 0 && (b.last != me || b.token == "") {
			b.token = fresh
		}
		b.holder, b.last = me, me
		b.holds++
		token := b.token
		if b.idle != nil {
			b.idle.Stop()
			b.idle = nil
		}
		if b.p != nil && !b.p.exited() {
			p := b.p
			l.signal(key)
			l.mu.Unlock()
			return &Lease{p: p, token: token, release: func() { l.release(key, b) }, l: l, key: key}, nil
		}
		// Not running, or it stopped by itself: start it, without the lock, as
		// launching takes a while. Holding it already keeps every other session out.
		p, err := l.launchShared(ctx, key, b)
		if err != nil {
			l.mu.Unlock()
			l.release(key, b)
			return nil, err
		}
		l.mu.Unlock()
		return &Lease{p: p, token: token, release: func() { l.release(key, b) }, l: l, key: key}, nil
	}
}

// launchShared starts a project's browser, which isn't running or has died. It's
// called with the lock held and b in the registry, and returns with the lock held.
// It launches without the lock, as that takes a while, and b.starting keeps every
// other caller waiting meanwhile.
func (l *Launcher) launchShared(ctx context.Context, key browserKey, b *shared) (*Process, error) {
	dead := b.p
	b.p = nil
	b.starting = make(chan struct{})
	l.signal(key)
	l.mu.Unlock()
	if dead != nil {
		dead.Stop()
	}
	p, err := l.Launch(ctx, key.name)
	l.mu.Lock()
	close(b.starting)
	b.starting = nil
	l.signal(key)
	if err == nil && l.browsers[key] != b {
		// Close or Retire came in the meantime.
		l.mu.Unlock()
		p.Stop()
		l.mu.Lock()
		return nil, errors.New("omni is stopping")
	}
	if err != nil {
		return nil, err
	}
	b.p = p
	// Whoever is watching hears when it goes, by itself or not.
	go func() {
		<-p.done
		l.mu.Lock()
		l.signal(key)
		l.mu.Unlock()
	}()
	return p, nil
}

// release gives up one hold. The last one leaves the browser up for a while, or
// forgets an entry with nothing running.
func (l *Launcher) release(key browserKey, b *shared) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b.holds > 0 {
		b.holds--
	}
	if b.holds > 0 {
		return
	}
	b.holder = ""
	l.signal(key)
	l.settle(key, b)
}

// settle starts the idle timer on a browser nobody holds or watches, stops it on one
// somebody does, and forgets an entry with nothing running. The lock is held.
func (l *Launcher) settle(key browserKey, b *shared) {
	if b.holds > 0 || len(l.watchers[key]) > 0 {
		if b.idle != nil {
			b.idle.Stop()
			b.idle = nil
		}
		return
	}
	if l.browsers[key] != b {
		return
	}
	if b.p == nil && b.starting == nil {
		delete(l.browsers, key)
		return
	}
	idle := l.opts.BrowserIdle
	if idle <= 0 {
		idle = DefaultBrowserIdle
	}
	if b.idle != nil {
		b.idle.Stop()
	}
	b.idle = time.AfterFunc(idle, func() { l.stopIdle(key, b) })
}

// Shut stops this view's project's browser now, rather than once it has been idle for
// a while, unless another session holds it. It is for a session whose launch has
// ended, which comes back to nothing, so nothing of it is worth keeping up: a browser
// left running holds the project's profile, and nobody is in charge of it. Call it
// once the session's leases are closed. A pane watching the browser doesn't keep it
// up.
func (l *Launcher) Shut(name string) {
	if l == nil || l.Tier(name) == "" {
		return
	}
	key := browserKey{name: name, project: l.scope.Project}
	l.mu.Lock()
	b := l.browsers[key]
	if b == nil || (b.holds > 0 && b.holder != l.scope.Session) {
		l.mu.Unlock()
		return
	}
	for b.starting != nil {
		// A launch in progress for this session finishes first, and then goes.
		wait := b.starting
		l.mu.Unlock()
		<-wait
		l.mu.Lock()
		if l.browsers[key] != b || (b.holds > 0 && b.holder != l.scope.Session) {
			l.mu.Unlock()
			return
		}
	}
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
	delete(l.browsers, key)
	delete(l.steps, key)
	p := b.p
	l.signal(key)
	l.mu.Unlock()
	if p != nil {
		p.Stop()
	}
}

func (l *Launcher) stopIdle(key browserKey, b *shared) {
	l.mu.Lock()
	if l.browsers[key] != b || b.holds > 0 || b.starting != nil || len(l.watchers[key]) > 0 {
		l.mu.Unlock()
		return
	}
	delete(l.browsers, key)
	delete(l.steps, key)
	p := b.p
	l.signal(key)
	l.mu.Unlock()
	if p != nil {
		p.Stop()
	}
}

// holderToken is the lease token of the session holding a project's browser now, or
// "" when no session does.
func (l *Launcher) holderToken(key browserKey) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.browsers[key]; b != nil && b.holds > 0 {
		return b.token
	}
	return ""
}

// Browsing says whether a project's browser is running, and which session holds it,
// empty when none does.
func (l *Launcher) Browsing(project event.ProjectID) (running bool, holder event.SessionID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, b := range l.browsers {
		if key.project != project {
			continue
		}
		if b.p != nil && !b.p.exited() || b.starting != nil {
			running = true
		}
		if b.holds > 0 {
			holder = b.holder
		}
	}
	return running, holder
}

// Retire stops a project's browser and runs clear, such as deleting its profile,
// while no session can open it. It refuses while a session holds it: that session
// has to stop first.
func (l *Launcher) Retire(project event.ProjectID, clear func() error) error {
	if l == nil {
		return clear()
	}
	l.mu.Lock()
	if l.retiring[project] {
		l.mu.Unlock()
		return busyError("This project's browser is already being cleared.")
	}
	for key, b := range l.browsers {
		if key.project == project && (b.holds > 0 || b.starting != nil) {
			l.mu.Unlock()
			return busy()
		}
	}
	l.retiring[project] = true
	var stopping []*Process
	for key, b := range l.browsers {
		if key.project != project {
			continue
		}
		if b.idle != nil {
			b.idle.Stop()
		}
		if b.p != nil {
			stopping = append(stopping, b.p)
		}
		delete(l.browsers, key)
		delete(l.steps, key)
		l.signal(key)
	}
	l.mu.Unlock()
	for _, p := range stopping {
		p.Stop()
	}
	err := clear()
	l.mu.Lock()
	delete(l.retiring, project)
	l.mu.Unlock()
	return err
}

// exited reports whether the process has gone, by itself or because it was told to.
func (p *Process) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}
