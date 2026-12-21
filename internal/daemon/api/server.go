package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/appsig"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/bridge"
	ckpt "github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/skillstore"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const (
	// maxFrame bounds one message from a client. Input is text and references,
	// so this is far more than a real one needs.
	maxFrame = 16 << 20
	// maxInput bounds a client's input, encoded. It leaves room in a frame for
	// the entry around it.
	maxInput = maxFrame - 64<<10
	// writeTimeout is how long a client may refuse a frame before it is dropped.
	// Reconnecting is lossless, so dropping one costs it nothing it can't recover.
	writeTimeout = 30 * time.Second
	// headerTimeout bounds the upgrade, for a connection that says nothing.
	headerTimeout = 5 * time.Second
	// helloTimeout is how long a connection has to say hello. Nothing past the
	// upgrade bounds a connection, so without this one that stays quiet is kept.
	helloTimeout = 10 * time.Second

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
	// RemoveProject deletes a project that has no sessions left, with its browser
	// profile.
	RemoveProject(ctx context.Context, id event.ProjectID) error
	// ClearBrowser deletes a project's browser profile, with every sign-in in it,
	// and keeps the project.
	ClearBrowser(id event.ProjectID) error
	PlanSession(meta event.SessionMeta, path string) (event.SessionMeta, string, error)
	StartSession(ctx context.Context, meta event.SessionMeta, ignored string) (sessionlog.Log, sessionlog.Lease, error)
	// PlanFolderGrant works out the grant session.grantFolder writes, without writing
	// it, so the write can be checked against the session's taint in one step.
	PlanFolderGrant(ctx context.Context, id event.SessionID, clientKey, path string, access event.FolderAccess) (FolderGrantPlan, error)
}

// FolderGrantPlan is a folder grant worked out and not yet written.
type FolderGrantPlan struct {
	// Seq is the grant's seq when the log already has its key: a retry, which gets
	// the first answer and writes nothing.
	Seq uint64
	// Grant is the item to write, with the repo's rules applied, and Notice any
	// repo_rule_ignored notice to write before it.
	Grant  event.Item
	Notice *event.Item
	// Widens says Grant gives more than the folders it was planned against, and After
	// is the seq of the last folder grant among those, 0 for none.
	Widens bool
	After  uint64
}

// Names is what the protocol needs from the daemon's names for things. It is an
// interface for the same reason as Projects.
type Names interface {
	// Device is this device's name.
	Device() string
	// Of is a session's given name, empty if it has none, and its address.
	Of(id event.SessionID, projectID event.ProjectID) (name, address string)
	// Check reports whether a session could start with this ID and name.
	Check(id event.SessionID, name string) error
	// Name gives a session a name, or a new one.
	Name(id event.SessionID, name string) error
	// Resolve finds the session an address means.
	Resolve(ctx context.Context, address string) (event.SessionID, error)
	// Bury tombstones the addresses of sessions about to be deleted.
	Bury(sessions map[event.SessionID]event.ProjectID) error
}

// NativeSession is a native session handed to a Native. Log is the session's
// writer, which is the only way into a log the daemon holds.
type NativeSession struct {
	Meta  event.SessionMeta
	Tree  event.SessionID // the top of the session's tree
	Log   loop.Log
	Lease sessionlog.Lease
	Delta func(event.Delta)
	Nest  loop.Nest
	Mail  loop.Mail
	// Tasks is the table of a run's background commands, which is what lets a client
	// reach them. Only a run has one.
	Tasks *tools.Processes
	// Own is the servers the daemon offers a session in-process.
	Own []mcp.Server
	// Memory is what the session is told of its project's notes, or nil if it has none.
	Memory func(ctx context.Context, maxBytes int) (memory.Block, error)
}

// Native runs native sessions. It is an interface because it needs a provider and
// a sandbox, which are the daemon's to choose.
type Native interface {
	// Prepare readies a session before its first input arrives.
	Prepare(ctx context.Context, s NativeSession) error
	// Settle clears up after a run that died, and asks no model anything.
	Settle(ctx context.Context, s NativeSession) error
	// Run drives a session until it has nothing to do or ctx ends.
	Run(ctx context.Context, s NativeSession) error
	// Worktree makes a git worktree for a child of s. It fails rather than give
	// back anything less than a checkout of its own.
	Worktree(ctx context.Context, s NativeSession, child event.SessionID) (Worktree, error)
}

// Checks runs a watch's check in a session's sandbox, with no run and no model. A
// Native that can't runs no watches: a check is never run any other way.
type Checks interface {
	Check(ctx context.Context, s NativeSession, command string) (tools.CheckResult, error)
}

