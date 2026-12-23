// Package loop runs a native session: it turns input on the log into model calls
// and tool calls, and writes down everything that happens.
//
// The log decides. A Session keeps nothing it couldn't read back, which is why a
// crash costs nothing but the call in flight, and why input needs no queue: a
// message is on the log the moment it is accepted, and the next request picks it
// up. It only has to enter at a step boundary, which is what a response's slot is
// for. See step.
//
// A tool call goes through three places, in order. It is on the log, durably,
// before it runs. It runs. Its outcome is on the log before the next request. A
// call that got no further than the first is never run again: on resume it is
// reported as unknown, to the model and the user, and the model decides.
package loop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/policy"
	folders "github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/skills"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Notice codes. Commands are notices, so the log says what was asked and when,
// and turns are notices, so what a session is doing is a fold of its log.
const (
	NoticeInterrupt     = "session_interrupt"
	NoticeCancelled     = "session_cancelled"
	NoticeResumed       = "session_resumed"
	NoticeForked        = event.NoticeForked        // a fork starts live, whatever it copied
	NoticeModelSwitched = event.NoticeModelSwitched // a person chose another model, from the next turn
	NoticeRouted        = event.NoticeRouted        // a child runs on another model by a route
	NoticeRouteRefused  = "route_refused"           // a route for a child was refused, so it stays on its parent's model

	NoticeTurnStarted     = "turn_started"
	NoticeTurnCompleted   = "turn_completed"
	NoticeTurnInterrupted = "turn_interrupted"
	NoticeTurnFailed      = "turn_failed"

	NoticeRetry           = "model_retry"
	NoticeOutcomeUnknown  = "tool_outcome_unknown"
	NoticeWaiting         = "waiting_for_capacity"     // a request is queued; its model_call ends the wait
	NoticeStopped         = "response_stopped"         // it ended early, and the turn with it
	NoticeCommandsEnded   = "child_commands_ended"     // a child stopped waiting for its background commands
	NoticeLeftRunning     = "commands_left_running"    // something a command started outlived it: every later step asks
	NoticeEmptyAnswer     = "response_empty"           // a response after tool results had nothing in it, and the turn ended there
	NoticeInstructions    = "project_instructions"     // something is wrong with them
	NoticeMCPConfig       = "mcp_config"               // something is wrong with the project's MCP servers
	NoticeSkills          = "skills"                   // something is wrong with the project's skills
	NoticeMemory          = "memory"                   // something is wrong with the project's memory files
	NoticeSkillLoaded     = "skill_loaded"             // the model read a skill's body
	NoticeCannotRun       = "session_cannot_run"       // a run couldn't start, and its input waits
	NoticeSandbox         = "sandbox_unavailable"      // as NoticeCannotRun: there's no sandbox to run in
	NoticeGatewayGone     = "gateway_gone"             // as NoticeCannotRun: its gateway was removed, and nothing went there
	NoticeTurnRetried     = "turn_retried"             // a person asked for the failed turn again, with no new message
	NoticeRealCredentials = "real_credentials_allowed" // config let this run use a real provider's credentials
	NoticeSandboxExternal = "sandbox_external"         // sandbox.external: omni doesn't sandbox this run's commands
	NoticeTreeLimit       = "tree_limit"               // the tree's limits stopped this session
	NoticeBudget          = "budget_exceeded"          // a budget stopped this session
	NoticeAskUnanswered   = "ask_unanswered"           // the parent's run ended, and left a question
	NoticeChildLeft       = "child_not_cancelled"      // a stopped turn couldn't cancel a child waiting on it
	NoticeEventHeld       = "event_held"               // the tree's limits kept a message from starting a turn

	NoticeCompactionRequested = "compaction_requested"    // a command: compact at the next chance
	NoticeCompactionSkipped   = "compaction_skipped"      // a request found nothing to compact
	NoticeCompactionFailed    = "compaction_failed"       // this try came to nothing, and the session goes on
	NoticeCompactionStopped   = "compaction_stopped"      // repeated tries gained nothing, so no more this turn
	NoticeNoOriginals         = "compaction_no_originals" // the model can't be given what was compacted

	NoticeTodoStale = "todo_stale" // the list has work left and hasn't changed in a long while

	NoticeNoCheckpoint = "checkpoint_failed"   // a snapshot didn't happen, so a revert can't go through it
	NoticeTaintedTasks = "tainted_tasks"       // commands from before the taint are still running
	NoticeTooLongToAsk = "approval_too_long"   // a step too long for the person's dialog went back to the agent
	NoticeReverted     = "checkpoint_reverted" // someone took the working tree back

	NoticeNoMCPScript = "mcp_script_unavailable" // native.mcp_script is on, and this run can't have it
)

// Limits are a session's bounds. A zero field takes its default.
type Limits struct {
	MaxTokens   int           // a response's size
	MaxSteps    int           // model calls in one turn
	MaxAttempts int           // tries at one model call
	Backoff     time.Duration // the wait before the first retry; it doubles
	MaxBackoff  time.Duration // the longest wait
	RetryBudget time.Duration // all the waiting one model call may do
	Grace       time.Duration // how long an interrupted tool has to stop
	IdleTimeout time.Duration // how long a session with nothing to do stays open
	AskCheck    time.Duration // how often a child waiting on an answer checks its tree's limits
	EventSettle time.Duration // how long a child's progress waits for the rest of a burst
	// ChildCommandWait is how long a child whose turn is over waits for its background
	// commands before it ends them unfinished and reports.
	ChildCommandWait time.Duration
	// ContextWindow is how many tokens of context the model takes. Too low only
	// compacts early.
	ContextWindow int64
	// CompactAtPercent is how much of the window a session can fill, with room for a
	// reply, before it has to compact. It can choose to sooner: see pressure.due.
	CompactAtPercent int
	CacheTTL         time.Duration // how long a provider's cache lasts unused

	// MaxResponseBytes bounds all a response's stream events together, as encoded.
	MaxResponseBytes int

	// MaxSkills and MaxSkillBytes bound the block of skills sent with every request.
	MaxSkills     int
	MaxSkillBytes int
	// MaxMemoryBytes bounds the block of the project's notes sent with every request.
	MaxMemoryBytes int
}

