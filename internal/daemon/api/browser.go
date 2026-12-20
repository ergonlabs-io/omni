package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// The desktop app shows a session's browser in a pane beside the chat.
// The daemon's Chrome is the browser. The app draws the frames this streams, and sends
// input only while the person has taken over. Everything else is here: the state the
// pane shows, the rules a typed address passes, and who has taken over.
//
// Frames are captures (report, 5.8). They go to the connection that watches, and only
// as notifications: never into a session's log, a recording, the bridge or another
// client. Nothing a pane sends, typed text included, is logged.

// grantBrowser is a person's own view of a session's browser and their hand on it. A
// paired phone doesn't get it: a frame is a capture, and the phone gets steps, not
// pixels.
const grantBrowser = "browser.view"

const (
	NotifyBrowserState = "browser.state"
	NotifyBrowserFrame = "browser.frame"

	// CodeBrowserRefused is a step in the pane that omni won't take. The message is the
	// daemon's own sentence, written to be shown.
	CodeBrowserRefused = "browser_refused"
	// CodeChromeNotInstalled is a browser that needs omni's own Chrome for Testing,
	// which isn't installed. omni setup chrome installs it. The message is the
	// daemon's own sentence, written to be shown.
	CodeChromeNotInstalled = "chrome_not_installed"
	// CodeNotTakenOver is input from a client that hasn't taken the browser over.
	CodeNotTakenOver = "not_taken_over"
)

// browserServer is the browser the pane shows.
const browserServer = "omni.browser"

// devServerEvery is how often a pane on a browser that isn't running looks again for a
// dev server to offer.
const devServerEvery = 5 * time.Second

// maxFrameLine bounds one line of the server's frame stream. A frame is a JPEG of a
// 1280x800 viewport, in base64.
const maxFrameLine = 8 << 20

// Browsers is the daemon's project browsers, as a pane needs them. It is an
// interface because the daemon imports this package.
type Browsers interface {
	// View watches the browser of a session's project, running or not, as that
	// session's runs would have it: a browser enablement refuses them, it refuses.
	View(ctx context.Context, meta event.SessionMeta) (BrowserView, error)
	// DevServers are the servers listening on this computer's loopback addresses
	// from a project's folders, which a pane offers to preview.
	DevServers(ctx context.Context, meta event.SessionMeta) []DevServer
}

// BrowserView is one pane's hold on a browser: *firstparty.Viewer.
type BrowserView interface {
	Changed() <-chan struct{}
	Status() firstparty.ViewStatus
	Refused() error
	// SignIns says why the browser keeps no sign-ins, or nil if it keeps what a
	// person signs in to in it. One that keeps none can't be taken over.
	SignIns() error
	Do(ctx context.Context, args map[string]any) (json.RawMessage, error)
	Frames(ctx context.Context) (io.ReadCloser, error)
	Close()
}

var _ BrowserView = (*firstparty.Viewer)(nil)

// BrowserRef names the session whose browser a call is about, or the project, for a
// person who has no session in mind, as from the CLI. A session wins when both are
// given. With only a project, the session's own rules are the project's: the
// organization's, yours, and the project folders'.
type BrowserRef struct {
	SessionID event.SessionID `json:"sessionId,omitempty"`
	ProjectID event.ProjectID `json:"projectId,omitempty"`
}

type BrowserWatchParams struct {
	SessionID event.SessionID `json:"sessionId"`
	// Frames says to stream the screencast as well as the state.
	Frames bool `json:"frames,omitempty"`
}

type BrowserWatchResult struct {
	SubscriptionID string       `json:"subscriptionId"`
	State          BrowserState `json:"state"`
}

type BrowserURLParams struct {
	SessionID event.SessionID `json:"sessionId,omitempty"`
	ProjectID event.ProjectID `json:"projectId,omitempty"`
	URL       string          `json:"url"`
}

type BrowserOpenParams struct {
	SessionID event.SessionID `json:"sessionId,omitempty"`
	ProjectID event.ProjectID `json:"projectId,omitempty"`
	// URL is what the new tab opens. Without one the browser starts, with whatever
	// tabs it had.
	URL string `json:"url,omitempty"`
}

type BrowserTabParams struct {
	SessionID event.SessionID `json:"sessionId"`
	Tab       int             `json:"tab"`
}

// BrowserResizeParams is the pane's size, in CSS pixels, which the page takes while a
// pane watches it. With none watching it goes back to the browser's own.
type BrowserResizeParams struct {
	SessionID event.SessionID `json:"sessionId"`
	Width     int             `json:"width"`
	Height    int             `json:"height"`
}

