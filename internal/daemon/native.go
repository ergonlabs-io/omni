package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Native runs native sessions inside the daemon.
type Native struct {
	// drawnResults is, by session, what its drawn check has found of the PDFs it
	// saw (a func(hash string) *docs.DrawnInput): live during a run, and as the
	// run left it after, for the document pane.
	drawnResults sync.Map
	// Root is the sessions directory, which a session's files live under.
	Root string
	// OmniHome is omni's home, where the document worker stages its engine.
	// Empty means the default.
	OmniHome string
	// Omni is this daemon's own binary, which a bare `omni` in a session's commands
	// runs: see sandbox.Options.Omni. Empty leaves their PATH as it came.
	Omni string
	// Trash is the person's Trash, where a file the edit tool deletes or a revert
	// takes away goes. The sandbox's floor keeps every command out of it. Nil removes
	// those files outright, which only tests choose.
	Trash *trash.Trash
	// Org is the organization's policy as it is now, which binds a run's folders and
	// network. Nil is this device's, for OmniHome.
	Org func() org.Status
	// DocumentEngine is the installed document engine that `omni doc` uses. With
	// none installed, `omni doc` reads and compares documents but can't edit,
	// render or open them in the engine.
	DocumentEngine documentengine.Bundle
	// DocumentStage is the daemon's one staged copy of the engine, shared by every
	// session's `omni doc`. Nil gives each session a copy of its own.
	DocumentStage *docs.Stage
	// Helpers is where the document workers sessions start are written down while
	// they run, so that the next daemon stops any this one leaves. Nil is nowhere.
	Helpers *tools.Helpers
	// Provider picks the model API for a session, and says what it reaches: a hosted
	// model, and whether config lifted the hold on real credentials to allow it, which
	// the session has to log.
	Provider func(event.SessionMeta) (p provider.Provider, reach Reach, err error)
	// Sending says where pictures of a document's pages would go from a session,
	// and whether they may. Nil means they never go anywhere.
	Sending func(event.SessionMeta) docs.Sending
	// OCR finds the local OCR model `omni doc look` reads pages with, asked for
	// each run so that one a person installs is used from a session's next. It
	// finds none unless native.local_ocr is on, and with it on but none
	// ready, says why. Nil means none.
	OCR func() (docs.LocalOCR, string)
	// Tesseract finds the tesseract a person installed, that the document
	// worker compares PDFs with how they are drawn by, asked for each run. Nil
	// means none.
	Tesseract func() []string
	// DefaultModel is what a session with no model runs as, if it is set.
	DefaultModel func() string
	// Capacity limits model requests across every session this daemon runs.
	Capacity *capacity.Limiter
	// Account names the provider account a family's requests count against, and its
	// limit. Nil means one account per family, at the default limit.
	Account func(family string) (name string, maxInflight int)
	// Confine makes a session's sandbox, for a run. Nil means the real one. It
	// exists for tests: a host that can't sandbox has no way to run a session.
	Confine func(api.NativeSession) (Confinement, error)
	// SandboxEnv says what reaches a command a session runs, in its project. It is
	// asked by every run, so a change applies from a session's next one. Nil means what
	// the sandbox keeps.
	SandboxEnv func(event.ProjectID) config.SandboxEnv
	// External says sandbox.external is still on in omni.conf. A session whose record
	// says it started external runs that way only while it is, and otherwise gets
	// omni's own sandbox, which is never less. Nil means off.
	External func() bool
	// Retention is sessions.retention_days, which bounds how old a checkpoint gets.
	// Nil means the checkpoint store's default.
	Retention func() time.Duration
	// Settings says what config gives a session on a model, in its project. It is
	// asked by every run, so a change applies from a session's next one. Nil means
	// Limits and nothing else.
	Settings func(project event.ProjectID, model string) SessionSettings
	// Routes is the routes file (routing.Path), read at each spawn so a route a person
	// adds or removes applies from the next child. Empty routes nothing.
	Routes string
	// Prices is the price table a route's receipt must have been made with. Nil is
	// the ledger's own.
	Prices *ledger.PriceTable
	// Now replaces the clock routes are checked by, for tests.
	Now func() time.Time
	// ProjectModel is the model a project's settings name, and whether they name one.
	// A session whose model they chose follows them from its next run. Nil follows
	// nothing.
	ProjectModel func(event.ProjectID) (string, bool)
	// Budget is what a session in a project may spend, for the line a run logs when
	// that changed under it. Nil logs none.
	Budget func(event.ProjectID) (api.Budget, error)
	Limits loop.Limits
	// Parked is a test hook, passed to each session's loop (loop.Config.Parked).
	Parked func(id event.SessionID, seq uint64)
	// Secrets says what this daemon knows to be secret by value. It is asked by every
	// run, so a key added to the credentials file counts from a session's next one. Nil
	// means what is in its environment.
	Secrets func() *tools.Secrets
	// MCPAuth is the sign-ins people have made for HTTP MCP servers. Sessions use
	// them through a transport, and never hold one.
	MCPAuth mcp.Auth
	// MCPScript is the runner a session's mcp_script runs scripts on, asked for each
	// run, so turning native.mcp_script on or off applies from a session's next. Nil
	// and a nil runner are the tool off, the default; an error is a run that can't
	// have it, which the session is told of.
	MCPScript func() (*mcp.ScriptRunner, error)
	// FirstParty launches omni's own MCP servers. Nil means sessions have none.
	FirstParty *firstparty.Launcher
	// Documents checks the Office files each turn changes. Nil checks nothing.
	Documents loop.DocumentGuard
	// DocumentsMode is for evals only, set from OMNI_BENCH_DOCUMENTS and empty in
	// a shipped daemon: "off" gives sessions no `omni doc` and no guard, and
	// "no-guard" keeps `omni doc` and drops the guard. "no-check-note" keeps both
	// and drops the documents note's ask to check the figures a second way.
	DocumentsMode string
	// MCPLimits is [mcp], in a project. It is asked by every run, so a change applies
	// from a session's next one. Nil means nobody has said anything.
	MCPLimits func(event.ProjectID) (map[string]config.MCPLimit, error)
	// Gone says why a session that last called this gateway can't go on with it, or nil
	// if it can. It is asked by every run, as a session between runs holds no provider
	// to refuse it. Nil means a gateway is never gone.
	Gone func(gateway string) error
	// Policy makes the rules a session runs under. It is asked by every run, so an
	// edited file applies from a session's next one. Nil means omni's defaults.
	Policy func(context.Context, api.NativeSession) (policy.Engine, error)
	// snapshot, if set, is the runConfig a run starts from in place of the fields
	// above: the daemon's reads config once for it (Models.Snapshot).
	snapshot func() runConfig

	// ScratchRoot is where the folder of sessions' scratch folders goes. Empty means
	// the temporary folder.
	ScratchRoot string
	// Started is when this daemon started, for the scratch sweep (SweepScratch).
	// Zero means when this process did.
	Started time.Time

	// scratch is what is using each session's scratch folder outside a run's own
	// sandbox, so that a run's start or end doesn't clear it under them: the
	// sandboxes of checks, prepares, settles and reverts (holds), and the task
	// tables of runs that ended with background tasks still running (tasks).
	scratchMu    sync.Mutex
	scratchHolds map[event.SessionID]int
	scratchTasks map[event.SessionID][]runningTasks

	// egress holds each session's answers about hosts for its commands, across its
	// runs, for as long as the daemon is up.
	egressMu sync.Mutex
	egress   map[event.SessionID]*egress.Rules

	// applied is what each session last ran with of what its project's settings can
	// change while it runs, so a run can log when that changed.
	appliedMu sync.Mutex
	applied   map[event.SessionID]appliedSettings

	// passwords are the PDF passwords each session's person gave, across its runs,
	// in this process's memory only, for as long as the daemon is up.
	passwordsMu sync.Mutex
	passwords   map[event.SessionID]*docs.Passwords
}