func (l Limits) withDefaults() Limits {
	set := func(v *time.Duration, d time.Duration) {
		if *v == 0 {
			*v = d
		}
	}
	if l.MaxTokens == 0 {
		l.MaxTokens = 16000
	}
	if l.MaxSteps == 0 {
		l.MaxSteps = 200
	}
	if l.MaxResponseBytes == 0 {
		// Far past any max_tokens, and an entry this size still fits a client's frame.
		l.MaxResponseBytes = 8 << 20
	}
	if l.MaxAttempts == 0 {
		l.MaxAttempts = 5
	}
	if l.MaxSkills == 0 {
		l.MaxSkills = 100
	}
	if l.MaxSkillBytes == 0 {
		l.MaxSkillBytes = 8 << 10
	}
	if l.MaxMemoryBytes == 0 {
		l.MaxMemoryBytes = memory.IndexBytes
	}
	set(&l.Backoff, 500*time.Millisecond)
	set(&l.MaxBackoff, 30*time.Second)
	set(&l.RetryBudget, 5*time.Minute)
	// A command gets five seconds from SIGTERM to SIGKILL, and one to drain. A
	// tool that has run out of this has been given all of that.
	set(&l.Grace, 7*time.Second)
	set(&l.IdleTimeout, 10*time.Minute)
	set(&l.AskCheck, 5*time.Second)
	set(&l.EventSettle, 2*time.Second)
	set(&l.ChildCommandWait, DefaultChildCommandWait)
	set(&l.CacheTTL, 5*time.Minute)
	if l.ContextWindow == 0 {
		l.ContextWindow = 200000
	}
	if l.CompactAtPercent == 0 {
		l.CompactAtPercent = 90
	}
	return l
}

// DefaultChildCommandWait is how long a child waits for its background commands once
// its turn is over. A server or a watcher never ends by itself, and a parent waiting on
// the child's result would wait for ever.
const DefaultChildCommandWait = 5 * time.Minute

// DefaultLimits are what a session gets from a zero Limits.
func DefaultLimits() Limits { return Limits{}.withDefaults() }

const (
	// followRetry and maxFollowRetry are how often a run reads the log for itself
	// while it can't subscribe, which is how long an interrupt can take then.
	followRetry    = 50 * time.Millisecond
	maxFollowRetry = time.Second
)

// Log is what a session needs of its log. Whatever owns the log serves it, so the
// session's items pass through the same writer as everyone else's.
type Log interface {
	project.Log
	Subscribe(ctx context.Context, from uint64) (sessionlog.Subscription, error)
}

// RequestStore keeps the bodies a model_call refers to.
type RequestStore interface {
	PutRequest(thread event.ThreadID, body []byte) (event.BlobRef, error)
	// Sync makes a body durable, which has to happen before anything naming it is
	// logged.
	Sync(ref event.BlobRef) error
}

// Config is what a Session is built from.
type Config struct {
	// Parked is a test hook: where a test that checks "nothing happened" waits for the
	// session to have looked at its log as far as seq, started nothing and settled to
	// wait, in place of a sleep. Nil is none, and nothing else reads it.
	Parked func(id event.SessionID, seq uint64)

	Meta     event.SessionMeta
	Log      Log
	Lease    sessionlog.Lease
	Provider provider.Provider
	// Capacity is the provider account the session's requests count against, and is
	// required: without it there is nothing to send them through.
	Capacity *capacity.Account
	// Tree is the top of the session's tree, which capacity shares out by. Empty
	// means the session is its own.
	Tree     event.SessionID
	Requests RequestStore
	// Secrets is what the daemon knows to be secret by value, which tools keep from
	// the model and the log. Nil means what is in its environment.
	Secrets *tools.Secrets
	// OutputDir keeps the full output of commands too long for their result. It
	// has to be somewhere the sandbox lets read reach.
	OutputDir string
	// Scratch is the folder the session's commands get as TMPDIR, which they can
	// write and read and which reading doesn't taint. The model is told of it, so
	// what it unpacks, renders or copies stays out of the person's folders and it
	// doesn't ask to leave the sandbox to use /tmp. Empty means it isn't told.
	Scratch string
	// ImageRoot is the sessions directory, where the images tools show a model are
	// kept. Empty means a session's tools show none.
	ImageRoot string
	// Sandbox confines the session's tools, and is required: without one they
	// refuse to run.
	Sandbox tools.Sandbox
	// Documents serves `omni doc` to the session's commands. Nil means they have
	// none, and `omni doc` in them says so.
	Documents tools.Documents
	// NoCheckNote leaves out the documents note's ask to check the figures a second
	// way. For evals only, to measure what that sentence does; false in a shipped
	// daemon.
	NoCheckNote bool
	// UserSettings is the user's Claude Code settings file, for MCP servers they've
	// configured for themselves. Empty means there are none.
	UserSettings string
	// Gate answers a tool's approval requests. A session without one has nobody
	// to ask, so anything that needs asking doesn't happen.
	Gate tools.Gate
	// Policy says what the session may do. Nil means omni's defaults, never nothing:
	// no session runs without one.
	Policy policy.Engine
	// Nest is the daemon's side of the session's tree. A session without one can't
	// start children, and has no limits but its own.
	Nest Nest
	// Mail carries messages to other sessions. A session without one can't send any.
	Mail Mail
	// Deltas receives previews of output still being produced. It must not block.
	Deltas func(event.Delta)
	// Checkpoints keeps the working tree so that a turn can be shown and undone. Nil
	// means nothing is kept.
	Checkpoints *checkpoint.Store
	// Trash is where the edit tool puts a file it deletes, so that the person can
	// take it back. Nil removes files outright, which only tests choose.
	Trash *trash.Trash
	// DocGuard checks the Office files a turn changed, through Checkpoints, and
	// the model is told what it found before its next step. Nil checks nothing.
	DocGuard DocumentGuard
	// MCPAuth is the daemon's sign-ins for HTTP MCP servers, if it has any.
	MCPAuth mcp.Auth
	// FirstParty launches omni's own MCP servers. Nil means a session has none.
	FirstParty *firstparty.Launcher
	// MCPLimits is what config says about those servers, by name. It is asked when a
	// run first reads them, and if it can't answer the run has none, since a server
	// someone turned off can't be told from the rest. Nil means nobody has said anything.
	MCPLimits func() (map[string]config.MCPLimit, error)
	// OwnServers are the daemon's own, reached in-process. They go last, and config can
	// narrow them as it can any other.
	OwnServers []mcp.Server
	// Memory tells the session what its project has noted: the block that goes in the
	// tail, from the notes as they are now. The daemon makes it, for the session's
	// project, and it says nothing if policy turns memory off. Nil means the session
	// is told nothing.
	Memory func(ctx context.Context, maxBytes int) (memory.Block, error)
	// MCPScript runs mcp_script's scripts, which the session has as a tool of its own
	// when this is set (native.mcp_script). Nil is the tool off, the default.
	MCPScript *mcp.ScriptRunner
	Limits    Limits
	// ReasoningEffort is what the session's model is asked for. Empty leaves it to the
	// model. Like the response limit it is frozen with the session's prefix.
	ReasoningEffort string
	// Thinking says whether an Anthropic model that takes adaptive thinking is asked
	// for it. Nil asks. It is frozen with the session's prefix too.
	Thinking *bool
	// Images says whether the session's model takes images, if config says. Nil leaves
	// it to the model's name. It is frozen with the session's prefix too.
	Images *bool
	// ImageLongEdge is what a picture is scaled down to before the model is shown
	// it. Zero is the default.
	ImageLongEdge int
	// SubagentModel is what a new child runs on if the call that starts it names no
	// model. Empty means the session's own.
	SubagentModel string
	// Route says where a segment of this session's work that would run on from goes
	// instead, and why any route for it was refused. It is asked only for a fresh
	// child that would run on the session's own model: never for the session itself,
	// a fork, a wake or a compaction. Nil routes nothing.
	Route func(seg routing.Segment, from string) (routing.Decision, bool, []error)
	// Now replaces the clock, for what reaches the model.
	Now func() time.Time
	// Processes is the table of this run's background commands, for whoever wants to
	// reach them from outside. Nil makes one.
	Processes *tools.Processes
	// TaskDir holds what they print, out of the reach of the session's tools.
	TaskDir string
}