// TaskOutputs reads what a native session's background tasks wrote, whether or not
// they are still running. A Native that keeps no such thing needn't implement it.
type TaskOutputs interface {
	TaskOutput(id event.SessionID, task event.TaskID, offset int64, limit int) (tools.TaskOutput, error)
}

// Reverter undoes what native sessions did to their working trees. A Native that
// isn't one keeps no checkpoints.
type Reverter interface {
	Checkpoints(ctx context.Context, meta event.SessionMeta) ([]ckpt.Record, error)
	Revert(ctx context.Context, s NativeSession, o ckpt.RevertOptions) (ckpt.Outcome, error)
}

// Sentinel errors a Settings returns, which the protocol turns into codes.
var (
	ErrBadSetting    = errors.New("bad setting")     // what was asked for can't be set
	ErrSettingLocked = errors.New("setting locked")  // omni.conf sets it, and that wins
	ErrGatewayTaken  = errors.New("gateway taken")   // gateway.save without replace
	ErrAgentNotReady = errors.New("agent not ready") // not installed, or not signed in
)

// Settings is this machine's setup. It is an interface because the daemon owns
// config and runs the agents' binaries, and imports this package.
type Settings interface {
	Settings() SettingsResult
	SetModel(SetModelParams) (StatusResult, error)
	Models() ModelListResult
	Agents() AgentStatusResult
	LinkAgent(AgentLinkParams) (AgentStatus, error)
	AgentCommand(AgentCommandParams) (AgentCommandResult, error)
}

// Wrapped starts Claude Code and Codex sessions for clients. It is an interface
// because the daemon runs the agents' binaries, and imports this package.
type Wrapped interface {
	// Start starts a session's launch process, which is its single writer, and
	// returns once the session can be reached. Nothing is sent to the agent.
	Start(ctx context.Context, s WrappedStart) error
}

// WrappedStart is one session to start: its ID, the fingerprint of what a client
// asked for, so a retry finds it, the agent, and where, as one of a project or a path.
type WrappedStart struct {
	Session   event.SessionID
	Request   string
	Agent     string
	ProjectID event.ProjectID
	Path      string
}