// appliedSettings is what a run went by of what project settings can change under a
// running session.
type appliedSettings struct {
	model  string
	budget string
	// project is the model the project's settings named, which a pinned session no
	// longer follows.
	project string
}

// SessionSettings is what config gives one session.
type SessionSettings struct {
	Limits          loop.Limits
	ReasoningEffort string
	Thinking        *bool
	Images          *bool
	ImageLongEdge   int
	SubagentModel   string
}

// Confinement is a session's sandbox for the length of a run.
type Confinement interface {
	tools.Sandbox
	// Scratch is a directory the session can reach. The session's own files
	// aren't: they're under the omni home.
	Scratch() string
	Close() error
}

// scratchFor is the folder a session's commands get as TMPDIR, to tell the model of.
// Commands run with no sandbox of omni's keep their own TMPDIR, so it is none there.
func scratchFor(sb Confinement) string {
	if sb == nil {
		return ""
	}
	if e, ok := sb.(interface{ External() bool }); ok && e.External() {
		return ""
	}
	if sb.Scratch() == "" {
		return ""
	}
	return filepath.Join(sb.Scratch(), "tmp")
}

// tasksDir is where a session's background tasks keep their output, under its
// directory in omni's home. That's on the sandbox's floor: a copy in reach of the
// session's own tools would get round the redaction the output has been through.
const tasksDir = "tasks"

// noticeSandbox is what a session says when it has no sandbox to run in. Any other
// reason a run can't start is loop.NoticeCannotRun.
const noticeSandbox = loop.NoticeSandbox

