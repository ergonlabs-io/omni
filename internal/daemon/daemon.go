// Package daemon is the long-running omni process: one per machine, reached
// over a Unix socket under ~/.omni/run.
//
// It takes the single-instance lock, listens on the socket, serves the client
// protocol there, and shuts down cleanly. The protocol itself is in package api.
//
// Nothing here is on the path of a wrapped session. `omni claude` and
// `omni codex` run with no daemon at all, and a daemon that dies takes none of
// them with it. Each of them owns its session's log and listens on a socket of its
// own under ~/.omni/run/writers, which is the registry of what is running: a daemon
// finds them there, however it came to be started, and submits through them.
package daemon

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/keyhelper"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/scratch"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// ErrRunning reports that another daemon holds the lock for this home.
var ErrRunning = errors.New("daemon already running")

// Version is the build the daemon reports to clients. main sets it.
var Version = "dev"

// Overrides are `omni -c` keys for this daemon's native sessions. cmd/omni sets them
// before Run.
var Overrides map[string]string

const (
	// sunPathMax is the smallest sun_path on the platforms omni ships for
	// (104 bytes on macOS and the BSDs, 108 on Linux), less its trailing NUL.
	// Past it, bind fails with a bare "invalid argument", which is no help to
	// someone with a deep $OMNI_HOME.
	sunPathMax = 103

	// socketCheckInterval is how often the daemon checks that its socket is
	// still the one on disk.
	socketCheckInterval = 5 * time.Second

	dialTimeout = 200 * time.Millisecond

	privatePerm = 0o700
	socketPerm  = 0o600
	lockPerm    = 0o600
	logPerm     = 0o600

	// summaryFile is what the daemon knows about sessions between runs. It can
	// always be rebuilt from the logs, so it sits with the other run state.
	summaryFile = "summaries.json"
	// oldRosterDir is where older daemons kept a fold of each session. It is removed.
	oldRosterDir = "roster"
	// blobsDir is the store of content shared between sessions.
	blobsDir = "blobs"
	// scheduleFile keeps schedules, which nothing can rebuild, so it goes in the home
	// with what a person has set up, and on the sandbox's floor with it.
	scheduleFile = "schedules.json"

	// shippedServers is where first-party MCP servers are kept, under the home.
	shippedServers = "servers"
)

// Paths locates the daemon's files under an omni home.
type Paths struct {
	Dir     string // run directory, 0700
	Socket  string // client socket, 0600
	Sharing string // credential-only client socket, 0600
	Lock    string // single-instance lock, holding the owner's pid
	// Owner is the file the daemon holds an fcntl lock on for as long as it runs, so
	// that the kernel can say which process it is (api.Host.ExpectDaemon). What the
	// file holds counts for nothing.
	Owner string
	Log   string // an autostarted daemon's stdout and stderr

	Writers string // the launch processes' sockets, one per running session, 0700
	Servers string // first-party MCP server launches, each in a directory of its own, 0700
	// Temp holds each launch's TMPDIR, short so a browser's lock socket fits under it,
	// 0700. Its own folder, as a launch's directory under Servers is too long.
	Temp    string
	Bridge  string // the socket wrapped agents reach the bridge on, 0600
	Tickets string // each launch's way to the bridge, in a directory of its own, 0700

	// Capacity is where model accounts' slots and pauses are shared, between native
	// sessions and every wrapped session's proxy, 0700.
	Capacity string

	// Spend is the day ledger, what every session spent, a file a day, 0700. Breakers
	// is each tripped session's trip and the clearances a person gave it, 0700. Both
	// are in the run directory, which sandboxes keep agents out of.
	Spend    string
	Breakers string
	// Helpers holds a file for each script runner, document worker and OCR server
	// the daemon has running, which the next daemon stops if this one dies
	// (tools.Helpers).
	Helpers string
}

// helperGrace is how long a helper process a stopped daemon left has to end on
// SIGTERM before it is killed.
const helperGrace = 2 * time.Second