type BrowserInputParams struct {
	SessionID event.SessionID `json:"sessionId"`
	Events    []BrowserInput  `json:"events"`
}

// BrowserInput is one of a person's own events, in the viewport's CSS pixels. Type is
// move, down, up, wheel, keydown, keyup or text. A key is KeyboardEvent.key.
type BrowserInput struct {
	Type   string  `json:"type"`
	X      float64 `json:"x,omitempty"`
	Y      float64 `json:"y,omitempty"`
	Button string  `json:"button,omitempty"`
	Clicks int     `json:"clicks,omitempty"`
	DX     float64 `json:"dx,omitempty"`
	DY     float64 `json:"dy,omitempty"`
	Key    string  `json:"key,omitempty"`
	Text   string  `json:"text,omitempty"`
}

// BrowserStatus is where a session's browser is, as a pane draws it.
type BrowserStatus string

const (
	BrowserOff      BrowserStatus = "off"      // not running: the empty pane
	BrowserStarting BrowserStatus = "starting" // launching
	BrowserOpen     BrowserStatus = "open"     // running, with tabs
	BrowserRefused  BrowserStatus = "refused"  // enablement refuses it; text says why
	BrowserStopped  BrowserStatus = "stopped"  // it stopped by itself; text says why
	BrowserNone     BrowserStatus = "none"     // this session has no browser; text says why
)

// BrowserTakeover is who has taken the browser over, from the asking client's side.
type BrowserTakeover string

const (
	TakeoverNone  BrowserTakeover = "none"
	TakeoverYou   BrowserTakeover = "you"   // this connection: input goes through
	TakeoverOther BrowserTakeover = "other" // another window or client
	// TakeoverLeft is a takeover whose window or terminal has gone. The browser stays
	// the person's until one of their clients hands it back, or takes it over again:
	// handing back is never a side effect.
	TakeoverLeft BrowserTakeover = "left"
)

// BrowserState is everything a pane shows. Tabs' titles and addresses are the pages'
// own, so a client shows them as data. Text and Step.Text are the daemon's sentences.
type BrowserState struct {
	SessionID event.SessionID `json:"sessionId"`
	Status    BrowserStatus   `json:"status"`
	Text      string          `json:"text,omitempty"`
	// Holder is another session whose turn it is with this project's browser. The
	// pane watches the same browser; the agent there is the one acting.
	Holder   event.SessionID `json:"holder,omitempty"`
	Tabs     []BrowserTab    `json:"tabs"`
	Back     bool            `json:"back"`
	Forward  bool            `json:"forward"`
	Takeover BrowserTakeover `json:"takeover"`
	// Headed is a browser that has a window now. A headless one gets one when popOut
	// relaunches it with the same tabs, which loses what a page had in progress, such
	// as a half-filled form.
	Headed bool `json:"headed"`
	// PopOutRefusal is why popOut can't show a window here, in a sentence: a browser
	// that keeps no sign-ins is never shown in one, and none can be over SSH. Empty
	// when it can.
	PopOutRefusal string `json:"popOutRefusal,omitempty"`
	// TakeoverRefusal is why browser.takeover would be refused, in a sentence: a
	// browser that keeps no sign-ins can't be taken over. Empty when it can.
	TakeoverRefusal string `json:"takeoverRefusal,omitempty"`
	// Width and Height are the viewport, which frames and input are in.
	Width  int          `json:"width"`
	Height int          `json:"height"`
	Step   *BrowserStep `json:"step,omitempty"`
	// DevServers are loopback servers from this project's folders, to preview.
	DevServers []DevServer `json:"devServers"`
}

type BrowserTab struct {
	ID     int    `json:"id"`
	URL    string `json:"url"`
	Origin string `json:"origin,omitempty"`
	Title  string `json:"title"`
	// Agent marks a tab the agent opened.
	Agent  bool `json:"agent"`
	Active bool `json:"active"`
}

// BrowserStep is an agent's latest step, in the daemon's words, from the same action
// its approval would use: never the model's.
type BrowserStep struct {
	Text   string            `json:"text"`
	Origin string            `json:"origin"`
	Class  event.ActionClass `json:"class"`
	Phase  string            `json:"phase"` // asking, running, done, failed
	Point  *firstparty.Point `json:"point,omitempty"`
	AtMs   int64             `json:"atMs"`
}

type DevServer struct {
	URL  string `json:"url"`
	Port int    `json:"port"`
	// Name is the program listening, such as node.
	Name string `json:"name,omitempty"`
}

type BrowserStateParams struct {
	SubscriptionID string       `json:"subscriptionId"`
	State          BrowserState `json:"state"`
}