// Session runs one session. It is good for one Run.
type Session struct {
	cfg       Config
	lim       Limits
	workspace string
	model     string
	family    string
	tools     map[string]tools.Tool
	extra     []tools.Tool // added to the set, for tests
	ledger    *edit.Ledger
	procs     *tools.Processes
	// leftNoted says the log holds NoticeLeftRunning: read there as the run started,
	// or written by this run.
	leftNoted   atomic.Bool
	mcp         *mcp.Servers
	skills      atomic.Pointer[skills.Catalog]        // as of the latest refresh
	callNames   map[event.ToolCallID]event.ToolCallID // what the latest response's calls go by
	showImages  bool                                  // this batch's tools can show the model images
	priority    capacity.Priority                     // the running turn's
	unchecked   bool                                  // a model call ended since the daemon last said to go on
	gatewayGone bool                                  // this run's API refused to send: only a new run can
	cutInARow   int                                   // responses this turn that ran out of output tokens mid-call, in a row

	// view and proj are what steps ask of the log, kept from one step to the next
	// so that each reads only what is new.
	view view
	proj project.Projector

	logCtx context.Context // what log writes run under, which an interrupt doesn't end
	outer  context.Context // what Run was given: its end is the daemon stopping
	stop   context.CancelFunc
	wake   chan struct{} // input may have arrived
	over   atomic.Bool   // the session was cancelled

	tainted    atomic.Bool // the log says so, as of the latest look; it never clears
	taintMu    sync.Mutex
	taintedBy  []event.TaintKind // the kinds of taint the log has, as of the latest look, under taintMu
	taintFrom  map[string]bool   // the ways in the log has marked, by source, under taintMu
	marking    sync.Mutex        // one tool's mark at a time, so a way in is marked once
	taintRead  atomic.Uint64     // where the next look at the log starts
	docRefused atomic.Value      // the turn in which omni doc last said it can't do something
	tasksNoted atomic.Bool       // a person has been told what taint found already running

	noCheckpoints atomic.Bool    // this folder can't be kept, so this run stops trying
	documents     sync.WaitGroup // document checks still running
	warnedOnce    atomic.Bool    // a failed snapshot has been reported

	mu     sync.Mutex
	turn   *activeTurn
	failed error // the log can't be written, so nothing else may happen

	arrived  chan struct{} // closed by the next thing a waiting tool could want
	mailSeen atomic.Uint64 // the latest peer message follow has seen, for noteWaiting

	// Test hooks: where a test that checks "nothing happened" waits for the thing
	// that would have made it happen, in place of a sleep. Neither is read by
	// anything else.
	followed   atomic.Uint64 // the latest entry follow has finished observing
	askScanned atomic.Uint64 // the latest entry a waiting ask has weighed, or its mark
}

// activeTurn is the turn in progress.
type activeTurn struct {
	id     event.TurnID
	seq    uint64 // where it started
	cancel context.CancelFunc
	cut    *cutIn // the step a message sent now would cut off
	now    uint64 // the latest message sent now in this turn
	// mailNoted is the latest mailSeen this turn's notices have looked at.
	mailNoted uint64
	// started is when this run of it began, which the delete check compares with
	// the time a file was made.
	started time.Time
	// refused says a client said no in this turn, stopped that the no asked to stop,
	// and stopNoted that the model has been told: see stop.go.
	refused, stopped, stopNoted bool
}