// Config is what a Server is built from.
type Config struct {
	// SharingClients is the owner-enrolled local client registry. Nil disables enrollment.
	SharingClients *SharingClients
	// SharingPeer looks up a paired device by this device's name for it, for a
	// peer: sharing entry. Nil knows of none.
	SharingPeer func(name string) (SharingPeer, error)
	Sessions    sessionlog.Store
	Projects    Projects
	// Browsers is the projects' browsers, for the desktop app's pane. Nil has none.
	Browsers Browsers
	// Recordings records skills by demonstration. Nil has none.
	Recordings Recordings
	// Generator makes skills from recordings. Nil has none.
	Generator Generator
	// Skills is the projects' stored skills. Nil has none.
	Skills *skillstore.Store
	// SkillRunner runs a stored skill in a session. Nil runs none.
	SkillRunner SkillRunner
	// SkillCaptureDays is how many days a skill run's captures are kept. Nil keeps
	// them for none.
	SkillCaptureDays func() int
	// Names says what sessions are called. Nil gives them no address, and nothing
	// that takes one works.
	Names Names
	// Native runs native sessions. Without it they take input and nothing acts on
	// it.
	Native Native
	// TreeLimits says how far a tree of nested sessions can go, in a project: its
	// settings can say. It is asked each time, so a new limit applies at once. Nil
	// means the defaults.
	TreeLimits func(event.ProjectID) TreeLimits
	// Budget says what a session or a day of native sessions may spend, in a project:
	// its settings can say. The empty project is omni.conf's alone, which is what peer
	// delivery limits come from. It is asked before every model call, so a new limit
	// applies at once. An error stops them, as a budget that can't be read can't be
	// kept to. Nil means there is none.
	Budget func(event.ProjectID) (Budget, error)
	// ScheduleDefaults is what a project's settings say a schedule made in it starts
	// with, where its spec says nothing. Nil says nothing.
	ScheduleDefaults func(event.ProjectID) schedule.Spec
	// Secrets is what the daemon knows to be secret by value, which the outbound checks
	// take out of every message between sessions. Nil means its environment.
	Secrets func() *tools.Secrets
	// ExternalSandbox says sandbox.external is on in omni.conf, so a native session
	// starting now runs its commands with no sandbox of omni's. It is asked as each
	// one starts, and the answer goes on its record for good. Nil means off.
	ExternalSandbox func() bool
	// APIStyle says which API style a model speaks as config has it now, and false if
	// that can't be told. session.fork asks it, so a fork to a model of another style
	// is refused at the call. Nil means no fork is refused for its model.
	APIStyle func(project event.ProjectID, model string) (string, bool)
	// ModelAllowed says why a session in a project can't run on a model, or nil if it
	// can: the organization's allow-list, read as it is now. session.create and
	// session.fork ask it, so a model the org doesn't allow is refused at the call,
	// as well as when the session runs. Nil allows any.
	ModelAllowed func(project event.ProjectID, model string) error
	// NetworkAllowed says why no session may have the network turned on, or nil if
	// one may: the organization's policy, read as it is now. session.grantNetwork
	// asks it. Nil allows it.
	NetworkAllowed func() error
	// OrgPolicy is the organization's policy as it is now: its [redact] paths are kept
	// out of everything that leaves the device. Nil is no organization.
	OrgPolicy func() org.Status
	// Status says whether a native session would run now. It's asked on every
	// daemon.status, and clients poll that while a person sets things up.
	Status func() StatusResult
	// TakesImages says whether a session in a project on a model would be shown
	// pictures, as config and a gateway's list have it. Nil goes by the model's name.
	TakesImages func(event.ProjectID, string) bool
	// ImageLongEdge says what an attached picture is scaled down to in a project.
	// Nil, or 0 from it, is the default.
	ImageLongEdge func(event.ProjectID) int
	// Settings answers for this machine's setup. Without it those methods fail.
	Settings Settings
	// Peers sends what has to go to paired devices through the relays. Nil is a
	// daemon with no relays.
	Peers Peers
	// Remote sends messages to sessions on paired devices. Nil is a daemon with no
	// relays: an address on another device reaches nobody.
	Remote RemoteMail
	// Links is the project links with paired devices. Nil is a daemon with no
	// relays, which has none: no project is linked, and the peer.link* methods say so.
	Links Links
	// PeerControl opens remote control streams to paired devices, for
	// remote.connect. Nil is a daemon with no relays.
	PeerControl PeerControl
	// Wrapped starts Claude Code and Codex for session.create. Without it a session
	// that names an agent is refused.
	Wrapped Wrapped
	// Artifacts keeps attached files. Without it a file is refused.
	Artifacts *artifacts.Store
	Writers   string // where launch processes put their sockets; empty for none
	// WriterSecret is what this daemon proves itself with to a launch process's
	// writer socket (Host.ExpectDaemon). Without it, only a writer in this process
	// takes anything from it.
	WriterSecret []byte
	Version      string // the daemon's build
	Device       string // this machine's name, where there's no Names to say
	Logger       *log.Logger
	// Spend is the day ledger every session's spending goes in, wrapped agents' from
	// their proxies and native sessions' from here. Breakers is where trips and the
	// clearances a person gives are kept. Nil keeps neither: a day then counts native
	// sessions alone, and a trip is only lifted by raising the limit in omni.conf.
	Spend    *breaker.Day
	Breakers *breaker.Store
	// SummaryFile is where session summaries are kept between runs. They can
	// always be rebuilt, so with none set they just start empty.
	SummaryFile string
	// MCPAuth is where a person signs in to HTTP MCP servers. Without it the
	// mcpAuth methods say so.
	MCPAuth MCPAuth
	// MCPCommands finds the stdio servers a person binds secrets to. Without it the
	// methods for those say so.
	MCPCommands MCPCommands
	// WrappedBrowser is omni's browser for a wrapped session the person launched with
	// it. Nil means no wrapped session has one.
	WrappedBrowser WrappedBrowser
	// Policy makes the rules a wrapped session's messages go under, from its record and
	// its log. Without it they go under none, which allows nothing.
	Policy func(ctx context.Context, meta event.SessionMeta, entries []event.Entry) (policy.Engine, error)
	// Schedules keeps schedules. Without it there are none, and the methods say so.
	Schedules *schedule.Store
	// Memory keeps each project's notes. Without it sessions have no memory, and the
	// methods say so.
	Memory *memory.Files
	// ProjectArtifacts keeps versioned project answers and shared knowledge. Nil disables it.
	ProjectArtifacts *artifacts.ProjectStore
	// NotificationWindow replaces the default 30-second topic coalescing window.
	NotificationWindow time.Duration
	// SessionFiles is the directory each session's files are under, the store's root.
	// session.scrub looks there for bodies and output. Empty means it looks only at logs.
	SessionFiles string
	// Blobs is the store of content shared between sessions. Nil means session.gc and
	// session.scrub leave blobs alone.
	Blobs *sessionlog.Blobs
	// Checkpoints removes native sessions' checkpoint stores for session.gc and
	// session.scrub. Nil leaves them alone.
	Checkpoints CheckpointStores
	// Retention is sessions.retention_days, asked each time. Nil means
	// DefaultRetention. Zero means nothing is deleted for its age on its own, and
	// session.gc needs an age.
	Retention func() time.Duration
	// CaptureRetention is sessions.capture_retention_days, asked each time. Nil, or
	// below zero, means DefaultCaptureRetention. It is never longer than a Retention
	// above zero.
	CaptureRetention func() time.Duration
	// Changed hears that a session's log grew, from whichever process wrote it. It is
	// called with a writer's lock held, so it must only make a note and return. Nil
	// means nothing listens.
	Changed func(event.SessionID)
	// Now replaces the clock. Nil means the real one.
	Now func() time.Time
}