// BrowserFrameParams is one frame: a JPEG in base64, of Width by Height CSS pixels.
type BrowserFrameParams struct {
	SubscriptionID string `json:"subscriptionId"`
	Tab            int    `json:"tab"`
	Data           string `json:"data"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	Seq            uint64 `json:"seq"`
}

func init() {
	notificationTypes[NotifyBrowserState] = reflect.TypeFor[BrowserStateParams]()
	notificationTypes[NotifyBrowserFrame] = reflect.TypeFor[BrowserFrameParams]()
}

func browserMethods() []method {
	return []method{
		needsPerson(personsBrowser, streams(def("browser.watch", grantBrowser, (*call).browserWatch))),
		def("browser.unwatch", grantBrowser, (*call).browserUnwatch),
		needsPerson(personsBrowser, def("browser.open", grantBrowser, (*call).browserOpen)),
		needsPerson(personsBrowser, def("browser.navigate", grantBrowser, (*call).browserNavigate)),
		needsPerson(personsBrowser, def("browser.back", grantBrowser, (*call).browserBack)),
		needsPerson(personsBrowser, def("browser.forward", grantBrowser, (*call).browserForward)),
		needsPerson(personsBrowser, def("browser.reload", grantBrowser, (*call).browserReload)),
		needsPerson(personsBrowser, def("browser.selectTab", grantBrowser, (*call).browserSelectTab)),
		needsPerson(personsBrowser, def("browser.closeTab", grantBrowser, (*call).browserCloseTab)),
		needsPerson(personsBrowser, def("browser.takeover", grantBrowser, (*call).browserTakeover)),
		needsPerson(personsBrowser, def("browser.handBack", grantBrowser, (*call).browserHandBack)),
		needsPerson(personsBrowser, def("browser.input", grantBrowser, (*call).browserInput)),
		needsPerson(personsBrowser, def("browser.popOut", grantBrowser, (*call).browserPopOut)),
		needsPerson(personsBrowser, def("browser.resize", grantBrowser, (*call).browserResize)),
		needsPerson(personsBrowser, def("browser.signIns", grantBrowser, (*call).browserSignIns)),
		needsPerson(personsBrowser, def("browser.signOut", grantBrowser, (*call).browserSignOut)),
	}
}

// ------------------------------------------------------------------ takeover --

// takeover is a person holding a project's browser. It's the daemon's state: the
// server refuses every agent step meanwhile, and a new session taking its turn doesn't
// end it. Input goes through only from the connection that took it over. Only a
// hand-back ends it, from any of the person's clients, or the browser closing: the
// connection going leaves it held, with nobody's input (c is nil), because a window
// that crashed or a terminal that was closed didn't say "I'm done".
type takeover struct {
	c    *conn
	view BrowserView
	done chan struct{} // closed on hand-back
}

// panes is what the server keeps for browser panes.
type panes struct {
	mu        sync.Mutex
	takeovers map[event.ProjectID]*takeover
	watches   map[event.ProjectID]map[*paneWatch]struct{}
}

func (s *Server) panes() *panes {
	s.paneOnce.Do(func() {
		s.paneState = &panes{takeovers: map[event.ProjectID]*takeover{}, watches: map[event.ProjectID]map[*paneWatch]struct{}{}}
	})
	return s.paneState
}

// poke wakes every pane on a project, to send its state again.
func (p *panes) poke(project event.ProjectID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for w := range p.watches[project] {
		w.poke()
	}
}

// holder is who has taken a project's browser over: taken says someone has, and c is
// the connection their input comes from, nil once it has gone.
func (p *panes) holder(project event.ProjectID) (c *conn, taken bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t := p.takeovers[project]; t != nil {
		return t.c, true
	}
	return nil, false
}

// keepHeld holds the browser again whenever it starts while taken over: a browser
// server that died and was started again knows nothing of the takeover, and the agent
// mustn't get it back that way. It ends with the takeover.
func (s *Server) keepHeld(t *takeover) {
	for {
		select {
		case <-t.done:
			return
		case <-t.view.Changed():
		}
		if !t.view.Status().Running {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		raw, err := t.view.Do(ctx, map[string]any{"op": "tabs"})
		var now serverTabs
		if err == nil && json.Unmarshal(raw, &now) == nil && now.Running && !now.Held {
			select {
			case <-t.done:
			default:
				_, _ = t.view.Do(ctx, map[string]any{"op": "hold", "on": true})
			}
		}
		cancel()
	}
}

// dropTakeovers leaves whatever c had taken over held, by nobody, as it has gone. The
// agent goes on waiting: only a hand-back gives it the browser again.
func (s *Server) dropTakeovers(c *conn) {
	p := s.panes()
	p.mu.Lock()
	var left []event.ProjectID
	for project, t := range p.takeovers {
		if t.c == c {
			t.c = nil
			left = append(left, project)
		}
	}
	p.mu.Unlock()
	for _, project := range left {
		p.poke(project)
	}
}

// endTakeovers lets go of every takeover as the daemon stops. The browsers stop with
// it, held: nothing hands them back on the way down.
func (s *Server) endTakeovers() {
	p := s.panes()
	p.mu.Lock()
	all := p.takeovers
	p.takeovers = map[event.ProjectID]*takeover{}
	p.mu.Unlock()
	for _, t := range all {
		close(t.done)
		t.view.Close()
	}
}

// ------------------------------------------------------------------ methods --

// browserSession is the session a pane call is about, and its project's browser.
// With no session, it's the project's: a record of no session, in the project, with
// its folders, which is what the project's rules are made from.
func (c *call) browserSession(ref BrowserRef) (event.SessionMeta, error) {
	if ref.SessionID == "" {
		if ref.ProjectID == "" {
			return event.SessionMeta{}, invalidParams("sessionId or projectId is required")
		}
		prj, err := c.s.cfg.Projects.GetProject(ref.ProjectID)
		if err != nil {
			return event.SessionMeta{}, err
		}
		return event.SessionMeta{ProjectID: prj.ID, Folders: prj.Folders}, nil
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, ref.SessionID)
	if err != nil {
		return event.SessionMeta{}, err
	}
	if meta.ProjectID == "" {
		return event.SessionMeta{}, fail(rpcServerError, CodeBrowserRefused, "This session belongs to no project, so it has no browser.")
	}
	return meta, nil
}

// view is a short-lived hold on a session's browser, for one call.
func (c *call) view(ref BrowserRef) (event.SessionMeta, BrowserView, error) {
	meta, err := c.browserSession(ref)
	if err != nil {
		return meta, nil, err
	}
	v, err := c.s.cfg.Browsers.View(c.ctx, meta)
	if err != nil {
		return meta, nil, refusedStep(err)
	}
	if err := v.Refused(); err != nil {
		v.Close()
		return meta, nil, refusedStep(err)
	}
	return meta, v, nil
}

// refusedStep is an error from the browser, as a pane shows it.
func refusedStep(err error) error {
	var no firstparty.Refusal
	switch {
	case errors.Is(err, driver.ErrNoCfT):
		return fail(rpcServerError, CodeChromeNotInstalled, "%s", err.Error())
	case errors.As(err, &no):
		return fail(rpcServerError, CodeBrowserRefused, "%s", string(no))
	case errors.Is(err, firstparty.ErrBrowserBusy):
		return err
	case errors.Is(err, firstparty.ErrNotRunning):
		return fail(rpcServerError, CodeBrowserRefused, "The browser isn't open. Open a page to start it.")
	case errors.Is(err, firstparty.ErrNoAnswer), errors.Is(err, context.DeadlineExceeded):
		// The transport's own words (a post to a made-up address) mean nothing to a person.
		return fail(rpcServerError, CodeBrowserRefused, "The browser didn't answer. Try again in a moment.")
	}
	return fail(rpcServerError, CodeBrowserRefused, "%s", err.Error())
}

// step runs one of a person's own steps and answers with the browser's state.
func (c *call) step(ref BrowserRef, args map[string]any) (BrowserState, error) {
	meta, v, err := c.view(ref)
	if err != nil {
		return BrowserState{}, err
	}
	defer v.Close()
	if _, err := v.Do(c.ctx, args); err != nil {
		return BrowserState{}, refusedStep(err)
	}
	c.s.panes().poke(meta.ProjectID)
	return c.s.browserState(c.ctx, meta, v, c.c, nil), nil
}

func (c *call) browserOpen(p BrowserOpenParams) (BrowserState, error) {
	ref := BrowserRef{SessionID: p.SessionID, ProjectID: p.ProjectID}
	if p.URL == "" {
		return c.step(ref, map[string]any{"op": "start"})
	}
	if err := c.checkAddress(ref, p.URL); err != nil {
		return BrowserState{}, err
	}
	return c.step(ref, map[string]any{"op": "open", "url": p.URL})
}

func (c *call) browserNavigate(p BrowserURLParams) (BrowserState, error) {
	ref := BrowserRef{SessionID: p.SessionID, ProjectID: p.ProjectID}
	if err := c.checkAddress(ref, p.URL); err != nil {
		return BrowserState{}, err
	}
	return c.step(ref, map[string]any{"op": "navigate", "url": p.URL})
}

func (c *call) browserBack(p BrowserRef) (BrowserState, error) {
	return c.step(p, map[string]any{"op": "back"})
}

func (c *call) browserForward(p BrowserRef) (BrowserState, error) {
	return c.step(p, map[string]any{"op": "forward"})
}

func (c *call) browserReload(p BrowserRef) (BrowserState, error) {
	return c.step(p, map[string]any{"op": "reload"})
}

func (c *call) browserSelectTab(p BrowserTabParams) (BrowserState, error) {
	return c.step(BrowserRef{SessionID: p.SessionID}, map[string]any{"op": "select", "tab": p.Tab})
}

func (c *call) browserCloseTab(p BrowserTabParams) (BrowserState, error) {
	return c.step(BrowserRef{SessionID: p.SessionID}, map[string]any{"op": "close", "tab": p.Tab})
}

// browserResize gives the page the pane's size. It changes no ref, so the agent's
// steps go on as they were.
func (c *call) browserResize(p BrowserResizeParams) (Empty, error) {
	if p.Width <= 0 || p.Height <= 0 || p.Width > 10000 || p.Height > 10000 {
		return Empty{}, invalidParams("width and height must be positive")
	}
	_, err := c.step(BrowserRef{SessionID: p.SessionID}, map[string]any{"op": "viewport", "width": p.Width, "height": p.Height})
	return Empty{}, err
}

// browserPopOut shows the browser in a window of its own. One that keeps no
// sign-ins is never shown: a person could sign in there. See popOutRefusal.
func (c *call) browserPopOut(p BrowserRef) (Empty, error) {
	meta, v, err := c.view(p)
	if err != nil {
		return Empty{}, err
	}
	defer v.Close()
	if why := popOutRefusal(v); why != "" {
		return Empty{}, fail(rpcServerError, CodeBrowserRefused, "%s", why)
	}
	if _, err := v.Do(c.ctx, map[string]any{"op": "popout"}); err != nil {
		return Empty{}, refusedStep(err)
	}
	c.s.panes().poke(meta.ProjectID)
	return Empty{}, nil
}

// checkAddress holds an address a person typed to the rules an agent's would meet:
// the session's policy for going there, at the browser's tier. A rule that denies it
// denies it to the person too. One that would ask doesn't, as the person asking is
// the one who'd be asked. The browser holds it to its level itself, as it does the
// agent's.
func (c *call) checkAddress(ref BrowserRef, raw string) error {
	if len(raw) > 8192 {
		return invalidParams("url is too long")
	}
	origin, err := policy.Origin(raw)
	if err != nil {
		return fail(rpcServerError, CodeBrowserRefused, "That isn't an address omni can open: use one that starts with http:// or https://.")
	}
	if c.s.cfg.Policy == nil {
		return nil
	}
	meta, err := c.browserSession(ref)
	if err != nil {
		return err
	}
	var entries []event.Entry
	if meta.ID != "" {
		w, err := c.s.cfg.Sessions.Watch(c.ctx, meta.ID)
		if err != nil {
			return err
		}
		if entries, err = w.Read(c.ctx); err != nil {
			return err
		}
	}
	engine, err := c.s.cfg.Policy(c.ctx, meta, entries)
	if err != nil {
		return err
	}
	action := event.Action{Origin: origin, Tier: event.TierBrowse, Class: event.ClassNavigate, Flow: event.FlowRequest}
	v, err := engine.Check(c.ctx, policy.Query{
		Session: meta.ID,
		Subject: event.Subject{Type: policy.SubjectTool, Tool: "mcp:" + browserServer + "/browser_navigate", Action: &action},
	})
	if err != nil {
		return err
	}
	if v.Decision != policy.Allow && !v.Decision.Asks() {
		return fail(rpcServerError, CodeBrowserRefused, "This session's rules don't allow going to %s (%s).", origin, v.Source)
	}
	return nil
}

// browserTakeover gives this connection the browser: the agent's steps are refused,
// and this connection's input goes through, until it hands back or goes. A browser
// that keeps no sign-ins, which is omni's below the signed-in level, can't be taken
// over: a person who has it can sign in, and the agent would act with what they left.
func (c *call) browserTakeover(p BrowserRef) (BrowserState, error) {
	meta, v, err := c.view(p)
	if err != nil {
		return BrowserState{}, err
	}
	if why := takeoverRefusal(v); why != "" {
		v.Close()
		return BrowserState{}, fail(rpcServerError, CodeBrowserRefused, "%s", why)
	}
	panes := c.s.panes()
	panes.mu.Lock()
	if t := panes.takeovers[meta.ProjectID]; t != nil {
		switch t.c {
		case c.c:
		case nil:
			// Left by a window that has gone: the person picks it up here.
			t.c = c.c
		default:
			panes.mu.Unlock()
			v.Close()
			return BrowserState{}, fail(rpcServerError, CodeSessionBusy, "Someone has already taken this browser over from another window.")
		}
		panes.mu.Unlock()
		v.Close()
		panes.poke(meta.ProjectID)
		return c.s.browserState(c.ctx, meta, t.view, c.c, nil), nil
	}
	// Claimed before the browser hears, so two can't both win.
	t := &takeover{c: c.c, view: v, done: make(chan struct{})}
	panes.takeovers[meta.ProjectID] = t
	panes.mu.Unlock()
	if _, err := v.Do(c.ctx, map[string]any{"op": "hold", "on": true}); err != nil {
		panes.mu.Lock()
		if panes.takeovers[meta.ProjectID] == t {
			delete(panes.takeovers, meta.ProjectID)
		}
		panes.mu.Unlock()
		v.Close()
		return BrowserState{}, refusedStep(err)
	}
	go c.s.keepHeld(t)
	panes.poke(meta.ProjectID)
	return c.s.browserState(c.ctx, meta, v, c.c, nil), nil
}

// browserHandBack ends a takeover, from any of the person's clients: the pane that
// took it, another window, or the CLI once they have signed in at Chrome's own window.
// It is the only way back for the agent. Taint is as it was: nothing here writes to a
// session's log, and what the agent reads next taints it as any read would. What the
// person typed stays out of everything the model gets afterwards (the server's
// typed list).
func (c *call) browserHandBack(p BrowserRef) (BrowserState, error) {
	meta, err := c.browserSession(p)
	if err != nil {
		return BrowserState{}, err
	}
	panes := c.s.panes()
	panes.mu.Lock()
	t := panes.takeovers[meta.ProjectID]
	if t == nil {
		panes.mu.Unlock()
		return BrowserState{}, fail(rpcServerError, CodeNotTakenOver, "Nobody has taken this browser over.")
	}
	delete(panes.takeovers, meta.ProjectID)
	close(t.done)
	panes.mu.Unlock()
	_, err = t.view.Do(c.ctx, map[string]any{"op": "hold", "on": false})
	state := c.s.browserState(c.ctx, meta, t.view, c.c, nil)
	t.view.Close()
	panes.poke(meta.ProjectID)
	if err != nil && !errors.Is(err, firstparty.ErrNotRunning) {
		// The browser closing ended the hold already; anything else is said.
		return BrowserState{}, refusedStep(err)
	}
	return state, nil
}

// browserInput sends a person's own events to the browser, and only from the
// connection that took it over. Nothing here logs them.
func (c *call) browserInput(p BrowserInputParams) (Empty, error) {
	meta, err := c.browserSession(BrowserRef{SessionID: p.SessionID})
	if err != nil {
		return Empty{}, err
	}
	panes := c.s.panes()
	panes.mu.Lock()
	t := panes.takeovers[meta.ProjectID]
	panes.mu.Unlock()
	if t == nil || t.c == nil || t.c != c.c {
		return Empty{}, fail(rpcServerError, CodeNotTakenOver, "Input goes to the browser only while you have taken it over.")
	}
	if len(p.Events) == 0 {
		return Empty{}, nil
	}
	if len(p.Events) > 64 {
		return Empty{}, invalidParams("at most 64 events at a time")
	}
	if _, err := t.view.Do(c.ctx, map[string]any{"op": "input", "events": p.Events}); err != nil {
		return Empty{}, refusedStep(err)
	}
	return Empty{}, nil
}

// ------------------------------------------------------------------ watching --

// paneWatch is one connection's pane on one session's browser.
type paneWatch struct {
	id      string
	c       *conn
	s       *Server
	meta    event.SessionMeta
	view    BrowserView
	frames  bool
	ctx     context.Context
	cancel  context.CancelFunc
	wake    chan struct{}
	done    sync.WaitGroup
	armed   chan struct{}
	stopped sync.Once

	mu   sync.Mutex
	tabs *serverTabs // the latest the server's stream said
	seq  uint64
}

func (w *paneWatch) poke() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *paneWatch) stop() {
	w.stopped.Do(func() {
		w.cancel()
		w.done.Wait()
		w.view.Close()
		p := w.s.panes()
		p.mu.Lock()
		delete(p.watches[w.meta.ProjectID], w)
		if len(p.watches[w.meta.ProjectID]) == 0 {
			delete(p.watches, w.meta.ProjectID)
		}
		p.mu.Unlock()
	})
}

// serverTabs is a line of the server's stream that says what the tabs are.
type serverTabs struct {
	Running bool `json:"running"`
	Tabs    []struct {
		ID     int    `json:"id"`
		URL    string `json:"url"`
		Title  string `json:"title"`
		Agent  bool   `json:"agent"`
		Active bool   `json:"active"`
	} `json:"tabs"`
	Back    bool `json:"back"`
	Forward bool `json:"forward"`
	Held    bool `json:"held"`
	Headed  bool `json:"headed"`
	// PopOutRefusal is the browser's own sentence for no window, if it has one.
	PopOutRefusal string `json:"popOutRefusal"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
}