// PathsFor returns the daemon's paths under home.
func PathsFor(home string) Paths {
	dir := filepath.Join(home, "run")
	return Paths{
		Dir:     dir,
		Socket:  filepath.Join(dir, "daemon.sock"),
		Sharing: filepath.Join(dir, "sharing.sock"),
		Lock:    filepath.Join(dir, "daemon.lock"),
		Owner:   filepath.Join(dir, "daemon.owner"),
		Log:     filepath.Join(dir, "daemon.log"),

		Writers: filepath.Join(dir, "writers"),
		Servers: filepath.Join(dir, "mcp"),
		Temp:    filepath.Join(dir, "t"),
		Bridge:  filepath.Join(dir, "bridge.sock"),
		Tickets: filepath.Join(dir, "bridge"),

		Capacity: filepath.Join(dir, "capacity"),

		Spend:    filepath.Join(dir, "spend"),
		Breakers: filepath.Join(dir, "breakers"),
		Helpers:  filepath.Join(dir, "helpers"),
	}
}

func (p Paths) validate() error {
	if len(p.Socket) > sunPathMax {
		return fmt.Errorf("socket path %s is %d bytes, over the %d a Unix socket allows; set OMNI_HOME to a shorter path",
			p.Socket, len(p.Socket), sunPathMax)
	}
	return nil
}

// Run is the daemon. It serves until ctx ends, then stops listening, removes
// the socket, releases the lock and returns nil. It returns an error wrapping
// ErrRunning if another daemon holds the lock.
func Run(ctx context.Context, home string, logger *log.Logger) error {
	return RunWithOptions(ctx, home, logger, Options{})
}

// Options are what a test changes about a daemon. Nothing sets them from config, a
// flag or the environment, and omni itself leaves them empty.
type Options struct {
	// RelayRootCAs are the roots a relay's certificate is checked against, so that a
	// test can trust its own relay. Nil is the system's.
	RelayRootCAs *x509.CertPool
}

// RunWithOptions is Run for a test that changes something.
func RunWithOptions(ctx context.Context, home string, logger *log.Logger, opts Options) error {
	return run(ctx, home, logger, socketCheckInterval, opts)
}

// newKeys is the provider keys a daemon keeps, in this machine's keychain. A test
// gives it a keychain in memory, as none may touch a real one.
var newKeys = apikeys.New

// familyBases moves providers' own APIs, for a test. It's nil outside one.
var familyBases map[string]string

// sweepSessionsEvery is the hourly session GC, which a test can hold up.
var sweepSessionsEvery = (*api.Server).SweepSessionsEvery