// New returns a Session. Nothing happens until Prepare or Run.
func New(cfg Config) (*Session, error) {
	if cfg.Meta.Role == event.RoleWake && cfg.Sandbox != nil && len(cfg.Meta.Folders) > 0 {
		cfg.Sandbox = tools.ProjectReader{Sandbox: cfg.Sandbox, Root: cfg.Meta.Folders[0].Path}
	}

	workspace, err := Workspace(cfg.Meta)
	if err != nil {
		return nil, err
	}
	if cfg.Sandbox == nil {
		return nil, fmt.Errorf("loop: session %s has no sandbox", cfg.Meta.ID)
	}
	if cfg.Capacity == nil {
		return nil, fmt.Errorf("loop: session %s has no model capacity", cfg.Meta.ID)
	}
	if cfg.Policy == nil {
		cfg.Policy = policy.New(policy.Layers{})
	}
	if cfg.Tree == "" {
		cfg.Tree = cfg.Meta.ID
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	s := &Session{
		cfg:       cfg,
		lim:       cfg.Limits.withDefaults(),
		workspace: workspace,
		model:     cfg.Meta.Model,
		family:    cfg.Provider.Family(),
		ledger:    edit.NewLedger(),
		procs:     cfg.Processes,
		logCtx:    context.Background(),
		outer:     context.Background(),
		stop:      func() {},
		wake:      make(chan struct{}, 1),
		arrived:   make(chan struct{}),
	}
	if s.procs == nil {
		s.procs = &tools.Processes{}
	}
	s.procs.Dir, s.procs.Wake, s.procs.Left = cfg.TaskDir, s.nudge, s.leftRunning
	s.mcp = mcp.New(mcp.Options{
		OutputDir: cfg.OutputDir,
		Secrets:   cfg.Secrets,
		Auth:      cfg.MCPAuth,
		Project:   string(cfg.Meta.ProjectID),
		Load:      s.loadServers,
		Folders:   s.folders,
		Sampler:   s.sample,
		Tainted:   func() bool { tainted, _ := s.taintNow(); return tainted },
		TaintedBy: func() []event.TaintKind { _, by := s.taintNow(); return by },
		Said:      s.said,
		Record:    s.recordItem,
		Authorize: AuthorizeCall,
		Script:    cfg.MCPScript,
	})
	return s, nil
}

// loadServers is the MCP servers a session has: the user's own, then the project's,
// then omni's, which nothing below them can take the place of.
func (s *Session) loadServers() ([]mcp.Server, error) {
	user, inProject, err := configuredServers(s.workspace, s.cfg.UserSettings, s.cfg.Sandbox.CheckRead)
	if inProject == nil && err != nil {
		return nil, err
	}
	servers := mcp.Merge(user, inProject, mcp.Shipped(s.cfg.FirstParty), s.cfg.OwnServers)
	if s.cfg.MCPLimits == nil {
		return servers, err
	}
	limits, limitErr := s.cfg.MCPLimits()
	if limitErr != nil {
		return nil, errors.Join(err, limitErr)
	}
	return mcp.Limited(servers, limits), err
}

// configuredServers reads the servers configured for a workspace, as a session there
// sees them: the user's own, and the project's, less any that would take one of the
// user's names or addresses (err says which). inProject is nil when the project's
// files can't be read, and err for the user's alone leaves it.
func configuredServers(workspace, userSettings string, allowed func(string) error) (user, inProject []mcp.Server, err error) {
	dirs, root, err := projectDirs(workspace)
	if err != nil {
		return nil, nil, err
	}
	inProject, err = mcp.Load(dirs, root, allowed)
	if err != nil {
		return nil, nil, err
	}
	if inProject == nil {
		inProject = []mcp.Server{}
	}
	if userSettings != "" {
		user, err = mcp.LoadUser(userSettings, workspace)
	}
	inProject, shadowed := mcp.Unshadowed(user, inProject)
	return user, inProject, errors.Join(err, shadowed)
}

// StdioServer is a stdio server named in a workspace's configuration, as a session
// there would launch it, for a person binding a secret to it. It reads what the
// person can, not what a session's sandbox lets it, so a server a session can't see
// can be found here and will never match.
func StdioServer(workspace, userSettings, name string) (mcp.Server, error) {
	user, inProject, err := configuredServers(workspace, userSettings, func(string) error { return nil })
	if inProject == nil {
		return mcp.Server{}, err
	}
	for _, s := range mcp.Merge(user, inProject) {
		if s.Name != name {
			continue
		}
		switch {
		case s.Problem != "":
			return mcp.Server{}, fmt.Errorf("%s can't be used: %s", name, s.Problem)
		case s.Launch() == nil:
			return mcp.Server{}, fmt.Errorf("%s isn't a stdio server: an HTTP server takes omni mcp login or omni mcp token", name)
		}
		return s, nil
	}
	if err != nil {
		return mcp.Server{}, err
	}
	return mcp.Server{}, fmt.Errorf("no server called %s is configured here", name)
}

// folders is what the session can reach right now, grants included.
func (s *Session) folders() []event.Folder {
	if s.cfg.Meta.Role == event.RoleWake {
		return s.cfg.Meta.Folders
	}

	entries, err := s.cfg.Log.Read(s.logCtx, 0, 0)
	if err != nil {
		return s.cfg.Meta.Folders
	}
	return folders.WithGrants(s.cfg.Meta.Folders, entries)
}

// Workspace is where a session works: its first read-write folder. Tools resolve
// relative paths against it, so a session without one can't run.
func Workspace(meta event.SessionMeta) (string, error) {
	for _, f := range meta.Folders {
		if f.Access == event.AccessRW || meta.Role == event.RoleWake {
			return f.Path, nil
		}
	}
	return "", fmt.Errorf("loop: session %s has no read-write folder", meta.ID)
}

// HasWork reports whether a log has something a session should run for: what
// WouldTurn says, or a request to compact.
func HasWork(entries []event.Entry) bool {
	var w Work
	for _, e := range entries {
		w.Add(e)
	}
	return w.HasWork()
}

// WouldTurn reports whether a run would go on to spend on more than it was started
// for: input no model has seen, a message waiting to be delivered, a turn that died
// partway through a task, or a call or task that nothing is left to finish.
func WouldTurn(entries []event.Entry) bool {
	var w Work
	for _, e := range entries {
		w.Add(e)
	}
	return w.WouldTurn()
}

// NeedsRecovery reports whether a log stops in the middle of something, which is
// what a process that died leaves. Input that was only waiting isn't enough: that
// can be old, and the person who sent it may not want it answered now.
func NeedsRecovery(entries []event.Entry) bool {
	var r Recovery
	for _, e := range entries {
		r.Add(e)
	}
	return r.Needed()
}

// Recovery is NeedsRecovery for a log too long to hold: it takes entries one at a
// time and keeps only what is still open.
type Recovery struct {
	over, inTurn, compact bool
	calls                 map[event.ToolCallID]bool
	tasks                 map[event.TaskID]bool
	mail                  inbox.Tally // from children, and meant to start a turn
}

// RecoveryReads reports whether Add does anything with a kind.
func RecoveryReads(k event.Kind) bool {
	switch k {
	case event.KindNotice, event.KindToolCall, event.KindTask, event.KindCompaction, event.KindPeerMessage, event.KindUserMessage:
		return true
	}
	return false
}

// Add takes the next entry of the log.
func (r *Recovery) Add(e event.Entry) {
	if _, answered := AnswerToCompaction(e); answered {
		r.compact = false
	}
	switch b := e.Item.Body.(type) {
	case event.PeerMessage:
		if b.Authority == inbox.AuthorityChild && !b.Quiet {
			r.mail.Add(e)
		}
	case event.UserMessage:
		r.mail.Add(e)
	case event.Notice:
		r.mail.Add(e)
		switch b.Code {
		case NoticeCancelled:
			r.over = true
		case NoticeForked:
			r.over, r.compact = false, false
		case NoticeResumed:
			r.over = false
		case NoticeCompactionRequested:
			r.compact = true
		case NoticeTurnStarted:
			r.inTurn = true
		case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
			r.inTurn = false
		}
	case event.ToolCall:
		if r.calls == nil {
			r.calls = map[event.ToolCallID]bool{}
		}
		if open(b.Status) {
			r.calls[b.ToolCallID] = true
		} else {
			delete(r.calls, b.ToolCallID)
		}
	case event.Task:
		if r.tasks == nil {
			r.tasks = map[event.TaskID]bool{}
		}
		if event.TaskFinished(b.State) {
			delete(r.tasks, b.TaskID)
		} else {
			r.tasks[b.TaskID] = true
		}
	}
	// So that an empty Recovery is the zero one, however it got there.
	if len(r.calls) == 0 {
		r.calls = nil
	}
	if len(r.tasks) == 0 {
		r.tasks = nil
	}
}

// Needed reports whether the log so far stops in the middle of something.
func (r *Recovery) Needed() bool {
	return !r.over && (r.inTurn || r.compact || len(r.calls) > 0 || len(r.tasks) > 0)
}

// CompactionWanted reports whether a request is still unanswered, even if ended.
func (r *Recovery) CompactionWanted() bool { return r.compact }

// Awaited reports whether the log so far holds something a child sent to start a turn,
// which the daemon that accepted it didn't get to.
func (r *Recovery) Awaited() bool { return !r.over && r.mail.Len() > 0 }

// RecoveryState is a Recovery as it is kept on disk.
type RecoveryState struct {
	Over    bool               `json:"over,omitempty"`
	InTurn  bool               `json:"inTurn,omitempty"`
	Compact bool               `json:"compact,omitempty"`
	Calls   []event.ToolCallID `json:"calls,omitempty"`
	Tasks   []event.TaskID     `json:"tasks,omitempty"`
	Mail    []event.ItemID     `json:"mail,omitempty"`
}

// State is what Recovery has taken in so far.
func (r *Recovery) State() RecoveryState {
	return RecoveryState{
		Over: r.over, InTurn: r.inTurn, Compact: r.compact,
		Calls: slices.Sorted(maps.Keys(r.calls)), Tasks: slices.Sorted(maps.Keys(r.tasks)), Mail: r.mail.Waiting(),
	}
}

// Recovery goes on from a state.
func (s RecoveryState) Recovery() Recovery {
	r := Recovery{over: s.Over, inTurn: s.InTurn, compact: s.Compact, mail: inbox.TallyOf(s.Mail)}
	for _, id := range s.Calls {
		if r.calls == nil {
			r.calls = map[event.ToolCallID]bool{}
		}
		r.calls[id] = true
	}
	for _, id := range s.Tasks {
		if r.tasks == nil {
			r.tasks = map[event.TaskID]bool{}
		}
		r.tasks[id] = true
	}
	return r
}

// Clone is a Recovery that goes on apart from this one.
func (r *Recovery) Clone() Recovery {
	return Recovery{over: r.over, inTurn: r.inTurn, compact: r.compact, calls: maps.Clone(r.calls), tasks: maps.Clone(r.tasks), mail: r.mail.Clone()}
}

// Settle does the part of a run that costs nothing and needs nobody: it stops what
// the last run left going and says what became of it. It asks no model anything, so
// a daemon can do it at every start. A turn that could carry on stays open for
// someone to ask for that.
func (s *Session) Settle(ctx context.Context) error {
	o := newOpening()
	if err := s.prepare(ctx, o); err != nil {
		return err
	}
	s.logCtx = context.WithoutCancel(ctx)
	s.outer = ctx
	if o.over {
		return nil
	}
	resume, err := o.abandoned(ctx, s.cfg.Log)
	if err != nil {
		return err
	}
	if err := s.recover(o, resume); err != nil {
		return err
	}
	// Whoever asked has gone with the daemon they asked, and nobody is here to spend for.
	// Not so a request logged under this lease: this daemon took it while it was still
	// settling, and the run that follows answers it.
	if o.compact && o.compactEpoch != s.cfg.Lease.Epoch() {
		_, err = s.notify("", "warn", NoticeCompactionFailed, "could not compact: the daemon stopped first")
	}
	return err
}

// Run drives the session until it is cancelled, ctx ends or it has been idle for
// the idle timeout. An idle session keeps running while it has commands in the
// background, because ending it would kill them. A child doesn't wait to be idle:
// it has one task, and what it ends with is its result. Run returns an error only if
// the session had to stop: the log couldn't be written, or the lease was lost.
func (s *Session) Run(ctx context.Context) (err error) {
	o := newOpening()
	restore := s.ledger.Restoring(s.workspace)
	if err := s.prepare(ctx, o); err != nil {
		return s.ending(ctx, err)
	}
	s.logCtx = context.WithoutCancel(ctx)
	s.outer = ctx
	ctx, s.stop = context.WithCancel(ctx)
	defer s.stop()

	// The ledger needs the calls and diffs that opening drops, so it reads the log as
	// far as opening has, and from there they read it together.
	end := o.next
	if _, err := Stream(ctx, s.cfg.Log, 0, func(e event.Entry) error {
		if e.Seq >= end {
			return errEnough
		}
		restore(e.Item)
		s.leftBefore(e.Item)
		return nil
	}); err != nil && !errors.Is(err, errEnough) {
		return s.ending(ctx, err)
	}
	o.also = func(e event.Entry) { restore(e.Item); s.leftBefore(e.Item) }
	if err := o.catchUp(ctx, s.cfg.Log); err != nil {
		return s.ending(ctx, err)
	}
	o.also = nil
	if o.over {
		return nil
	}

	// A session that has been told to stop has to hear about it even while it is
	// waiting on a model, so the log is followed from here on.
	follow, stopFollowing := context.WithCancel(ctx)
	var following sync.WaitGroup
	following.Go(func() { s.follow(follow, o.last+1) })
	defer func() {
		// A check still running belongs to this run: its finding goes on the log
		// before the run lets go of it.
		s.documents.Wait()
		stopFollowing()
		following.Wait()
		err = errors.Join(err, s.shutdown())
	}()

	var resume *startedTurn
	abandoned, err := o.abandoned(ctx, s.cfg.Log)
	if err != nil {
		return s.ending(ctx, err)
	}
	if abandoned {
		resume = o.turn
	}
	if err := s.recover(o, resume != nil); err != nil {
		return err
	}
	return s.drive(ctx, resume)
}

// drive runs turns as there is input for them, after finishing the one in resume.
func (s *Session) drive(ctx context.Context, resume *startedTurn) error {
	idle := time.NewTimer(s.lim.IdleTimeout)
	defer idle.Stop()
	var waiting childWait
	defer waiting.stop()
	var settling <-chan time.Time
	settled := false
	for {
		if ctx.Err() != nil {
			return s.ending(ctx, nil)
		}
		entries, err := s.cfg.Log.Read(ctx, 0, 0)
		if err != nil {
			return s.ending(ctx, err)
		}
		// Nothing is running here, or the one in resume is yet to, and that is the only
		// time a message goes in. A resumed turn ends first, as any other would.
		if resume == nil {
			if CompactionWanted(entries) {
				if err := s.compactIdle(ctx, lastSeq(entries)); err != nil {
					return err
				}
				continue
			}
			posted, err := s.postTaskEvents()
			if err != nil {
				return err
			}
			if posted {
				continue
			}
			if !onlyProgress(entries) {
				settling, settled = nil, false
			} else if !settled {
				if settling == nil {
					settling = time.After(s.lim.EventSettle)
				}
				select {
				case <-ctx.Done():
					return s.ending(ctx, nil)
				case <-s.wake:
				case <-settling:
					settled = true
				}
				continue
			}
			delivered, err := s.deliver(ctx, entries)
			if err != nil {
				return err
			}
			if delivered {
				continue
			}
		}
		if resume == nil && unseenInput(entries) {
			// A model chosen since this run started is the next turn's, and only a run
			// that starts on it has its API: this one ends, and the daemon starts that.
			if to := SwitchedIn(entries); to != "" && to != s.model {
				return nil
			}
		}
		if resume != nil || unseenInput(entries) {
			turn := resume
			resume = nil
			if err := s.runTurn(ctx, turn); err != nil {
				return err
			}
			// A session with commands running stays for them, as an idle one does.
			if s.gatewayGone && s.procs.Running() == 0 && !s.procs.EventsWaiting() {
				return nil
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(s.lim.IdleTimeout)
			continue
		}
		if s.cfg.Meta.Parent != nil || s.cfg.Meta.Role == event.RoleWake {
			done, err := s.childDone(entries, &waiting)
			if err != nil {
				return s.ending(ctx, err)
			}
			if done {
				return nil
			}
		}
		if s.cfg.Parked != nil {
			s.cfg.Parked(s.cfg.Meta.ID, lastSeq(entries))
		}
		select {
		case <-ctx.Done():
			return s.ending(ctx, nil)
		case <-waiting.over():
		case <-s.wake:
		case <-idle.C:
			if s.procs.Running() == 0 && !s.procs.EventsWaiting() {
				return nil
			}
			idle.Reset(s.lim.IdleTimeout)
		}
	}
}

// childDone says a child's run is over. It ends with its work: when it has had its
// turn and nothing it started is still running. Its result goes to its parent then, so
// a command it left in the background finishes, and the child hears how and has a turn
// for it, before it reports. A child that was stopped (its parent's stop, a person's,
// or a cancel) is over at once, and what it left running ends with it: that is what
// stopping delegated work means. Nor does it wait past ChildCommandWait: a server or a
// watcher never ends, so those are ended unfinished then, and its result says which.
// entries is the log as drive last read it, which this needs no more of.
func (s *Session) childDone(entries []event.Entry, w *childWait) (bool, error) {
	if s.procs.Running() == 0 && !s.procs.EventsWaiting() {
		w.stop()
		return true, nil
	}
	if stoppedSinceTurn(entries) {
		return true, nil
	}
	if !w.started() {
		w.start(s.lim.ChildCommandWait)
		return false, nil
	}
	if !w.passed() {
		return false, nil
	}
	_, err := s.notify("", "warn", NoticeCommandsEnded, unfinished(entries, s.procs.RunningTasks(), s.lim.ChildCommandWait))
	return true, err
}

// childWait times how long a child has waited for its background commands since its
// turn was first over with some still running. A turn the commands' news starts
// doesn't restart it, or a command whose watch keeps matching would never be ended.
type childWait struct {
	from  time.Time
	limit time.Duration
	t     *time.Timer
}

func (w *childWait) started() bool { return w.t != nil }

func (w *childWait) start(limit time.Duration) {
	w.from, w.limit, w.t = time.Now(), limit, time.NewTimer(limit)
}

func (w *childWait) passed() bool { return w.t != nil && time.Since(w.from) >= w.limit }

// over fires once the limit has passed. A child not waiting has nothing to fire.
func (w *childWait) over() <-chan time.Time {
	if w.t == nil {
		return nil
	}
	return w.t.C
}

func (w *childWait) stop() {
	if w.t != nil {
		w.t.Stop()
		w.t = nil
	}
}

// unfinished says which background commands a child ended unfinished, with each
// command's text from the bash call that started it.
func unfinished(entries []event.Entry, tasks []event.TaskID, waited time.Duration) string {
	commands := map[event.TaskID]string{}
	for _, e := range entries {
		call, ok := e.Item.Body.(event.ToolCall)
		if !ok || call.Tool != "bash" || len(call.RawOutput) == 0 {
			continue
		}
		var out struct {
			TaskID event.TaskID `json:"taskId"`
		}
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(call.RawOutput, &out) == nil && out.TaskID != "" && json.Unmarshal(call.RawInput, &in) == nil {
			commands[out.TaskID] = in.Command
		}
	}
	names := make([]string, len(tasks))
	for i, id := range tasks {
		names[i] = string(id)
		if c := commands[id]; c != "" {
			if len(c) > 200 {
				c = c[:200] + "..."
			}
			names[i] += " (" + c + ")"
		}
	}
	return fmt.Sprintf("background commands still running %s after the child's turn ended were stopped unfinished: %s",
		waited, strings.Join(names, ", "))
}

// stoppedSinceTurn reports whether the last turn was interrupted, or a stop came
// after it ended, when there was no turn for it to interrupt.
func stoppedSinceTurn(entries []event.Entry) bool {
	for _, e := range slices.Backward(entries) {
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeTurnInterrupted, NoticeInterrupt:
				return true
			case NoticeTurnCompleted, NoticeTurnFailed:
				return false
			}
		}
	}
	return false
}