func (c *call) browserWatch(p BrowserWatchParams) (BrowserWatchResult, error) {
	meta, err := c.browserSession(BrowserRef{SessionID: p.SessionID})
	if err != nil {
		return BrowserWatchResult{}, err
	}
	if err := c.c.roomToFollow(); err != nil {
		return BrowserWatchResult{}, err
	}
	v, err := c.s.cfg.Browsers.View(c.ctx, meta)
	if err != nil {
		return BrowserWatchResult{}, refusedStep(err)
	}
	ctx, cancel := context.WithCancel(c.c.ctx)
	w := &paneWatch{
		id: c.c.newSubID(), c: c.c, s: c.s, meta: meta, view: v, frames: p.Frames,
		ctx: ctx, cancel: cancel, wake: make(chan struct{}, 1), armed: make(chan struct{}),
	}
	panes := c.s.panes()
	panes.mu.Lock()
	if panes.watches[meta.ProjectID] == nil {
		panes.watches[meta.ProjectID] = map[*paneWatch]struct{}{}
	}
	panes.watches[meta.ProjectID][w] = struct{}{}
	panes.mu.Unlock()
	c.c.addPane(w)
	state := c.s.browserState(c.ctx, meta, v, c.c, nil)
	w.done.Add(1)
	go w.run(state)
	// Nothing goes out before the reply.
	c.after = append(c.after, func() { close(w.armed) })
	return BrowserWatchResult{SubscriptionID: w.id, State: state}, nil
}