// externalText is what a session logs for every run it makes with no sandbox of
// omni's. It's for a person, so it says what that means rather than what it's called.
const externalText = "omni is not sandboxing this session's commands. sandbox.external in omni.conf says this machine is already isolated, " +
	"so only that isolation keeps commands to this session's folders, off the network, and away from your other files. " +
	"Reading and editing files through omni still keep to the session's folders"

// overrideText is what a session logs for a run that only the override let start.
const overrideText = "native.allow_real_credentials in omni.conf is letting this run use real provider credentials, which native sessions are otherwise refused"

// orgPolicy is the organization's policy now, or why a session can't run under one.
func (n *Native) orgPolicy() (*org.Policy, error) {
	src := n.Org
	if src == nil {
		src = func() org.Status { return org.Load(org.System(n.OmniHome)) }
	}
	st := src()
	if st.Err != nil {
		return nil, st.Err
	}
	return st.Policy, nil
}

// orgBound holds what a run's commands can reach to the organization's policy as it
// is when each one starts, whatever the session's record or its grants say: a folder
// outside its writable allow-list is read-only, its read_only rules hold, and with
// sandbox.network off nothing turns the network on. With no policy it can trust, no
// command runs.
func (n *Native) orgBound(base func() (sandbox.Policy, error)) func() (sandbox.Policy, error) {
	return func() (sandbox.Policy, error) {
		p, err := base()
		if err != nil {
			return p, err
		}
		pol, err := n.orgPolicy()
		if err != nil {
			return sandbox.Policy{}, err
		}
		if pol == nil {
			return p, nil
		}
		if p.Folders, _, err = project.NarrowOrg(p.Folders, p.Project, pol); err != nil {
			return sandbox.Policy{}, err
		}
		if on, set := pol.Set["sandbox.network"]; set && !on {
			p.Network = false
		}
		return p, nil
	}
}

// confine makes a run's sandbox. Grants are read from the log, so one takes effect
// on the next command with no restart. It never falls back to no sandbox.
func (n *Native) confine(s api.NativeSession) (Confinement, error) {
	return n.confineWith(n.fields(), s, false)
}

// confineWith makes a run's sandbox in the session's own scratch folder (see
// sessionScratch). fresh is for the start of a run, which makes what isn't kept
// between runs afresh. A session whose folder can't be used gets one of its own
// for this sandbox alone, as every run once did.
func (n *Native) confineWith(rc runConfig, s api.NativeSession, fresh bool) (Confinement, error) {
	if n.Confine != nil {
		return n.Confine(s)
	}
	reach := func(a event.Artifact) (string, bool) { return artifacts.Reach(n.Root, a) }
	// The floor hides the home this daemon serves, which isn't always the one the
	// environment names, and on Linux the egress proxy's socket goes under it.
	opts := sandbox.Options{OmniHome: n.OmniHome, Policy: n.orgBound(sandbox.FromLog(s.Log, s.Meta.Folders, false, reach))}
	opts.Omni = n.Omni
	if dir, err := n.sessionScratch(s.Meta.ID, fresh); err == nil {
		opts.Scratch = dir
	} else {
		fmt.Fprintf(os.Stderr, "omni: session %s gets a scratch folder for this run only: %v\n", s.Meta.ID, err)
	}
	opts.External = n.externalWith(rc, s)
	if !opts.External {
		opts.Egress = &sandbox.Egress{Rules: n.egressRules(s.Meta.ID), Tainted: taintOf(s.Log), Mark: markTaint(s)}
	}
	if rc.SandboxEnv != nil {
		opts.Env = rc.SandboxEnv(s.Meta.ProjectID)
	}
	return sandbox.New(opts)
}

// docFolders are the folders the document worker reads, as the log has them at each
// call, held to the org's policy as commands are. A worker whose folders can't be
// worked out, the org's policy included, gets none.
func (n *Native) docFolders(s api.NativeSession) func() []event.Folder {
	reach := func(a event.Artifact) (string, bool) { return artifacts.Reach(n.Root, a) }
	policy := n.orgBound(sandbox.FromLog(s.Log, s.Meta.Folders, false, reach))
	return func() []event.Folder {
		p, err := policy()
		if err != nil {
			return nil
		}
		return p.Folders
	}
}

// documents serves `omni doc` to a run's commands. Its worker reads what the
// session's commands can read, as the log has it at each call, and nothing else.
// Renders go in the run's scratch, which its commands can read.
func (n *Native) documents(s api.NativeSession, sb Confinement) *docs.Service {
	client := docs.New(docs.Options{
		Engine:    n.DocumentEngine,
		Stage:     n.DocumentStage,
		Helpers:   n.Helpers,
		OmniHome:  n.OmniHome,
		Passwords: n.passwordsOf(s.Meta.ID),
		OCR:       n.tesseract(),
		Folders:   n.docFolders(s),
	})
	svc := &docs.Service{Client: client, Fetched: fetchedBy(s.Log)}
	if sb != nil {
		svc.Renders = filepath.Join(sb.Scratch(), "renders")
	}
	if n.Sending != nil {
		meta := s.Meta
		svc.Sending = func() docs.Sending { return n.Sending(meta) }
	}
	if n.OCR != nil {
		svc.OCR, svc.OCRProblem = n.OCR()
	}
	return svc
}