// ending is what Run returns once ctx has ended or a read has failed.
func (s *Session) ending(ctx context.Context, err error) error {
	if failed := s.failure(); failed != nil {
		return failed
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// shutdown ends what the session owns. Background commands die here, which is why
// an idle session stays open while it has any. MCP servers are started again when
// they are next wanted. A daemon going down loses them, and the model hears at the
// next turn, since a handle it still holds has stopped meaning anything.
func (s *Session) shutdown() error {
	ctx, cancel := context.WithTimeout(s.logCtx, s.lim.Grace)
	defer cancel()
	s.mcp.Close()
	if !s.stopping() {
		err := s.procs.Shutdown(ctx)
		return errors.Join(err, s.noteLeft())
	}
	err := s.procs.Abandon(ctx)
	_, posted := s.postTaskEvents()
	return errors.Join(err, posted, s.noteLeft())
}

// leftRunningText is NoticeLeftRunning's words.
const leftRunningText = "A command this session ran left something running that omni couldn't stop. omni asks before every command and edit for the rest of this session."

// leftRunning is the session's Processes' Left: something a command started outlived
// it. It goes on the log as it happens, so the next run, of this daemon or the next,
// reads it there (leftBefore), whatever becomes of this one. The log refuses writes
// once one failed, so a daemon also keeps what its runs left for their next run.
func (s *Session) leftRunning() {
	_ = s.noteLeft()
}

// noteLeft writes NoticeLeftRunning if something was left running and the log
// doesn't say so yet.
func (s *Session) noteLeft() error {
	if !s.procs.LeftBehind() || s.leftNoted.Load() {
		return nil
	}
	if _, err := s.notify("", "warn", NoticeLeftRunning, leftRunningText); err != nil {
		return err
	}
	s.leftNoted.Store(true)
	return nil
}

// leftBefore takes in an earlier run's NoticeLeftRunning: what it left may still run,
// with what it was approved with, so nothing goes unasked beside it.
func (s *Session) leftBefore(item event.Item) {
	if n, ok := item.Body.(event.Notice); ok && n.Code == NoticeLeftRunning {
		s.procs.LeftBefore()
		s.leftNoted.Store(true)
	}
}

// follow watches the log for what concerns a running session. Everything comes
// through here, so a command takes effect whoever submitted it. It lasts as long as
// the run: a session that stopped hearing the log couldn't be stopped, so when a
// subscription fails it reads the log itself until one works.
func (s *Session) follow(ctx context.Context, from uint64) {
	wait := followRetry
	for ctx.Err() == nil {
		sub, err := s.cfg.Log.Subscribe(ctx, from)
		if err == nil {
			for e := range sub.Entries() {
				from = e.Seq + 1
				s.observe(e)
				wait = followRetry
			}
			// A reader that falls behind starts again from where it was.
			if errors.Is(sub.Err(), sessionlog.ErrGap) {
				continue
			}
		}
		if entries, err := s.cfg.Log.Read(ctx, from, 0); err == nil {
			for _, e := range entries {
				from = e.Seq + 1
				s.observe(e)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, maxFollowRetry)
	}
}

func (s *Session) observe(e event.Entry) {
	defer s.followed.Store(e.Seq)
	switch b := e.Item.Body.(type) {
	case event.UserMessage:
		if b.Source != event.SourceSystem {
			s.nudge()
		}
		if b.Now() {
			s.cutInNow(e)
		}
	case event.PeerMessage:
		s.mailSeen.Store(max(s.mailSeen.Load(), e.Seq))
		s.nudge()
		s.announce()
		if b.Urgent {
			s.interrupt(e)
		}
	case event.Notice:
		switch b.Code {
		case NoticeAskUnanswered:
			s.announce()
		case NoticeCompactionRequested, NoticeTurnRetried:
			s.nudge()
		case NoticeInterrupt:
			s.interrupt(e)
			s.nudge() // a child waiting on its commands between turns is over at a stop
		case NoticeCancelled:
			s.over.Store(true)
			s.stop()
		}
	}
}

// nudge tells an idle session to look at its log.
func (s *Session) nudge() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// interrupt ends the running turn. A turn ID names the one that was meant, so an
// interrupt that arrives after its turn is over doesn't stop the next one. One from
// before the turn began is runTurn's to find, on the log.
func (s *Session) interrupt(e event.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.turn; t != nil && e.Seq > t.seq && (e.TurnID == "" || e.TurnID == t.id) {
		t.cancel()
	}
}

// fail stops the session: a native session never runs unrecorded.
func (s *Session) fail(err error) error {
	s.mu.Lock()
	if s.failed == nil {
		s.failed = err
	}
	err = s.failed
	s.mu.Unlock()
	s.stop()
	return err
}

func (s *Session) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// add writes one item, and stops the session if it can't.
func (s *Session) add(turn event.TurnID, id event.ItemID, body event.Body) (event.Entry, error) {
	if err := s.failure(); err != nil {
		return event.Entry{}, err
	}
	e, err := s.cfg.Log.Append(s.logCtx, s.cfg.Lease.Epoch(), event.Item{ID: id, Version: event.Version, Body: body, TurnID: turn})
	if err != nil {
		return event.Entry{}, s.fail(fmt.Errorf("loop: write %s: %w", id, err))
	}
	return e, nil
}

// recordItem logs an item that belongs to the session and not to any turn.
func (s *Session) recordItem(item event.Item) error {
	_, err := s.add("", item.ID, item.Body)
	return err
}

// notify logs a notice for clients. The ID has nothing to say, and is never
// repeated, because an entry with an old ID would update that notice.
func (s *Session) notify(turn event.TurnID, level, code, text string) (event.Entry, error) {
	return s.add(turn, event.ItemID("note:"+randomID()), event.Notice{Level: level, Code: code, Text: text})
}

func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails
	return hex.EncodeToString(b[:])
}

func lastSeq(entries []event.Entry) uint64 {
	if len(entries) == 0 {
		return 0
	}
	return entries[len(entries)-1].Seq
}

// ended reports whether the session has been cancelled and not resumed. A fork
// brings its source's cancel with it, and is live all the same.
func ended(entries []event.Entry) bool {
	over := false
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeCancelled:
				over = true
			case NoticeResumed, NoticeForked:
				over = false
			}
		}
	}
	return over
}