func (c *call) browserUnwatch(p UnwatchParams) (Empty, error) {
	w := c.c.takePane(p.SubscriptionID)
	if w == nil {
		return Empty{}, fail(rpcServerError, CodeNotFound, "no browser watch %q", p.SubscriptionID)
	}
	w.stop()
	return Empty{}, nil
}

// run sends the pane its state whenever it changes, and frames while the browser
// runs, if it asked for them.
func (w *paneWatch) run(sent BrowserState) {
	defer w.done.Done()
	select {
	case <-w.armed:
	case <-w.ctx.Done():
		return
	}
	var stream io.ReadCloser
	streamDone := make(chan struct{})
	close(streamDone)
	tick := time.NewTicker(devServerEvery)
	defer tick.Stop()
	defer func() {
		if stream != nil {
			stream.Close()
		}
	}()
	for {
		status := w.view.Status()
		// One stream, while it runs. It ends by itself when the browser stops.
		select {
		case <-streamDone:
			if stream != nil {
				stream.Close()
				stream = nil
				w.mu.Lock()
				w.tabs = nil
				w.mu.Unlock()
			}
			if status.Running {
				if r, err := w.view.Frames(w.ctx); err == nil {
					stream = r
					streamDone = make(chan struct{})
					w.done.Add(1)
					go w.read(r, streamDone)
				}
			}
		default:
		}
		w.mu.Lock()
		tabs := w.tabs
		w.mu.Unlock()
		state := w.s.browserState(w.ctx, w.meta, w.view, w.c, tabs)
		if !reflect.DeepEqual(state, sent) {
			if !w.c.notify(NotifyBrowserState, BrowserStateParams{SubscriptionID: w.id, State: state}) {
				return
			}
			sent = state
		}
		select {
		case <-w.ctx.Done():
			return
		case <-w.view.Changed():
		case <-w.wake:
		case <-streamDone:
		case <-tick.C:
		}
	}
}

