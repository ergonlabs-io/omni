package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// maxFrame bounds one message from a client. Input is text and references,
	// so this is far more than a real one needs.
	maxFrame = 16 << 20
	// writeTimeout is how long a client may refuse a frame before it is dropped.
	// Reconnecting is lossless, so dropping one costs it nothing it can't recover.
	writeTimeout = 30 * time.Second
	// headerTimeout bounds the upgrade, for a connection that says nothing.
	headerTimeout = 5 * time.Second

	// localOrigin is what this package's own client sends, because the WebSocket
	// library it uses can't send none.
	localOrigin = "omni://local"
)

// Projects is what the protocol needs from the daemon's project operations. It is
// an interface because the daemon imports this package, not the other way round.
type Projects interface {
	ListProjects(limit int, cursor string) ([]project.Project, string, error)
	GetProject(id event.ProjectID) (project.Project, error)
	ResolveProject(path string) (*project.Project, error)
	CreateProject(clientKey, name string, folders []event.Folder) (project.Project, error)
	UpdateProject(id event.ProjectID, u project.Update) (project.Project, error)
	StartSession(ctx context.Context, meta event.SessionMeta, path string) (event.SessionMeta, sessionlog.Log, sessionlog.Lease, error)
	GrantFolder(ctx context.Context, id event.SessionID, clientKey, path string, access event.FolderAccess) (uint64, error)
}

// Config is what a Server is built from.
type Config struct {
	Sessions sessionlog.Store
	Projects Projects
	Writers  string // where launch processes put their sockets; empty for none
	Version  string // the daemon's build
	Device   string // this machine's name
	Logger   *log.Logger
}

// Server speaks the protocol to any number of clients.
type Server struct {
	cfg          Config
	hub          *hub
	http         *http.Server
	writeTimeout time.Duration
	// grantsFor says what a client may do. Everyone reaching the Unix socket is
	// the local owner, so that is everything, until there are remote clients.
	grantsFor func(ClientInfo) []string

	// createMu makes "find it or make it" one step, so that a retry overlapping
	// the first attempt finds a whole session.
	createMu sync.Mutex

	sweepEvery time.Duration
	killGrace  time.Duration
	killWait   time.Duration
	stopSweep  context.CancelFunc
	swept      sync.WaitGroup

	mu     sync.Mutex
	conns  map[*conn]struct{}
	closed bool
	wg     sync.WaitGroup
}

// New returns a Server. Nothing is listening until Serve.
func New(cfg Config) *Server {
	s := &Server{
		cfg:          cfg,
		writeTimeout: writeTimeout,
		sweepEvery:   sweepEvery,
		killGrace:    killGrace,
		killWait:     killWait,
		grantsFor:    func(ClientInfo) []string { return []string{grantAll} },
		conns:        map[*conn]struct{}{},
	}
	s.hub = newHub(cfg.Sessions, cfg.Writers, s.logf)
	s.http = &http.Server{
		Handler:           websocket.Server{Handshake: checkOrigin, Handler: s.serveConn},
		ReadHeaderTimeout: headerTimeout,
		ErrorLog:          cfg.Logger,
	}
	return s
}

// checkOrigin refuses a browser. A web page can't reach a Unix socket today, but
// it can reach whatever fronts one, and nothing but a page sends an Origin of its
// own.
func checkOrigin(cfg *websocket.Config, r *http.Request) error {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}
	if u, err := url.Parse(origin); err != nil || u.Scheme != "omni" {
		return fmt.Errorf("api: origin %q refused", origin)
	}
	return nil
}

// Serve takes connections until ln closes or Close is called, and returns nil
// then. A client that connects and hangs up, as daemon.Ready does, costs nothing.
func (s *Server) Serve(ln net.Listener) error {
	s.startSweep()
	err := s.http.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Close drops every client and gives up every session's lease. A session a launch
// process writes carries on without this daemon.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	stopSweep := s.stopSweep
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	if stopSweep != nil {
		stopSweep()
	}
	err := s.http.Close()
	for _, c := range conns {
		c.cancel()
	}
	s.wg.Wait()
	s.swept.Wait()
	s.hub.hangUp()
	return err
}

func (s *Server) serveConn(ws *websocket.Conn) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := newConn(s, ws, ctx, cancel)
	s.conns[c] = struct{}{}
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()

	c.run()

	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
}

// Live returns the writer of a session this daemon has open, or nil.
func (s *Server) Live(id event.SessionID) sessionlog.Writer { return s.hub.writerOf(id) }

// Delta hands a preview to the clients following its session that asked for them.
// It never blocks: a client that can't keep up misses some, and the final item has
// the full content.
func (s *Server) Delta(d event.Delta) {
	s.hub.mu.Lock()
	l := s.hub.sessions[d.SessionID]
	var subs []*subscription
	if l != nil {
		for sub := range l.subs {
			if sub.deltas {
				subs = append(subs, sub)
			}
		}
	}
	s.hub.mu.Unlock()
	for _, sub := range subs {
		sub.c.sendDelta(DeltaParams{SubscriptionID: sub.id, Delta: d})
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logger != nil {
		s.cfg.Logger.Printf(format, args...)
	}
}