// tesseract is how this session's document worker runs the tesseract a
// person installed, for comparing PDFs with how they are drawn, or nil.
func (n *Native) tesseract() []string {
	if n.Tesseract == nil {
		return nil
	}
	return n.Tesseract()
}

// fetchedBy says whether a session had brought in content from the network by
// a given time: the first mark its log has from a command with network, a host a
// command reached or an MCP server. Marks never clear, so once it has found one
// it reads no further.
func fetchedBy(log sandbox.LogReader) func(context.Context, time.Time) (bool, error) {
	var (
		mu    sync.Mutex
		next  uint64
		first int64 // ms; 0 until found
	)
	return func(ctx context.Context, t time.Time) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if first == 0 {
			entries, err := log.Read(ctx, next, 0)
			if err != nil {
				return false, err
			}
			for _, e := range entries {
				next = e.Seq + 1
				if m, ok := e.Item.Body.(event.Taint); ok && fetching(m) {
					first = max(e.EmittedAtMs, 1)
					break
				}
			}
		}
		return first != 0 && t.UnixMilli() >= first, nil
	}
}

// fetching is a taint mark for content a session fetched over the network, which
// may have reached a file without a download's mark.
//
// A page omni's browser showed isn't one. The browser puts nothing on disk: a
// download is written by omni, with a download's mark, before a byte of it lands
// (internal/mcp/browserdownload.go), and reading that file marks the session by
// that mark. Any other way a page's words reach a file is the session, or a script
// it runs, writing them, which the page's own mark already covers. Counting pages here made the
// person's own spreadsheet, written from pages, a peer's document the moment it was
// read back, and that ended every site's grant for the rest of the task.
func fetching(t event.Taint) bool {
	if t.By == event.TaintPage {
		return false
	}
	switch t.Way() {
	case event.TaintViaNetwork, event.TaintViaEgress, event.TaintViaMCP, event.TaintViaBrowser:
		return true
	}
	return false
}

// egressRules are a session's rules for its commands' hosts, made on first use.
func (n *Native) egressRules(id event.SessionID) *egress.Rules {
	n.egressMu.Lock()
	defer n.egressMu.Unlock()
	if n.egress == nil {
		n.egress = map[event.SessionID]*egress.Rules{}
	}
	r := n.egress[id]
	if r == nil {
		r = egress.NewRules()
		n.egress[id] = r
	}
	return r
}

// markTaint puts a taint mark on a session's log for a command's connection to a
// host that taints, before the proxy lets it through.
func markTaint(s api.NativeSession) func(context.Context, string) error {
	return func(ctx context.Context, host string) error {
		t := tools.TaintTainting(host)
		_, err := s.Log.Append(ctx, s.Lease.Epoch(), event.Item{ID: event.ItemID("taint:" + t.Source), Version: event.Version, Body: t})
		return err
	}
}

// taintOf reads a session's taint from its log as of now, from where it last
// looked. Taint never clears, so once it has seen a mark it reads no further. The
// egress proxy asks for every connection.
func taintOf(log sandbox.LogReader) func(context.Context) (bool, error) {
	var (
		mu      sync.Mutex
		next    uint64
		tainted bool
	)
	return func(ctx context.Context) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if tainted {
			return true, nil
		}
		entries, err := log.Read(ctx, next, 0)
		if err != nil {
			return false, err
		}
		for _, e := range entries {
			next = e.Seq + 1
			if _, ok := e.Item.Body.(event.Taint); ok {
				tainted = true
			}
		}
		return tainted, nil
	}
}

// external says a run goes without omni's sandbox. It takes both the session's record,
// set when it started, and omni.conf as it is now: turning the key off sandboxes even
// a session that started without, and turning it on changes no session already there.
func (n *Native) external(s api.NativeSession) bool { return n.externalWith(n.fields(), s) }

func (n *Native) externalWith(rc runConfig, s api.NativeSession) bool {
	return s.Meta.Sandbox == event.SandboxExternal && rc.External != nil && rc.External()
}

var _ api.Native = (*Native)(nil)

// runConfig is what starting a run asks of config: its model and API, and how it is
// tuned, sandboxed and paid for.
type runConfig struct {
	DefaultModel func() string
	ProjectModel func(event.ProjectID) (string, bool)
	Provider     func(event.SessionMeta) (provider.Provider, Reach, error)
	Account      func(family string) (string, int)
	Settings     func(event.ProjectID, string) SessionSettings
	Secrets      func() *tools.Secrets
	SandboxEnv   func(event.ProjectID) config.SandboxEnv
	External     func() bool
	Budget       func(event.ProjectID) (api.Budget, error)
}