// Server speaks the protocol to any number of clients.
type Server struct {
	sharingHTTP *http.Server
	// sharingMu orders a named client's calls against a change to sharing: such a
	// change waits for calls already in flight from named clients, and none starts
	// until it is done and they are cut off. The owner's own calls never take it.
	sharingMu sync.RWMutex
	sharing   sharingCache
	searching *searching
	// orgPolicy is the last read of the org's policy, for what goes out.
	orgPolicy orgCache
	// watching is who follows each session from a shared client or paired device.
	watching     watching
	cfg          Config
	hub          *hub
	roster       *roster
	sums         *summaries
	http         *http.Server
	writeTimeout time.Duration
	helloTimeout time.Duration
	watchBacklog int
	// settleAtStart clears up what the last daemon left, as Serve starts.
	settleAtStart bool
	// settled is closed once Serve's clean-up of the last daemon's sessions, and every
	// run it started, is under way. Tests wait on it to know that a start has had its
	// say, instead of sleeping and hoping.
	settled chan struct{}
	// grantsFor supplies the trusted owner socket grants. Enrolled clients and
	// paired-device clients have separate authenticated, scoped grants.
	grantsFor func(ClientInfo) []string

	// procs, peerOf, self, tokenKey and now are what a tainted session's approvals
	// are checked with: see approvaltoken.go.
	procs  processTable
	peerOf func(net.Conn) int
	// uidOf and uid are who may use the socket: the kernel's word on the user at the
	// other end, and this daemon's own. See uidListener.
	uidOf    func(net.Conn) (uint32, bool)
	uid      uint32
	self     int
	tokenKey []byte
	now      func() time.Time
	// askPerson asks the person in a prompt of the daemon's own, nil where there is
	// none; confirms keeps those prompts from piling up (confirm.go).
	askPerson func(context.Context, string) (bool, error)
	confirms  confirms
	// peerToken and signedApp are how the signed app's own press is told from
	// anything else's (onepress.go): the kernel's audit token for a socket's other
	// end, and whether the process a token names is that app.
	peerToken func(net.Conn) (appsig.Token, error)
	signedApp func(appsig.Token) error

	// createMu makes "find it or make it" one step, so that a retry overlapping
	// the first attempt finds a whole session. Every session.create and
	// session.fork on the daemon waits for it, so nothing that reads a repo runs
	// under it.
	createMu sync.Mutex
	// mailMu serializes peer admissions, including their persistent channel accounting.
	mailMu    sync.Mutex
	mailLogs  map[string][]breaker.ChannelEntry
	mailTrips map[string]breaker.Trip
	// wakesRunning is each peer's wake that is running now, by pinned key, under
	// mailMu: one at a time per peer, so two asks can't spend the same budget.
	wakesRunning map[string]event.SessionID
	// wakeMu has one wake's ending written at a time, so a wake's answer goes once.
	wakeMu sync.Mutex
	// gcMu has one session.gc run at a time, the daemon's own or a person's.
	gcMu sync.Mutex
	// wrappedMu is createMu for sessions with an agent, whose start takes longer.
	wrappedMu sync.Mutex

	sweepEvery time.Duration
	killGrace  time.Duration
	killWait   time.Duration
	// cancelGrace is how long a cancelled session has before it's stopped by force.
	cancelGrace time.Duration
	stopSweep   context.CancelFunc
	swept       sync.WaitGroup

	// bridgeGate says whether the bridge may run, as bridge.Gate does.
	bridgeGate  func() error
	bridgeReads turns // a session's turn to read its inbox
	// launchTrees holds the launch processes whose children end with them, by *remote:
	// see endWithLaunch.
	launchTrees sync.Map

	// planChecked is a test hook: see mcp.Options.PlanChecked.
	planChecked func()

	topics *topicService
	sched  *scheduler

	paneOnce  sync.Once
	paneState *panes

	mu    sync.Mutex
	conns map[*conn]struct{}
	// memoryWatch is the connections that asked for memory.changed, by project.
	memoryWatch map[*conn]event.ProjectID
	stopMemory  func()
	bridges     []*http.Server // guarded by mu
	// wrappedBrowsers are the browsers of wrapped sessions launched with one.
	wrappedBrowsers map[event.SessionID]*wrappedBrowser
	running         map[event.SessionID]bool             // sessions Native is running
	tasks           map[event.SessionID]*tools.Processes // the background commands of those
	// leftBehind are the sessions a run of which left something running out of omni's
	// sight. The next run of the session starts knowing it: what outlived a command
	// still has what that command was approved with, whichever run it was. The session's
	// log says so too, for the next daemon; this is for a log that couldn't be written.
	leftBehind map[event.SessionID]bool
	stops      map[event.SessionID]*runStop
	// children are the sessions started by a spawn that have yet to have a result.
	children map[event.SessionID]*childRun
	// spawns is a tree's turn to start a child: see oneSpawn.
	spawns turns
	// settling holds sessions Native is clearing up, and whether someone has asked
	// for a run in the meantime.
	settling map[event.SessionID]bool
	closed   bool
	wg       sync.WaitGroup

	// runs is what every session Native runs is under, and stop ends them.
	runs context.Context
	stop context.CancelFunc
}