func run(ctx context.Context, home string, logger *log.Logger, checkEvery time.Duration, opts Options) error {
	home, err := filepath.Abs(home)
	if err != nil {
		return fmt.Errorf("daemon: resolve home: %w", err)
	}
	p := PathsFor(home)
	if err := p.validate(); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	// A home a newer omni laid out is refused before this one writes anything in it.
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	if err := config.CheckHome(home); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	if err := prepareWriters(p); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}

	// The lock is what makes everything after it safe: while we hold it, a
	// socket on disk can only be a dead daemon's. The kernel drops it when the
	// process dies, however it dies, so there is no stale state to detect and a
	// `kill -9` needs no cleanup. The file is never removed, because a process
	// waiting on an unlinked lock would hold a lock nobody else can see.
	lock, err := acquireLock(p.Lock)
	if errors.Is(err, ErrRunning) {
		return err
	}
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	defer lock.Close()
	// Taken after the single-instance lock, so only the daemon that has that one holds
	// this. It is a lock of another kind on a file of its own: an fcntl lock is the one
	// the kernel names the holder of, and it doesn't mix with the flock above.
	owner, err := holdOwner(p.Owner)
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	defer owner.Close()
	ownerFile, err := owner.Stat()
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	// The device key is made on the first start. One a person's group or anyone else
	// could read is refused rather than used, and stops the daemon until it is fixed.
	deviceKey, err := identity.DeviceKey(home)
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	// What proves this is the daemon to a wrapped session's writer, kept with the key.
	writerSecret, err := WriterSecret(home)
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	raiseFileLimit(logger)
	if err := prepareServers(p); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}

	ln, sock, err := listen(p.Socket)
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	defer ln.Close()
	logger.Printf("daemon listening on %s (pid %d)", p.Socket, os.Getpid())

	// The two need each other: a session's folders go through its writer, and the
	// server holds the writers.
	var srv *api.Server
	projects := NewProjects(home, func(id event.SessionID) sessionlog.Writer { return srv.Live(id) })
	secrets := tools.NewSecrets(os.Environ())
	// Sessions can't read the key, but whatever spells it is taken out regardless.
	secrets.Add(deviceKey.SecretForms()...)
	logger.Printf("device key %s", deviceKey.Fingerprint())
	keys := newKeys(home, func(key string) { secrets.Add(key) })
	models := Models{
		Home: home, Overrides: Overrides, Secrets: secrets, Keys: keys, bases: familyBases,
		Helpers: keyhelper.New(keyhelper.Options{Logf: logger.Printf, Seen: func(key string) { secrets.Add(key) }}),
	}
	defer models.Helpers.Close()
	// The redactors learn the keys a person added before any session could print one.
	// Reading them is the keychain's business, and can wait on it. That is why
	// shutdown doesn't wait for this one: a keychain asking a person could hold it
	// for ever, and it only adds to secrets, which nothing closes.
	go keys.Values()
	projects.DefaultModel = models.DefaultIn
	projects.Network = models.NetworkIn
	projects.Config = models.loadIn
	root := filepath.Join(home, "sessions")
	signIns := NewMCPAuth(home, logger, secrets, keys)
	defer signIns.Close()
	// A platform with no pinned driver gets none, and a server that needs it says so
	// when it is launched.
	browserDriver, _ := driver.ForThisBuild(filepath.Join(home, shippedServers))
	documentEngine, _ := documentengine.ForThisBuild(filepath.Join(home, shippedServers))
	// A packaged omni, such as the desktop app's, carries the bundles' archives beside
	// it. They are installed from there, with no network, while the daemon gets on
	// with starting: a launch before then says the bundle isn't installed yet.
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		packaged := ""
		if exe, err := os.Executable(); err == nil {
			packaged = bundles.Beside(exe)
		}
		bundles.Settle(bundles.ForThisBuild(filepath.Join(home, shippedServers)), packaged, time.Now(), logger.Printf)
		retireChromeForTesting(filepath.Join(home, shippedServers), logger.Printf)
	}()
	defer func() { <-settled }()
	launchOpts := shippedOptions(home, p, models, browserDriver, logger.Printf)
	launchOpts.DocumentEngine = documentEngine
	// Only a bench build (the omnibench tag) changes anything here: see benchbrowser_on.go.
	if err := benchLauncher(&launchOpts, logger.Printf); err != nil {
		return err
	}
	shipped := firstparty.New(launchOpts)
	defer shipped.Close()
	// One document worker client for every session's guard, so the engine is
	// staged once. With no engine installed it still compares files, and says
	// what it couldn't check.
	// An engine a daemon that crashed left staged is removed before this one
	// stages its own. That one copy is shared by the guard and every session's
	// `omni doc`, and removed when the daemon stops.
	if err := docs.RemoveStale(home); err != nil {
		logger.Printf("removing a staged document engine a stopped daemon left: %v", err)
	}
	// The copies of documents a stopped daemon's calls left in the temp directory
	// go too.
	if err := scratch.RemoveStale(""); err != nil {
		logger.Printf("removing the document copies a stopped daemon left: %v", err)
	}
	// A session's bare `omni` runs this daemon's own binary, through a link alone in
	// a folder of the daemon's, so nothing else in the binary's folder comes first
	// on a command's PATH. See sandbox.Options.Omni.
	selfLink := linkSelf(logger.Printf)
	if selfLink != "" {
		defer os.RemoveAll(filepath.Dir(selfLink))
	}
	// The script runners, document workers and OCR server a stopped daemon left
	// running are stopped: nothing else would. Each is checked to be the process
	// that was started before it is signalled.
	helperDir := PathsFor(home).Helpers
	if err := tools.StopHelpersLeft(helperDir, helperGrace, logger.Printf); err != nil {
		logger.Printf("stopping the helper processes a stopped daemon left: %v", err)
	}
	helpers := tools.NewHelpers(helperDir)
	helpers.Logf = logger.Printf
	// What commands under a git-write grant left in git's config, when a daemon
	// stopped before it checked, is checked now.
	for _, said := range sandbox.UndoLeftovers(home) {
		logger.Printf("git config: %s", said)
	}
	documentStage := docs.NewStage(documentEngine, home)
	defer documentStage.Close()
	documents := docs.New(docs.Options{Engine: documentEngine, OmniHome: home, Stage: documentStage, Helpers: helpers})
	defer documents.Close()
	projects.Browsers.launcher = shipped
	// Recorded skills' recordings: any a stopped daemon left in the middle
	// are interrupted, and retention runs, whether or not recording is on now.
	recordings := newRecordings(home, p.Dir, models, browserDriver, PolicyFiles{Org: org.System(home), User: config.UserPolicyPath(home)}.Base, logger.Printf)
	defer recordings.Close()
	projects.PurgeContext = recordings.PurgeContext
	if err := pruneBrowsers(home, projects.projects, keepsSignIns(firstparty.Catalog()) && !cftStopped()); err != nil {
		logger.Printf("removing the browser profiles of removed projects: %v", err)
	}
	sessions := sessionlog.NewStoreWarningTo(root, logger.Printf)
	auditTap, stopAudit := startAudit(ctx, home, models, secrets, sessions, logger)
	defer stopAudit()
	rules := PolicyFiles{Org: org.System(home), User: config.UserPolicyPath(home), Session: sessions.Get, Project: projects.ProjectPolicy}
	recordings.SkillPolicy = func(ctx context.Context, id event.SessionID, project event.ProjectID) (policy.Engine, error) {
		p, err := projects.GetProject(project)
		if err != nil {
			return nil, err
		}
		return rules.Of(ctx, event.SessionMeta{ID: id, ProjectID: project, Role: event.RoleSkillrun, Folders: p.Folders}, nil)
	}
	readiness := &Readiness{Models: models, Sandbox: sandboxProbe(home)}
	// The relays in relay.urls, if any: none connects unless omni.conf lists it.
	peers := startRelays(home, deviceKey, logger, opts.RelayRootCAs)
	if peers != nil {
		defer peers.Close()
		readiness.Relays = peers.Status
	}
	// Envelope keys are deleted once nothing sealed to them can arrive, whether or not
	// a relay is configured now, through the store the relays open envelopes with.
	pruneCtx, stopPruning := context.WithCancel(ctx)
	defer prunePeerKeys(pruneCtx, home, peers, time.Now, pruneEvery, logger.Printf)()
	defer stopPruning()
	names := NewNames(home, sessions)
	attached, err := artifacts.New(root, filepath.Join(home, "uploads"), artifacts.DefaultLimits())
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	// Background work, the sweeps and one-off clear-ups, ends before what it works
	// on is closed: shutdown stops it and waits for it first, so no sweep is still
	// deleting a tree as the server and stores go. The defer here covers a return
	// before the server is up; the one after the sweeps start runs before srv.Close.
	var work sync.WaitGroup
	workCtx, stopWork := context.WithCancel(ctx)
	stopBackground := func() {
		stopWork()
		work.Wait()
	}
	defer stopBackground()
	work.Go(func() {
		if err := sweepCheckpoints(workCtx, root, models.CheckpointRetention()); err != nil && workCtx.Err() == nil {
			logger.Printf("removing old checkpoints: %v", err)
		}
	})
	// An older daemon kept a second fold of every session in roster/. The
	// summaries hold the same and cover every session, so it is never read.
	work.Go(func() {
		if err := removeOldRoster(workCtx, filepath.Join(home, oldRosterDir)); err != nil && workCtx.Err() == nil {
			logger.Printf("removing the old roster: %v", err)
		}
	})
	settings := NewSettings(home, readiness)
	settings.Logf = logger.Printf
	settings.Projects = projects.projects
	// The Trash is the person's, in the home the sandbox's floor keeps it out of. On
	// macOS a file reaches it through the system, by way of a folder in omni's home,
	// which no session can see: see internal/trash.
	var bin *trash.Trash
	if userHome, err := os.UserHomeDir(); err == nil {
		bin = trash.System(userHome, filepath.Join(home, "trash-staging"))
		work.Go(func() {
			if err := bin.Sweep(); err != nil {
				logger.Printf("sending files a stopped daemon left on their way to the Trash: %v", err)
			}
		})
	} else {
		logger.Printf("no home, so deleted files can't go to the Trash: %v", err)
	}
	native := &Native{
		Root: root, OmniHome: home, Omni: selfLink, Trash: bin, DocumentEngine: documentEngine, DocumentStage: documentStage, Helpers: helpers, Provider: models.Provider, DefaultModel: models.Default,
		Gone:     func(gateway string) error { return models.Gone(gateway, "") },
		Capacity: capacity.New(capacity.Options{Shared: p.Capacity}), Account: models.Account, Settings: models.SettingsIn,
		ProjectModel: models.DefaultIn, Budget: models.BudgetIn, Routes: routing.Path(home),
		SandboxEnv: models.SandboxEnvIn, External: models.SandboxExternal, Retention: models.CheckpointRetention, MCPLimits: models.MCPLimitsIn, Secrets: models.Known,
		MCPAuth: signIns, FirstParty: shipped, MCPScript: scriptRunner(models.MCPScript, documentStage, home, helpers), Documents: &DocumentGuard{Docs: documents}, DocumentsMode: os.Getenv("OMNI_BENCH_DOCUMENTS"),
		Policy: rules.For, Sending: models.Sending, OCR: func() (docs.LocalOCR, string) {
			if !models.LocalOCR() {
				return nil, ""
			}
			return docs.DetectOCR(docs.OCRProbe{OmniHome: home, GPU: models.LocalOCRGPU(), Reserve: documentStage.ReserveMemory, Helpers: helpers})
		},
		Tesseract: func() []string { return docs.FindTesseract(nil) },
		snapshot:  func() runConfig { return models.Snapshot().runConfig() },
	}
	// The price table takes in omni.conf's prices and the gateways' listed ones before
	// the summaries are read, which were counted with them. Config that can't be read
	// leaves omni's own.
	_, _ = models.load()
	srv = api.New(api.Config{
		SharingClients: api.NewSharingClients(filepath.Join(home, "clients.json")),
		SharingPeer: func(name string) (api.SharingPeer, error) {
			// Pairing is local state, including while no relay is configured or online.
			pins, err := peerproto.OpenPinnedPeers(home)
			if err != nil {
				return api.SharingPeer{}, err
			}
			return sharingPeer(pins, name)
		},
		MCPAuth:          signIns,
		MCPCommands:      StdioCommands{Projects: projects.projects},
		Browsers:         NewPanes(shipped, native, projects.projects),
		Recordings:       recordings,
		Generator:        recordings,
		Skills:           recordings.Skills,
		SkillRunner:      recordings,
		SkillCaptureDays: func() int { return int(models.CaptureRetention() / (24 * time.Hour)) },
		WrappedBrowser:   wrappedBrowser(shipped),
		Sessions:         sessions,
		SummaryFile:      filepath.Join(p.Dir, summaryFile),
		Spend:            breaker.OpenDay(p.Spend),
		Breakers:         breaker.OpenStore(p.Breakers),
		Projects:         projects,
		Native:           native,
		Artifacts:        attached,
		TreeLimits:       models.TreeLimitsIn,
		Budget:           models.BudgetIn,
		ScheduleDefaults: models.ScheduleDefaultsIn,
		Secrets:          models.Known,
		APIStyle:         models.APIStyle,
		ModelAllowed:     models.ModelAllowed,
		NetworkAllowed:   models.NetworkAllowed,
		OrgPolicy:        models.OrgStatus,
		Status:           readiness.Status,
		TakesImages:      models.TakesImages,
		ImageLongEdge:    models.ImageLongEdge,
		Settings:         settings,
		Peers:            vouching(peers),
		Remote:           remoteMail(peers),
		Links:            linking(peers),
		PeerControl:      peerControl(peers),
		Wrapped:          &Headless{Settings: settings, Logf: logger.Printf},
		Writers:          p.Writers,
		WriterSecret:     writerSecret,
		Version:          Version,
		Names:            names,
		Logger:           logger,
		Policy:           rules.Of,
		Schedules:        schedule.NewStore(filepath.Join(home, scheduleFile)),
		Memory:           memory.NewFiles(home),
		ProjectArtifacts: artifacts.NewProjectStore(home),

		SessionFiles: root,
		Blobs:        sessionlog.NewBlobs(filepath.Join(home, blobsDir), root),
		Checkpoints:  native,
		Retention:    models.Retention,

		CaptureRetention: models.CaptureRetention,

		ExternalSandbox: models.SandboxExternal,
		Changed:         auditTap,
	})
	// The servers on the sockets end when srv.Close closes them, and this waits for
	// that, after it.
	var serving sync.WaitGroup
	defer serving.Wait()
	defer srv.Close()
	// Messages from sessions on paired devices go to their targets once the server
	// that holds the logs is there; until then they wait in the peer inbox. Remote
	// clients from paired devices are served from then too; until then an open is
	// refused as unavailable.
	if peers != nil {
		peers.StartDelivery(srv)
		peers.StartRemoteControl(srv)
	}

	shared, _, err := listen(p.Sharing)
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	defer shared.Close()
	serving.Go(func() {
		if err := srv.ServeSharing(shared); err != nil {
			logger.Printf("sharing: %v", err)
		}
	})
	accepted := make(chan error, 1)
	serving.Go(func() { accepted <- srv.Serve(ln) })
	// A browser's captures are kept for days, not until someone runs gc.
	work.Go(func() { sweepCaptures(workCtx, srv, logger.Printf) })
	// And old sessions after sessions.retention_days, at start and every hour.
	work.Go(func() { sweepSessionsEvery(srv, workCtx, logger.Printf) })
	defer stopBackground()
	// With the gate shut there is no socket to find.
	if bridge.Gate() == nil {
		reach, _, err := listen(p.Bridge)
		if err != nil {
			return fmt.Errorf("daemon: %w", err)
		}
		defer reach.Close()
		serving.Go(func() {
			if err := srv.ServeBridge(reach); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Printf("bridge: %v", err)
			}
		})
	}

	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			ln.Close()
			<-accepted
			logger.Printf("daemon stopped")
			return nil
		case err := <-accepted:
			return fmt.Errorf("daemon: accept: %w", err)
		case <-tick.C:
			// With the socket gone, no client can reach this process and no
			// new daemon can replace it while it holds the lock, so every
			// autostart would fail until someone found the pid. Exiting lets
			// the next command start a working one. That also ends a daemon
			// whose whole home was deleted, such as a temporary $OMNI_HOME.
			cur, err := os.Stat(p.Socket)
			if err != nil || !os.SameFile(sock, cur) {
				// Whatever is at that path now isn't ours to unlink.
				ln.SetUnlinkOnClose(false)
				return fmt.Errorf("daemon: socket %s was removed", p.Socket)
			}
			// Nor can it go on with another file at its owner path: whatever locks
			// that one is the process the kernel names as the daemon to a wrapped
			// session's writer, so a file moved aside and replaced would let it
			// stand in for this one. Exiting makes that as plain as a kill.
			if cur, err := os.Lstat(p.Owner); err != nil || !os.SameFile(ownerFile, cur) {
				return fmt.Errorf("daemon: owner file %s was replaced", p.Owner)
			}
		}
	}
}