// fields is runConfig as Native's own fields have it.
func (n *Native) fields() runConfig {
	return runConfig{
		DefaultModel: n.DefaultModel, ProjectModel: n.ProjectModel, Provider: n.Provider, Account: n.Account,
		Settings: n.Settings, Secrets: n.Secrets, SandboxEnv: n.SandboxEnv, External: n.External, Budget: n.Budget,
	}
}

// runConfig is what one run, or one Prepare or Settle, starts from. With a snapshot
// that is one read of config, so nothing it asks can see a change land between two
// of its questions; without one it is Native's fields.
func (n *Native) runConfig() runConfig {
	if n.snapshot != nil {
		return n.snapshot()
	}
	return n.fields()
}

// resolve picks a session's model and API. It is asked again by every run, so
// setting a model or adding a key is enough to mend a session that couldn't run.
func (n *Native) resolve(s api.NativeSession) (api.NativeSession, provider.Provider, Reach, error) {
	return n.resolveWith(n.fields(), s)
}

func (n *Native) resolveWith(rc runConfig, s api.NativeSession) (api.NativeSession, provider.Provider, Reach, error) {
	s, err := n.followProjectWith(rc, s)
	if err != nil {
		return s, nil, Reach{}, err
	}
	if s.Meta.Model == "" && rc.DefaultModel != nil {
		s.Meta.Model = rc.DefaultModel()
	}
	p, reach, err := rc.Provider(s.Meta)
	return s, p, reach, err
}

// config is what one session runs with. reach.Hosted is a run on a hosted model,
// whatever let it start (a key a person added, or native.allow_real_credentials): its
// first-party servers need enablement to allow a real model too, which no setting
// does.
func (n *Native) config(s api.NativeSession, p provider.Provider, reach Reach, sb Confinement, engine policy.Engine, requests loop.RequestStore, outputDir string) loop.Config {
	return n.configWith(n.fields(), s, p, reach, sb, engine, requests, outputDir)
}

func (n *Native) configWith(rc runConfig, s api.NativeSession, p provider.Provider, reach Reach, sb Confinement, engine policy.Engine, requests loop.RequestStore, outputDir string) loop.Config {
	account, limit := p.Family(), 0
	if rc.Account != nil {
		account, limit = rc.Account(p.Family())
	}
	settings := userSettings()
	tuned := SessionSettings{Limits: n.Limits}
	if rc.Settings != nil {
		tuned = rc.Settings(s.Meta.ProjectID, s.Meta.Model)
	}
	var mcpLimits func() (map[string]config.MCPLimit, error)
	if n.MCPLimits != nil {
		id := s.Meta.ProjectID
		mcpLimits = func() (map[string]config.MCPLimit, error) { return n.MCPLimits(id) }
	}
	shipped := withoutBrowser(n.FirstParty.ForSession(s.Meta.ProjectID, s.Meta.ID), s.Meta, false)
	if reach.Hosted {
		shipped = shipped.OnRealModel()
	}
	var secrets *tools.Secrets
	if rc.Secrets != nil {
		secrets = rc.Secrets()
	}
	var documents tools.Documents = n.documents(s, sb)
	guard := n.Documents
	switch n.DocumentsMode {
	case "off":
		documents, guard = nil, nil
	case "no-guard":
		guard = nil
	}
	return loop.Config{
		NoCheckNote:     n.DocumentsMode == "no-check-note",
		Parked:          n.Parked,
		UserSettings:    settings,
		Meta:            s.Meta,
		Tree:            s.Tree,
		Log:             s.Log,
		Lease:           s.Lease,
		Provider:        p,
		Capacity:        n.Capacity.Account(account, limit),
		Requests:        requests,
		OutputDir:       outputDir,
		Scratch:         scratchFor(sb),
		Secrets:         secrets,
		ImageRoot:       n.Root,
		Sandbox:         sb,
		Trash:           n.Trash,
		Documents:       documents,
		Gate:            loop.Gate{Log: s.Log},
		Policy:          engine,
		Nest:            s.Nest,
		Mail:            s.Mail,
		Deltas:          s.Delta,
		Limits:          tuned.Limits,
		ReasoningEffort: tuned.ReasoningEffort,
		Thinking:        tuned.Thinking,
		Images:          tuned.Images,
		ImageLongEdge:   tuned.ImageLongEdge,
		SubagentModel:   tuned.SubagentModel,
		Route:           n.route,
		MCPAuth:         n.MCPAuth,
		FirstParty:      shipped,
		DocGuard:        guard,
		MCPLimits:       mcpLimits,
		OwnServers:      s.Own,
		Memory:          memoryUnlessOff(s.Memory, s.Meta.ProjectID, engine),
	}
}

