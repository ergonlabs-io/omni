package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// daemonOptions is empty in production. Tests may supply relay roots.
var daemonOptions daemon.Options

const serveHelp = `omni serve — run the omni daemon, or install it as a service

USAGE
    omni serve             run in the foreground until SIGTERM or ctrl-C
    omni serve --install   write a launchd agent or systemd user unit
    omni -c native.max_steps=50 serve
                           override a native.*, models.* or budget.* key until it stops

There is one daemon per machine. ` + "`omni init`, `omni claude`, `omni codex`" + ` and the
commands that talk to it start it in the background when it isn't running. Agents
don't need it: they run the same without one, and their sessions just can't be
seen. ` + "`omni daemon`" + ` restarts, stops and uninstalls it.
`

func runServe(inv *Invocation) int {
	// A command a session runs must hold nothing of the daemon's, and a descriptor
	// whoever started the daemon left open would otherwise reach it.
	sandbox.KeepInheritedDescriptors()
	install := false
	for _, arg := range inv.SubcommandArgs {
		switch arg {
		case "--install":
			install = true
		case "--detached":
			// TestAutostartedDaemonIsDetached fails without this: sh, which Autostart
			// starts it through, would lead the session.
			daemon.Detached()
		case "--help", "-h":
			fmt.Fprint(os.Stdout, serveHelp)
			return exitOK
		default:
			return usageErr(serveHelp, "unknown serve argument %q", arg)
		}
	}

	home, err := config.Home()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	settings, err := config.ParseOverrides(inv.All("-c"))
	if err != nil {
		errorf("%v", err)
		return exitUsage
	}
	if len(settings) > 0 && install {
		errorf("-c lasts one run, so an installed service can't take it: set the key in omni.conf")
		return exitUsage
	}
	if install {
		return installService(home)
	}
	if err := checkServeSettings(home, settings); err != nil {
		errorf("%v", err)
		return exitUsage
	}

	daemon.Version = version
	daemon.Overrides = settings
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	err = daemon.RunWithOptions(ctx, home, log.New(os.Stderr, "", log.LstdFlags), daemonOptions)
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, daemon.ErrRunning):
		errorf("%v", err)
		hint("there is one daemon per machine, and it already serves %s", home)
		hint("to replace it, run: omni daemon stop")
		return exitUnavailable
	default:
		errorf("%v", err)
		return exitUnavailable
	}
}

// checkServeSettings refuses what a daemon wouldn't use, or would only find it can't
// when a session tried. It reads config for that and no other reason: a file that's
// wrong now is for a session's log to report, as it always is.
func checkServeSettings(home string, settings map[string]string) error {
	if len(settings) == 0 {
		return nil
	}
	for key := range settings {
		if !config.NativeKey(key) {
			return fmt.Errorf("-c %s doesn't apply to the daemon, which only takes native.*, models.*, budget.*, sandbox.* and mcp.* keys, and a backend's retry keys", key)
		}
	}
	eff, err := config.LoadFrom(home, daemon.NativeAgent, config.AgentDefaults{})
	if err != nil {
		return err
	}
	return applySettings(eff, settings)
}

func installService(home string) int {
	userHome, err := os.UserHomeDir()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	exe, err := os.Executable()
	if err != nil {
		errorf("cannot locate the omni binary: %v", err)
		return exitSoftware
	}
	svc, err := daemon.Install(runtime.GOOS, userHome, home, exe)
	if err != nil {
		errorf("%v", err)
		return exitUnavailable
	}
	fmt.Fprintf(os.Stdout, "wrote %s\n\nto start it now and at every login:\n  %s\n", svc.Path, svc.Activate)
	return exitOK
}

// autostartDaemon starts the daemon in the background if it isn't running, and
// waits for it to answer, so that the next command finds it. A
// failure is only worth a mention under --verbose: no command calling this
// needs the daemon, so its absence must not change what they do or print.
//
// `omni <agent>` uses startDaemonFor instead.
func autostartDaemon(inv *Invocation) {
	err := func() error {
		home, err := config.Home()
		if err != nil {
			return err
		}
		return reachDaemon(home)
	}()
	if err != nil && (inv.Has("--verbose") || inv.Has("-v")) {
		errorf("warning: daemon not started: %v", err)
	}
}

// noHomeYet says this machine has no omni home.
func noHomeYet() bool {
	home, err := config.Home()
	if err != nil {
		return false // the launch says so
	}
	_, err = os.Stat(home)
	return errors.Is(err, fs.ErrNotExist)
}

// firstRun sets up a machine that has no omni home before its first agent
// starts, and brings the daemon up while there is still a screen to say it on.
// None of it stops the launch, and nothing goes to stdout.
func firstRun() {
	home, err := config.Home()
	if err != nil {
		return
	}
	if _, err := config.Init(home); err != nil {
		errorf("warning: can't set up %s: %v", home, err)
		return
	}
	errorf("set up %s, as omni init does", home)
	if err := reachDaemon(home); err != nil {
		warnNoDaemon(err)
	}
}

// daemonWait is how long an agent's launch gives the daemon to come up before
// counting it as unavailable.
const daemonWait = 3 * time.Second

// startDaemonFor brings the daemon up behind an agent. An agent runs with no daemon,
// so none of this holds up the launch: it all happens to one side, and what it
// returns reports how that went, once, as the agent exits. Any sooner would write
// over the agent's screen. A session too short to have found out says nothing.
func startDaemonFor(home string) (report func()) {
	result := make(chan error, 1)
	go func() { result <- reachDaemon(home) }()
	return func() {
		select {
		case err := <-result:
			if err != nil {
				warnNoDaemon(err)
			}
		default:
		}
	}
}

// noDaemon holds one warning per run: there can be several ways to find out, and
// they all mean the same thing to the person at the terminal.
var noDaemon sync.Once

// warnNoDaemon says this session is out of the daemon's reach.
func warnNoDaemon(err error) {
	noDaemon.Do(func() { errorf("warning: clients can't see this session: %v", err) })
}

func reachDaemon(home string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := daemon.Autostart(home, exe); err != nil {
		return err
	}
	deadline := time.Now().Add(daemonWait)
	for !daemon.Ready(home) {
		if time.Now().After(deadline) {
			return fmt.Errorf("it didn't answer within %s; see %s", daemonWait, daemon.PathsFor(home).Log)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}