// read relays the server's stream: tabs to the state, frames straight to the pane.
func (w *paneWatch) read(r io.ReadCloser, done chan struct{}) {
	defer w.done.Done()
	defer close(done)
	br := bufio.NewReaderSize(r, 256<<10)
	for {
		line, err := readLine(br, maxFrameLine)
		if err != nil {
			return
		}
		var head struct {
			T string `json:"t"`
		}
		if json.Unmarshal(line, &head) != nil {
			continue
		}
		switch head.T {
		case "tabs":
			var t serverTabs
			if json.Unmarshal(line, &t) == nil {
				w.mu.Lock()
				w.tabs = &t
				w.mu.Unlock()
				w.poke()
			}
		case "frame":
			if !w.frames {
				continue
			}
			var f struct {
				Tab  int    `json:"tab"`
				Data string `json:"data"`
				W    int    `json:"w"`
				H    int    `json:"h"`
			}
			if json.Unmarshal(line, &f) != nil {
				continue
			}
			w.mu.Lock()
			w.seq++
			seq := w.seq
			w.mu.Unlock()
			w.c.sendFrame(BrowserFrameParams{SubscriptionID: w.id, Tab: f.Tab, Data: f.Data, Width: f.W, Height: f.H, Seq: seq})
		}
	}
}