// memoryUnlessOff is a session's notes, unless policy turns reading them off for it: a
// person's rule or a project's, or a repo's, which can only narrow. Then the session is
// told nothing, and its memory tools are refused by the same rule.
func memoryUnlessOff(block func(context.Context, int) (memory.Block, error), _ event.ProjectID, engine policy.Engine) func(context.Context, int) (memory.Block, error) {
	if block == nil || engine == nil {
		return block
	}
	return func(ctx context.Context, max int) (memory.Block, error) {
		v, err := engine.Check(ctx, policy.Query{
			Subject: event.Subject{Type: policy.SubjectTool, Tool: "mcp:" + policy.MemoryServer + "/read"},
			Memory:  policy.MemoryFact("read", memory.KindProject),
		})
		if err != nil {
			return memory.Block{}, err
		}
		if v.Decision == policy.Deny {
			return memory.Block{}, nil
		}
		return block(ctx, max)
	}
}

var _ api.Checks = (*Native)(nil)

// Check implements api.Checks. It is a run's sandbox with no run, made the way a run's
// is, so it reaches what the session's commands reach and has no way to ask for more.
func (n *Native) Check(ctx context.Context, s api.NativeSession, command string) (tools.CheckResult, error) {
	workspace, err := loop.Workspace(s.Meta)
	if err != nil {
		return tools.CheckResult{}, err
	}
	defer n.holdScratch(s.Meta.ID)()
	sb, err := n.confine(s)
	if err != nil {
		return tools.CheckResult{}, err
	}
	defer sb.Close()
	var secrets *tools.Secrets
	if n.Secrets != nil {
		secrets = n.Secrets()
	}
	return tools.RunCheck(ctx, tools.CheckCommand{
		Command: command, Workspace: workspace, Sandbox: sb, Secrets: secrets,
		Timeout: schedule.CheckTimeout, MaxOutput: schedule.MaxCheckOutput,
	})
}

var _ api.TaskOutputs = (*Native)(nil)

// TaskOutput implements api.TaskOutputs.
func (n *Native) TaskOutput(id event.SessionID, task event.TaskID, offset int64, limit int) (tools.TaskOutput, error) {
	dir, err := sessionlog.Dir(n.Root, id)
	if err != nil {
		return tools.TaskOutput{}, err
	}
	return tools.ReadTaskOutput(filepath.Join(dir, tasksDir), task, offset, limit)
}

// Prepare implements api.Native. A session that can't be sandboxed is refused here,
// where the client can be told. One with no way to reach a model is still a session:
// it may only need a key adding, so it is created, and its log says what's missing.
// The sandbox lasts only as long as the instructions take to read.
func (n *Native) Prepare(ctx context.Context, s api.NativeSession) error {
	rc := n.runConfig()
	s, p, reach, err := n.resolveWith(rc, s)
	if err != nil {
		return note(ctx, s, loop.NoticeCannotRun, err)
	}
	defer n.holdScratch(s.Meta.ID)()
	sb, err := n.confineWith(rc, s, false)
	if err != nil {
		return err
	}
	defer sb.Close()
	session, err := loop.New(n.configWith(rc, s, p, reach, sb, nil, nil, ""))
	if err != nil {
		return err
	}
	return session.Prepare(ctx)
}

// Settle implements api.Native. It's a daemon's own doing, not an answer to anyone,
// so what stops it goes to the daemon's log, and a run says so when someone asks.
func (n *Native) Settle(ctx context.Context, s api.NativeSession) error {
	rc := n.runConfig()
	s, p, reach, err := n.resolveWith(rc, s)
	if err != nil {
		return err
	}
	defer n.holdScratch(s.Meta.ID)()
	sb, err := n.confineWith(rc, s, false)
	if err != nil {
		return err
	}
	defer sb.Close()
	session, err := loop.New(n.configWith(rc, s, p, reach, sb, nil, nil, ""))
	if err != nil {
		return err
	}
	return session.Settle(ctx)
}