// removeOldRoster removes the roster an older daemon kept, a session's fold at a
// time, and stops between them once ctx ends: what is left goes at the next start.
func removeOldRoster(ctx context.Context, dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

// listen binds the socket, replacing a dead daemon's. The caller must hold the
// lock. It returns the socket's identity, for noticing later that it's gone.
func listen(path string) (*net.UnixListener, os.FileInfo, error) {
	fi, err := os.Lstat(path)
	switch {
	case err == nil && fi.Mode().Type() != os.ModeSocket:
		return nil, nil, fmt.Errorf("%s exists and is not a socket; move it out of the way", path)
	case err == nil:
		if err := os.Remove(path); err != nil {
			return nil, nil, fmt.Errorf("remove stale socket: %w", err)
		}
	case !os.IsNotExist(err):
		return nil, nil, err
	}

	// Nothing can connect until listen, so a client that gets through has a
	// socket with its mode set, and Ready can't get ahead of this function.
	bound, err := bindSocket(path)
	if err != nil {
		return nil, nil, err
	}
	// The run directory is the real boundary. This is the second wall.
	if err := os.Chmod(path, socketPerm); err != nil {
		bound.discard()
		return nil, nil, err
	}
	sock, err := os.Stat(path)
	if err != nil {
		bound.discard()
		return nil, nil, err
	}
	ln, err := bound.listen()
	if err != nil {
		bound.discard()
		return nil, nil, err
	}
	return ln, sock, nil
}

// prepareDir makes the run directory private. Whoever can reach the socket can
// drive the daemon, so this fails closed where the home directory's rules fail
// open: a directory that is a symlink, or isn't ours, is refused rather than
// warned about. Unlike the home, it belongs to omni, so a loose mode is simply
// corrected.
func prepareDir(dir string) error {
	if err := os.MkdirAll(dir, privatePerm); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := checkOwner(fi); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if fi.Mode().Perm() != privatePerm {
		return os.Chmod(dir, privatePerm)
	}
	return nil
}

func prepareWriters(p Paths) error {
	if err := prepareDir(p.Dir); err != nil {
		return err
	}
	return prepareDir(p.Writers)
}

// prepareServers makes the directory first-party servers launch in, and clears out
// what a dead daemon left. The caller must hold the lock. A server of that daemon's
// that hasn't noticed yet is stopping, and it can't be reached with its socket gone.
func prepareServers(p Paths) error {
	if err := prepareDir(p.Servers); err != nil {
		return err
	}
	stale, err := os.ReadDir(p.Servers)
	if err != nil {
		return err
	}
	// One that won't go doesn't stop the daemon: each launch makes a directory of its
	// own, under a new name. Launches' temporary directories go the same way.
	for _, entry := range stale {
		_ = os.RemoveAll(filepath.Join(p.Servers, entry.Name()))
	}
	if err := prepareDir(p.Temp); err != nil {
		return err
	}
	if stale, err := os.ReadDir(p.Temp); err == nil {
		for _, entry := range stale {
			_ = os.RemoveAll(filepath.Join(p.Temp, entry.Name()))
		}
	}
	return nil
}

// SummaryFile is where the daemon keeps what it knows about sessions between runs,
// which a launch process can start its writer from.
func SummaryFile(home string) string { return filepath.Join(PathsFor(home).Dir, summaryFile) }

// ListenWriter binds the socket a launch process serves a session on. Whoever can
// reach it can write the session, so it goes behind the same walls as the daemon's.
// The caller must hold the session's lease, which makes anything at that path a dead
// process's.
func ListenWriter(home string, id event.SessionID) (*net.UnixListener, error) {
	p := PathsFor(home)
	path := api.WriterSocket(p.Writers, id)
	if len(path) > sunPathMax {
		return nil, fmt.Errorf("socket path %s is %d bytes, over the %d a Unix socket allows; set OMNI_HOME to a shorter path",
			path, len(path), sunPathMax)
	}
	if err := prepareWriters(p); err != nil {
		return nil, err
	}
	ln, _, err := listen(path)
	return ln, err
}

// Ready reports whether a daemon is answering on home's socket. A socket file
// alone doesn't count: it might be a dead daemon's.
func Ready(home string) bool {
	c, err := net.DialTimeout("unix", PathsFor(home).Socket, dialTimeout)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// captureSweepEvery is how often the daemon removes captures past their retention.
const captureSweepEvery = time.Hour

// sweepCaptures removes old captures now and every captureSweepEvery until ctx ends.
func sweepCaptures(ctx context.Context, srv *api.Server, logf func(string, ...any)) {
	tick := time.NewTicker(captureSweepEvery)
	defer tick.Stop()
	for {
		if _, err := srv.SweepCaptures(ctx); err != nil && ctx.Err() == nil {
			logf("removing old browser captures: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// shippedOptions are the launcher's for the servers omni ships, at home. Home is in
// them so a browser's egress proxy is one of omni's own ports.
func shippedOptions(home string, p Paths, models Models, drv driver.Bundle, logf func(string, ...any)) firstparty.Options {
	return firstparty.Options{Dir: p.Servers, Root: filepath.Join(home, shippedServers), Home: home, Catalog: firstparty.Catalog(), Enabled: models.FirstParty, Driver: drv,
		Prepare: prepareBrowser(home, models.BrowserHeaded), Temp: p.Temp, Logf: logf}
}