// New returns a Server. Nothing is listening until Serve.
func New(cfg Config) *Server {
	runs, stop := context.WithCancel(context.Background())
	s := &Server{
		runs:          runs,
		stop:          stop,
		searching:     newSearching(),
		running:       map[event.SessionID]bool{},
		tasks:         map[event.SessionID]*tools.Processes{},
		leftBehind:    map[event.SessionID]bool{},
		stops:         map[event.SessionID]*runStop{},
		children:      map[event.SessionID]*childRun{},
		cancelGrace:   cancelGrace,
		cfg:           cfg,
		writeTimeout:  writeTimeout,
		helloTimeout:  helloTimeout,
		settleAtStart: true,
		settled:       make(chan struct{}),
		settling:      map[event.SessionID]bool{},
		watchBacklog:  watchBacklog,
		sweepEvery:    sweepEvery,
		killGrace:     killGrace,
		killWait:      killWait,
		grantsFor:     func(ClientInfo) []string { return []string{grantAll} },
		conns:         map[*conn]struct{}{},
		memoryWatch:   map[*conn]event.ProjectID{},
		bridgeGate:    bridge.Gate,
		procs:         kernelProcs{},
		peerOf:        peer.Of,
		uidOf:         peer.UID,
		uid:           uint32(os.Getuid()),
		self:          os.Getpid(),
		tokenKey:      newTokenKey(),
		now:           time.Now,
		askPerson:     askPersonFor(),
		peerToken:     appsig.PeerToken,
	}
	s.signedApp = signedAppFor(cfg.Version)
	if cfg.Now != nil {
		s.now = cfg.Now
	}
	if projects, ok := cfg.Projects.(interface {
		SetSharingValidator(func(entries, previous []event.SharingEntry) error)
	}); ok {
		projects.SetSharingValidator(s.checkSharing)
	}
	s.sums = newSummaries(cfg.Sessions, cfg.SummaryFile, cfg.Logger)
	s.hub = newHub(cfg.Sessions, s.sums, cfg.Writers, s.logf)
	s.hub.secret = cfg.WriterSecret
	s.hub.runs = runs
	s.roster = newRoster(s)
	s.watching.touch = s.roster.touch
	s.sched = newScheduler(s)
	s.topics = newTopicService(s)
	if cfg.Memory != nil {
		s.stopMemory = cfg.Memory.Watch(s.memoryChanged)
	}
	s.hub.changed = func(id event.SessionID) {
		s.topics.touch(id)
		s.roster.touch(id)
		s.sched.touched(id)
		if cfg.Changed != nil {
			cfg.Changed(id)
		}
	}
	s.http = &http.Server{
		Handler:           websocket.Server{Handshake: checkOrigin, Handler: s.serveConn},
		ReadHeaderTimeout: headerTimeout,
		ErrorLog:          cfg.Logger,
		ConnContext:       s.connContext,
	}
	s.sharingHTTP = &http.Server{
		Handler: websocket.Server{Handshake: checkOrigin, Handler: func(ws *websocket.Conn) {
			ws.MaxPayloadBytes = maxFrame
			who, _ := ws.Request().Context().Value(connPeerKey{}).(connPeer)
			s.serveFrames(wsFrames{ws}, func(c *conn) { c.sharingOnly, c.sharingPeer = true, procID{who.pid, who.start} })
		}}, ReadHeaderTimeout: headerTimeout, ErrorLog: cfg.Logger,
		ConnContext: s.connContext,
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
	s.sums.start()
	s.sched.start()
	s.topics.resume(s.cfg.ProjectArtifacts)
	s.settleSessions()
	err := s.http.Serve(&uidListener{Listener: ln, s: s})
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
	if s.stopMemory != nil {
		s.stopMemory()
	}
	bridges := s.bridges
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	if stopSweep != nil {
		stopSweep()
	}
	err := errors.Join(s.http.Close(), s.sharingHTTP.Close())
	for _, b := range bridges {
		b.Close()
	}
	s.stop()
	for _, c := range conns {
		c.cancel()
	}
	s.wg.Wait()
	s.swept.Wait()
	s.endTakeovers()
	s.closeWrappedBrowsers()
	s.hub.hangUp()
	s.sums.stop()
	return err
}

func (s *Server) serveConn(ws *websocket.Conn) {
	ws.MaxPayloadBytes = maxFrame
	who, _ := ws.Request().Context().Value(connPeerKey{}).(connPeer)
	s.serveFrames(wsFrames{ws}, func(c *conn) { c.peer = who })
}

// serveFrames serves one client on t until it hangs up, with setup filling in who
// it is before anything runs.
func (s *Server) serveFrames(t FrameConn, setup func(*conn)) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		t.Close()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := newConn(s, t, ctx, cancel)
	setup(c)
	s.conns[c] = struct{}{}
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()

	c.run()

	s.mu.Lock()
	delete(s.conns, c)
	delete(s.memoryWatch, c)
	s.mu.Unlock()
}