// Run implements api.Native. Everything that can stop a run from starting ends up
// on the log: input is accepted before a run starts, so that is the only place left
// to say so. The input stays where it is, and the next run picks it up.
func (n *Native) Run(ctx context.Context, s api.NativeSession) error {
	dir, err := sessionlog.Dir(n.Root, s.Meta.ID)
	if err != nil {
		return refuse(ctx, s, loop.NoticeCannotRun, err)
	}
	if err := n.stillThere(ctx, s); err != nil {
		return refuse(ctx, s, loop.NoticeGatewayGone, err)
	}
	started := s.Meta.Model
	// Everything the run starts with is from one read of config.
	rc := n.runConfig()
	s, p, reach, err := n.resolveWith(rc, s)
	if err != nil {
		return refuse(ctx, s, loop.NoticeCannotRun, err)
	}
	if err := n.logAppliedWith(rc, ctx, s, started); err != nil {
		return err
	}
	// Rules that can't be read can't be followed, and leaving them out could allow
	// what they stop, so no run starts until they're mended.
	var engine policy.Engine
	if n.Policy != nil {
		if engine, err = n.Policy(ctx, s); err != nil {
			return refuse(ctx, s, loop.NoticeCannotRun, err)
		}
	}
	sb, err := n.confineWith(rc, s, true)
	if err != nil {
		return refuse(ctx, s, noticeSandbox, err)
	}
	// Once the sandbox is closed (defers run last first), what isn't kept between
	// runs goes, unless a background task the run started is still running, or a
	// check of the session's is, and may be using its home or cache.
	defer func() {
		if err := n.endRunScratch(s.Meta.ID, sb.Scratch(), taskTable(s.Tasks)); err != nil {
			fmt.Fprintf(os.Stderr, "omni: session %s: clearing its scratch at the end of a run: %v\n", s.Meta.ID, err)
		}
	}()
	defer sb.Close()
	requests := sessionlog.OpenRequests(dir)
	defer requests.Close()
	cfg := n.configWith(rc, s, p, reach, sb, engine, requests, filepath.Join(sb.Scratch(), "output"))
	// The engine is staged on the first call that needs it, and removed here.
	if svc, ok := cfg.Documents.(*docs.Service); ok {
		defer svc.Close()
		n.drawnResults.Store(s.Meta.ID, svc.DrawnResults)
		// What the run found stays for the pane, without keeping the service.
		defer func() { n.drawnResults.Store(s.Meta.ID, svc.FrozenDrawn()) }()
	}
	if n.MCPScript != nil {
		runner, err := n.MCPScript()
		if err != nil {
			if err := appendNotice(ctx, s, "warn", loop.NoticeNoMCPScript, "this run has no mcp_script: "+err.Error()); err != nil {
				return err
			}
		}
		cfg.MCPScript = runner
	}
	cfg.Processes, cfg.TaskDir = s.Tasks, filepath.Join(dir, tasksDir)
	// Undoing is worth having and no reason to stop a session: see checkpoint in loop.
	if cfg.Checkpoints, err = n.keepCheckpoints(ctx, s, sb); err != nil {
		if err := appendNotice(ctx, s, "warn", loop.NoticeNoCheckpoint, "this run keeps no checkpoints: "+err.Error()); err != nil {
			return err
		}
	}
	if svc, ok := cfg.Documents.(*docs.Service); ok && cfg.Checkpoints != nil {
		svc.TurnDiff = turnChanges(cfg.Checkpoints)
	}
	session, err := loop.New(cfg)
	if err != nil {
		return refuse(ctx, s, loop.NoticeCannotRun, err)
	}
	if err := session.Prepare(ctx); err != nil {
		return refuse(ctx, s, loop.NoticeCannotRun, err)
	}
	if reach.Overridden {
		// A run that can't say so doesn't happen.
		if err := appendNotice(ctx, s, "warn", loop.NoticeRealCredentials, overrideText); err != nil {
			return err
		}
	}
	if e, ok := sb.(interface{ External() bool }); ok && e.External() {
		// Nor does one that can't say this.
		if err := appendNotice(ctx, s, "warn", loop.NoticeSandboxExternal, externalText); err != nil {
			return err
		}
	}
	return session.Run(ctx)
}

// stillThere says why a session can't start a run, if the gateway it last called has
// gone since. Only its log can say: a session between runs holds no API to refuse it,
// and what's chosen now is no reason to send its next turn somewhere else unannounced.
func (n *Native) stillThere(ctx context.Context, s api.NativeSession) error {
	if n.Gone == nil {
		return nil
	}
	name, err := loop.LastGatewayOf(ctx, s.Log)
	if err != nil {
		return err
	}
	if name != "" {
		return n.Gone(name)
	}
	return nil
}

// refuse logs why a run can't start. A daemon on its way down isn't a reason.
func refuse(ctx context.Context, s api.NativeSession, code string, why error) error {
	if ctx.Err() != nil {
		return why
	}
	return errors.Join(why, note(ctx, s, code, why))
}

// note logs why a session can't run.
func note(ctx context.Context, s api.NativeSession, code string, why error) error {
	return appendNotice(ctx, s, "error", code, why.Error())
}

// appendNotice logs a notice from outside a run.
func appendNotice(ctx context.Context, s api.NativeSession, level, code, text string) error {
	item := event.Item{ID: event.ItemID("run:" + strconv.FormatInt(time.Now().UnixNano(), 36)), Version: event.Version,
		Body: event.Notice{Level: level, Code: code, Text: text}}
	_, err := s.Log.Append(ctx, s.Lease.Epoch(), item)
	return err
}

// NoticeProjectSettings is the notice a run logs when its project's settings changed
// what a running session goes by: the model it follows, or what it may spend.
const NoticeProjectSettings = "project_settings_applied"