// unseenInput reports whether input arrived after the last request was fixed. A
// response's slot is where its request stopped reading, so everything past the
// last slot is news to the model, whatever became of that response. Input from
// the session itself never starts anything. Nor does input an interrupt was
// honoured against: a turn stopped before its first slot leaves none, and starting
// another for the same input would undo the interrupt.
// SwitchedIn is the model the latest switch in entries chose, or "" if none has
// since the session's fork, if it is one: a fork's own model is on its record.
func SwitchedIn(entries []event.Entry) string {
	to := ""
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok {
			to = SwitchedBy(to, n)
		}
	}
	return to
}

// SwitchedBy is the model chosen as of n, given the one chosen before it.
func SwitchedBy(to string, n event.Notice) string {
	switch {
	case n.Code == NoticeForked:
		return ""
	case n.Code == NoticeModelSwitched && n.Switch != nil:
		return n.Switch.To
	}
	return to
}

// Switched says which model a person last chose for a session, if one has been
// since its fork. It reads the whole log once.
func Switched(ctx context.Context, log project.Log) (string, error) {
	to := ""
	_, err := Stream(ctx, log, 0, func(e event.Entry) error {
		if n, ok := e.Item.Body.(event.Notice); ok {
			to = SwitchedBy(to, n)
		}
		return nil
	})
	return to, err
}