// readLine reads one line, refusing one longer than limit.
func readLine(br *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		chunk, err := br.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > limit {
			return nil, errors.New("line too long")
		}
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

// takeoverRefusal is why a person can't take v over, or "" if they can.
func takeoverRefusal(v BrowserView) string {
	if err := v.SignIns(); err != nil {
		return firstparty.TakeoverRefused(err)
	}
	return ""
}

// popOutRefusal is why a person can't show v in a window, or "" if omni has no
// reason of its own: the browser may still have one, such as no screen.
func popOutRefusal(v BrowserView) string {
	if err := v.SignIns(); err != nil {
		return firstparty.PopOutRefused(err)
	}
	return ""
}

// browserState is what a pane shows, for the client on c.
func (s *Server) browserState(ctx context.Context, meta event.SessionMeta, v BrowserView, c *conn, tabs *serverTabs) BrowserState {
	out := BrowserState{SessionID: meta.ID, Tabs: []BrowserTab{}, Takeover: TakeoverNone, DevServers: []DevServer{}}
	if err := v.Refused(); err != nil {
		out.Status, out.Text = BrowserRefused, sentenceOf(err)
		return out
	}
	out.TakeoverRefusal = takeoverRefusal(v)
	out.PopOutRefusal = popOutRefusal(v)
	st := v.Status()
	switch {
	case st.Starting:
		out.Status = BrowserStarting
	case st.Running:
		out.Status = BrowserOpen
	case st.Failure != nil:
		out.Status, out.Text = BrowserStopped, "The browser stopped by itself. Open a page to start it again."
	default:
		out.Status = BrowserOff
	}
	if st.Holder != "" && st.Holder != meta.ID {
		out.Holder = st.Holder
	}
	if st.Running && tabs != nil && tabs.Running {
		for _, t := range tabs.Tabs {
			origin, _ := policy.Origin(t.URL)
			out.Tabs = append(out.Tabs, BrowserTab{ID: t.ID, URL: t.URL, Origin: origin, Title: t.Title, Agent: t.Agent, Active: t.Active})
		}
		out.Back, out.Forward, out.Headed = tabs.Back, tabs.Forward, tabs.Headed
		if out.PopOutRefusal == "" {
			out.PopOutRefusal = tabs.PopOutRefusal
		}
		out.Width, out.Height = tabs.Width, tabs.Height
	}
	if st.Running && st.Step != nil {
		step := st.Step
		out.Step = &BrowserStep{
			Text:   policy.Doing(step.Action, step.Phase == firstparty.StepAsking),
			Origin: step.Action.Origin,
			Class:  step.Action.Class,
			Phase:  string(step.Phase),
			Point:  step.Point,
			AtMs:   step.At.UnixMilli(),
		}
	}
	if holder, taken := s.panes().holder(meta.ProjectID); taken {
		switch holder {
		case c:
			out.Takeover = TakeoverYou
		case nil:
			out.Takeover = TakeoverLeft
		default:
			out.Takeover = TakeoverOther
		}
	}
	if out.Status != BrowserOpen {
		out.DevServers = s.devServers(ctx, meta)
	}
	return out
}

// devServers are a project's loopback servers, looked for at most every few seconds.
func (s *Server) devServers(ctx context.Context, meta event.SessionMeta) []DevServer {
	found := s.cfg.Browsers.DevServers(ctx, meta)
	if found == nil {
		return []DevServer{}
	}
	return slices.Clone(found)
}

// sentenceOf is an error's own sentence, which enablement and the registry write to be
// shown.
func sentenceOf(err error) string {
	return err.Error()
}