// route says where a segment goes, by the routes file as it is now. A file that
// can't be read routes nothing, and says so as a refusal, so the child stays on its
// parent's model and the parent's log has why.
func (n *Native) route(seg routing.Segment, from string) (routing.Decision, bool, []error) {
	if n.Routes == "" {
		return routing.Decision{}, false, nil
	}
	table, err := routing.Load(n.Routes)
	if err != nil {
		return routing.Decision{}, false, []error{err}
	}
	prices := n.Prices
	if prices == nil {
		prices = ledger.DefaultPrices()
	}
	now := time.Now()
	if n.Now != nil {
		now = n.Now()
	}
	return table.Route(seg, from, routing.DefaultPolicy(prices.Version), now)
}

// followProject gives a session whose model a setting chooses (its project's, or the
// daemon's default when it has none of its own) the one the setting names now, until
// the session's model has answered it: from then on it is pinned, and a new
// model is for new sessions.
func (n *Native) followProject(s api.NativeSession) (api.NativeSession, error) {
	return n.followProjectWith(n.fields(), s)
}

func (n *Native) followProjectWith(rc runConfig, s api.NativeSession) (api.NativeSession, error) {
	if s.Log != nil {
		// A model a person chose for the session is its model from then on, whatever
		// chose the one it started with.
		to, err := loop.Switched(context.Background(), s.Log)
		if err != nil {
			return s, err
		}
		if to != "" {
			s.Meta.Model, s.Meta.ModelFrom = to, ""
			return s, nil
		}
	}
	follows := s.Meta.ModelFrom == event.ModelFromProject && rc.ProjectModel != nil
	if !follows && s.Meta.Model != "" {
		return s, nil
	}
	if s.Log != nil {
		model, pinned, err := loop.Pinned(context.Background(), s.Log)
		if err != nil {
			return s, err
		}
		if pinned {
			s.Meta.Model = model
			return s, nil
		}
	}
	if !follows {
		return s, nil
	}
	if model, ok := rc.ProjectModel(s.Meta.ProjectID); ok && model != "" {
		s.Meta.Model = model
	}
	return s, nil
}

// logApplied logs what changed, since this session's last run, of what its project's
// settings can change while it runs, and remembers what this run goes by. started is
// the model on the session's record. A daemon that has just started compares with
// that and nothing else, so a budget changed while it was down goes unremarked, and a
// model it already followed is said again, once.
func (n *Native) logApplied(ctx context.Context, s api.NativeSession, started string) error {
	return n.logAppliedWith(n.fields(), ctx, s, started)
}

func (n *Native) logAppliedWith(rc runConfig, ctx context.Context, s api.NativeSession, started string) error {
	project := ""
	if s.Meta.ModelFrom == event.ModelFromProject && rc.ProjectModel != nil {
		project, _ = rc.ProjectModel(s.Meta.ProjectID)
	}
	now := appliedSettings{model: s.Meta.Model, project: project}
	if rc.Budget != nil && s.Meta.ProjectID != "" {
		if b, err := rc.Budget(s.Meta.ProjectID); err == nil {
			now.budget = budgetText(b)
		}
	}
	n.appliedMu.Lock()
	if n.applied == nil {
		n.applied = map[event.SessionID]appliedSettings{}
	}
	was, seen := n.applied[s.Meta.ID]
	n.applied[s.Meta.ID] = now
	n.appliedMu.Unlock()
	if !seen {
		was = appliedSettings{model: started, budget: now.budget, project: started}
	}
	var changed []string
	if s.Meta.ModelFrom == event.ModelFromProject {
		switch {
		case was.model != now.model:
			changed = append(changed, fmt.Sprintf("this session now runs on %s, as its project's settings say (it was on %s)", now.model, was.model))
		case project != "" && project != now.model && was.project != project:
			changed = append(changed, fmt.Sprintf("its project now names %s; this session stays on %s, as a session keeps its model for life once it has answered, and new sessions get %s", project, now.model, project))
		}
	}
	if was.budget != now.budget {
		changed = append(changed, fmt.Sprintf("its budget is now %s (it was %s)", now.budget, was.budget))
	}
	if len(changed) == 0 {
		return nil
	}
	return appendNotice(ctx, s, "info", NoticeProjectSettings, "project settings changed: "+strings.Join(changed, "; "))
}

// budgetText is a budget as a person reads it: the caps it sets, by name. It reads
// the whole value rather than any one limit, as limits are kept in one place.
func budgetText(b api.Budget) string {
	var parts []string
	for _, f := range strings.Fields(strings.Trim(fmt.Sprintf("%+v", b), "{}")) {
		name, v, ok := strings.Cut(f, ":")
		if ok && v != "0" && v != "" && name != "Broken" {
			parts = append(parts, name+" "+v)
		}
	}
	if len(parts) == 0 {
		return "no cap"
	}
	return strings.Join(parts, ", ")
}