func unseenInput(entries []event.Entry) bool {
	var w Work
	for _, e := range entries {
		w.Add(e)
	}
	return w.UnseenInput()
}

// CanRetry reports whether the last turn failed with its question still the latest
// thing the model was sent, so that running it again needs no new message. Anything
// after the failure, a message from the person or another turn, settles it.
func CanRetry(entries []event.Entry) bool {
	var w Work
	failed := false
	for _, e := range entries {
		w.Add(e)
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			if b.Source != event.SourceSystem {
				failed = false
			}
		case event.Notice:
			switch b.Code {
			case NoticeTurnFailed:
				failed = true
			case NoticeTurnStarted, NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnRetried, NoticeForked:
				failed = false
			}
		}
	}
	return failed && !w.recovery.over && w.input.EndsInInput()
}

// interruptWaiting reports whether the log holds an interrupt for a turn that came
// too early for follow to deliver it: before the turn started, or before it was
// registered. Before the turn, newer input outranks it, as that is what the turn is
// for. Inside the turn nothing does, and a turn that ended has answered any older.
func interruptWaiting(entries []event.Entry, turn event.TurnID) bool {
	inside := true
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			if !inside && b.Source != event.SourceSystem {
				return false
			}
		case event.Notice:
			switch b.Code {
			case NoticeInterrupt:
				if e.TurnID == "" || e.TurnID == turn {
					return true
				}
			case NoticeTurnStarted:
				if e.TurnID == turn {
					inside = false
				}
			case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
				return false
			}
		}
	}
	return false
}