// nativeWriter is the session's writer if this daemon holds it and it is native, so
// that Native may run it. A session a launch process holds has a runner already.
func (s *Server) nativeWriter(ctx context.Context, l *live) (event.SessionMeta, *writer) {
	if s.cfg.Native == nil {
		return event.SessionMeta{}, nil
	}
	if _, ok := l.w.(*remote); ok {
		return event.SessionMeta{}, nil
	}
	meta, err := s.cfg.Sessions.Get(ctx, l.id)
	if err != nil || meta.Kind != nativeKind {
		return event.SessionMeta{}, nil
	}
	w, err := localWriter(ctx, l.w)
	if err != nil {
		s.logf("session %s: %v", l.id, err)
		return event.SessionMeta{}, nil
	}
	return meta, w
}

// prepare readies a session that is about to take input.
func (s *Server) prepare(ctx context.Context, l *live) error {
	meta, w := s.nativeWriter(ctx, l)
	if w == nil {
		return nil
	}
	return s.cfg.Native.Prepare(ctx, s.nativeSession(ctx, meta, w))
}

func (s *Server) nativeSession(ctx context.Context, meta event.SessionMeta, w *writer) NativeSession {
	n := &nest{s: s, id: meta.ID}
	return NativeSession{Meta: meta, Tree: s.treeOf(ctx, meta), Log: w, Lease: w.lease, Delta: s.Delta, Nest: n, Mail: n, Own: slices.Concat(s.sched.servers(meta.ID), s.memoryServers(meta.ID)), Memory: s.memoryBlock(meta.ProjectID)}
}

// treeOf finds the top of a session's tree. A parent that can't be read, or a chain
// that loops, ends the climb where it is: this only decides who shares slots fairly.
func (s *Server) treeOf(ctx context.Context, meta event.SessionMeta) event.SessionID {
	seen := map[event.SessionID]bool{meta.ID: true}
	for meta.Parent != nil && !seen[meta.Parent.Session] {
		parent, err := s.cfg.Sessions.Get(ctx, meta.Parent.Session)
		if err != nil {
			break
		}
		seen[parent.ID] = true
		meta = parent
	}
	return meta.ID
}

// drive makes sure something is running a session the caller has a use of. The
// run has a use of its own, which is what keeps the lease when the last client
// leaves. It says false when the session can't run for a reason of its own, which a
// run going again needs to know: then nothing else will end the one before it.
func (s *Server) drive(l *live) bool {
	meta, w := s.nativeWriter(s.runs, l)
	if w == nil {
		return false
	}
	// A wake's fork runs only once startWake has started it, and never after it
	// finished, whatever else asks.
	if meta.Wake != nil && (!w.has(wakeStarted) || w.has(wakeFinished)) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if asked, ok := s.settling[l.id]; ok && !asked {
		s.settling[l.id] = true
	}
	if stop := s.stops[l.id]; stop != nil {
		stop.asked++
	}
	if s.closed || s.running[l.id] {
		// A run already going ends the session's work, and a daemon going down
		// leaves its sessions for the next one to settle.
		return true
	}
	run := s.hub.held(l.id)
	if run == nil {
		return false
	}
	s.running[l.id] = true
	ctx, cancel := context.WithCancel(s.runs)
	stop := &runStop{cancel: cancel, done: make(chan struct{})}
	s.stops[l.id] = stop
	w.takeOver()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.hub.done(run)
		defer cancel()
		session := s.nativeSession(s.runs, meta, w)
		session.Tasks = &tools.Processes{}
		s.mu.Lock()
		s.tasks[l.id] = session.Tasks
		if s.leftBehind[l.id] {
			session.Tasks.LeftBefore()
		}
		s.mu.Unlock()
		err := s.cfg.Native.Run(ctx, session)
		if err != nil {
			s.logf("session %s stopped: %v", l.id, err)
		}
		s.mu.Lock()
		delete(s.tasks, l.id)
		if session.Tasks.LeftBehind() {
			s.leftBehind[l.id] = true
		}
		s.mu.Unlock()
		again := s.finishRun(run, w, stop, err)
		close(stop.done)
		if again {
			if s.drive(run) {
				return // that run ends this one's work, and says so when it does
			}
			// The session has work and no run, so nothing else will end this one.
			s.logf("session %s has more to do, and couldn't run again", l.id)
		}
		// A daemon going down ends every run, and that says nothing about any of
		// them. They are for the next daemon to settle.
		if s.runs.Err() == nil {
			s.unanswered(run, err)
			s.runEnded(run, meta, err)
			s.sched.runEnded(l.id, err)
		}
	}()
	return true
}