// slotOf finds the first entry of a response. Its later entry is what fills it.
func slotOf(entries []event.Entry, id event.ItemID) int {
	for i, e := range entries {
		if e.Item.ID == id {
			return i
		}
	}
	return -1
}

// abandoned reports whether the log stops inside a turn with something for the
// model to answer, which means the process running it died.
func abandoned(entries []event.Entry) bool {
	if !turnOpen(entries) {
		return false
	}
	input, err := project.EndsInInput(entries)
	return err == nil && input
}

// dangling reports whether the log says a call or a background task is still going.
// A run that ends settles its own, so these were left by one that died.
func dangling(entries []event.Entry) bool {
	calls := map[event.ToolCallID]event.ToolStatus{}
	tasks := map[event.TaskID]event.TaskState{}
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.ToolCall:
			calls[b.ToolCallID] = b.Status
		case event.Task:
			tasks[b.TaskID] = b.State
		}
	}
	for _, status := range calls {
		if open(status) {
			return true
		}
	}
	for _, state := range tasks {
		if !event.TaskFinished(state) {
			return true
		}
	}
	return false
}

// loadImage reads an image the log names, for a request.
func (s *Session) loadImage(img event.Image) ([]byte, bool) {
	if s.cfg.ImageRoot == "" {
		return nil, false
	}
	// A picture of a page goes only to the session that took it.
	if img.Capture && img.Session != s.cfg.Meta.ID {
		return nil, false
	}
	return tools.LoadImage(s.cfg.ImageRoot, img)
}

// loadCapture reads a capture's text the log names, for a request. Only this
// session's own are found.
func (s *Session) loadCapture(c event.Capture) ([]byte, bool) {
	if s.cfg.ImageRoot == "" {
		return nil, false
	}
	return tools.LoadCapture(s.cfg.ImageRoot, s.cfg.Meta.ID, c)
}

// shown is the captures one request was built with, page text and pictures, by
// digest.
type shown []string

// loaders are loadImage and loadCapture, noting each capture they hand over.
func (s *Session) loaders(seen *shown) (func(event.Image) ([]byte, bool), func(event.Capture) ([]byte, bool)) {
	image := func(img event.Image) ([]byte, bool) {
		data, ok := s.loadImage(img)
		if ok && img.Capture {
			*seen = append(*seen, img.SHA256)
		}
		return data, ok
	}
	capture := func(c event.Capture) ([]byte, bool) {
		data, ok := s.loadCapture(c)
		if ok {
			*seen = append(*seen, c.SHA256)
		}
		return data, ok
	}
	return image, capture
}

// RequestRemover is a RequestStore that can remove what it holds, as the daemon's
// capture sweep does.
type RequestRemover interface {
	RemoveAll(why string) error
}

// outlived removes the session's stored requests if a capture the last one was built
// with has gone since. The sweep that removed the capture removed the stored
// requests with it, but a request built before that and stored after would keep the
// page past its time.
func (s *Session) outlived(seen shown) error {
	r, ok := s.cfg.Requests.(RequestRemover)
	if !ok || len(seen) == 0 {
		return nil
	}
	for _, sha := range seen {
		if !tools.CaptureKept(s.cfg.ImageRoot, s.cfg.Meta.ID, sha) {
			return r.RemoveAll(tools.CaptureRequestsGone)
		}
	}
	return nil
}