// finishRun ends a run, and says whether the session has work for another. Input that
// arrived as the run was deciding to stop found it still here, and so started nothing,
// which is why the log is read while it still is: a message read here was sent to a
// running session, and one that comes after this returns finds none, and waits. Anyone
// who asks in between wrote what the last read missed, so it's read again. A run that
// failed goes again only if someone asked since, or it would never stop failing, and a
// resume that lands as it fails is someone asking.
func (s *Server) finishRun(l *live, w *writer, stop *runStop, why error) bool {
	for {
		s.mu.Lock()
		asked := stop.asked
		s.mu.Unlock()
		again := (why == nil || asked > 0 && s.runs.Err() == nil) && s.hasWork(l)
		s.mu.Lock()
		if !again && stop.asked != asked {
			s.mu.Unlock()
			continue
		}
		delete(s.running, l.id)
		delete(s.stops, l.id)
		w.driven.Store(false)
		s.mu.Unlock()
		return again
	}
}

// Settled is closed once Serve has finished clearing up what the last daemon left.
// It exists for tests of a restart, which have no other event to wait on when the
// right outcome is that nothing happens.
func (s *Server) Settled() <-chan struct{} { return s.settled }

// settleSessions clears up the native sessions the last daemon left in the middle of
// something, however it ended. Nothing here runs a model: carrying on costs money,
// so a stopped turn and waiting input both stay put until a person asks.
func (s *Server) settleSessions() {
	if s.cfg.Native == nil || !s.settleAtStart {
		close(s.settled)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		close(s.settled)
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(s.settled)
		metas, err := s.cfg.Sessions.List(s.runs, event.SessionFilter{})
		if err != nil {
			s.logf("resume sessions: %v", err)
			return
		}
		var awaited []event.SessionID
		for _, meta := range metas {
			if meta.Kind != nativeKind {
				continue
			}
			heard, err := s.settleSession(meta.ID)
			if err != nil && s.runs.Err() == nil {
				s.logf("settle session %s: %v", meta.ID, err)
			}
			if heard {
				awaited = append(awaited, meta.ID)
			}
		}
		// Wakes a crash or a stop cut off end now, before anything could drive them.
		s.recoverWakes(metas)
		// Unlike a turn a person was waiting on, nobody is going to ask for these, and
		// they only go on spending what their tree allows. They wait for every session
		// to be settled, so that none runs into a log that is being cleared up.
		for _, meta := range metas {
			// A firing's children go by its schedule, which this start has held.
			if meta.Kind != nativeKind || meta.Parent == nil || meta.Parent.Schedule != "" {
				continue
			}
			if err := s.resumeChild(meta); err != nil && s.runs.Err() == nil {
				s.logf("resume session %s: %v", meta.ID, err)
			}
		}
		for _, id := range awaited {
			if !s.sched.wasFiring(id) {
				s.driveByID(id)
			}
		}
	}()
}

// driveByID is drive for a caller with no use of the session.
func (s *Server) driveByID(id event.SessionID) {
	l, err := s.hub.use(s.runs, id)
	if err != nil {
		if s.runs.Err() == nil {
			s.logf("session %s: %v", id, err)
		}
		return
	}
	defer s.hub.done(l)
	s.drive(l)
}

// settleSession clears up one session, and says whether a child left it something it
// was meant to wake for, which it would have heard if not for the restart.
func (s *Server) settleSession(id event.SessionID) (bool, error) {
	// From the summary, because this runs for every native session at every start,
	// and the summary has read only what is new since the last.
	sum, err := s.sums.latest(s.runs, id)
	if err != nil {
		return false, err
	}
	r := &sum.fold.work
	if !r.Needed() {
		return r.Awaited(), nil
	}
	l, err := s.hub.use(s.runs, id)
	if err != nil {
		return false, err
	}
	defer s.hub.done(l)
	meta, w := s.nativeWriter(s.runs, l)
	if w == nil {
		return false, nil
	}
	// Clearing up isn't running, so the session goes on reading as stopped.
	s.mu.Lock()
	if s.closed || s.running[id] {
		s.mu.Unlock()
		return r.Awaited(), nil
	}
	s.running[id] = true
	s.settling[id] = false
	s.mu.Unlock()

	err = s.cfg.Native.Settle(s.runs, s.nativeSession(s.runs, meta, w))

	s.mu.Lock()
	asked := s.settling[id]
	delete(s.settling, id)
	delete(s.running, id)
	s.mu.Unlock()
	// Someone sent input or asked to carry on while this held the session.
	if asked {
		s.drive(l)
	}
	return r.Awaited(), err
}

func (s *Server) hasWork(l *live) bool {
	_, w := s.nativeWriter(s.runs, l)
	if w == nil {
		return false
	}
	checks, err := w.runChecks(s.runs)
	return err == nil && checks.hasWork
}

// runningNow reports whether a run has the session, or is about to have it back. A
// session being settled has none yet.
func (s *Server) runningNow(id event.SessionID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, settling := s.settling[id]
	return s.running[id] && !settling
}

// unanswered fails a request to compact that a run has ended without answering.
// Whoever asked is waiting on the log, and no run is coming to tell them.
func (s *Server) unanswered(l *live, why error) {
	_, w := s.nativeWriter(s.runs, l)
	if w == nil {
		return
	}
	if !w.compactionWanted() {
		return
	}
	text := "could not compact: the session stopped first"
	if why != nil {
		text = "could not compact: " + why.Error()
	}
	id, err := randomItemID()
	if err == nil {
		item := event.Item{ID: id, Body: event.Notice{Level: "warn", Code: loop.NoticeCompactionFailed, Text: text}}
		_, err = w.once(s.runs, item, guardNone)
	}
	if err != nil {
		s.logf("session %s: answer a request to compact: %v", l.id, err)
	}
}

// canCarryOn is hasWork, and a stopped turn too. Someone has asked, so a run can take
// up what a start left, or close a turn it can't carry on.
func (s *Server) canCarryOn(l *live) bool {
	_, w := s.nativeWriter(s.runs, l)
	if w == nil {
		return false
	}
	checks, err := w.runChecks(s.runs)
	return err == nil && (checks.hasWork || checks.recovery)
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

// sandboxMode puts on a native session's record what will confine its commands,
// before the record is written. It's the one place sandbox.external comes in.
func (s *Server) sandboxMode(meta *event.SessionMeta) {
	if s.cfg.ExternalSandbox != nil && s.cfg.ExternalSandbox() {
		meta.Sandbox = event.SandboxExternal
	}
}

// startedExternal logs a session that started with no sandbox of omni's, once it
// exists. The session's own log says so on every run: see daemon.Native.
func (s *Server) startedExternal(meta event.SessionMeta) {
	if meta.Sandbox == event.SandboxExternal {
		s.logf("api: session %s started with sandbox.external on: omni won't sandbox its commands, and only this machine's own isolation holds them", meta.ID)
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logger != nil {
		s.cfg.Logger.Printf(format, args...)
	}
}

// uidListener is on each socket this server is given to serve: the owner's, the
// sharing one and the bridge's. The daemon's other sockets (writers', MCP, egress)
// aren't behind it and rely on directory modes and secrets. It refuses a connection
// from another user, as a second line behind the socket's 0700 directory and 0600
// mode: if those are ever loosened, or the socket is reached through a descriptor
// passed on, the kernel's word on who connected still holds. A connection whose user
// the kernel won't name is refused too, and so is one that isn't a Unix socket's or
// that hides its descriptor, so that wrapping a listener can't switch this off.
type uidListener struct {
	net.Listener
	s *Server
}

func (l *uidListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		// Another network is never asked: what a TCP socket says to the question
		// means nothing.
		var uid uint32
		var ok bool
		if addr := c.LocalAddr(); addr != nil && addr.Network() == "unix" {
			uid, ok = l.s.uidOf(c)
		}
		if ok && uid == l.s.uid {
			return c, nil
		}
		if ok {
			l.s.logf("api: refused a connection from user %d: this daemon is user %d's", uid, l.s.uid)
		} else {
			l.s.logf("api: refused a connection whose user the kernel wouldn't name")
		}
		c.Close()
	}
}
