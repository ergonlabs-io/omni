package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
)

const serveHelp = `omni serve — run the omni daemon

USAGE
    omni serve             run in the foreground until SIGTERM or ctrl-C
    omni serve --install   write a launchd agent or systemd user unit

There is one daemon per machine. ` + "`omni init` and `omni config`" + ` start it in
the background when it isn't running. Agents don't need it:
` + "`omni claude` and `omni codex`" + ` run the same with or without one.
`

func runServe(inv *Invocation) int {
	install := false
	for _, arg := range inv.SubcommandArgs {
		switch arg {
		case "--install":
			install = true
		case "--help", "-h":
			fmt.Fprint(os.Stdout, serveHelp)
			return exitOK
		default:
			errorf("unknown serve argument %q\n", arg)
			fmt.Fprint(os.Stderr, serveHelp)
			return exitUsage
		}
	}

	home, err := config.Home()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	if install {
		return installService(home)
	}

	daemon.Version = version
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	err = daemon.Run(ctx, home, log.New(os.Stderr, "", log.LstdFlags))
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, daemon.ErrRunning):
		errorf("%v\n", err)
		fmt.Fprintf(os.Stderr, "  there is one daemon per machine, and it already serves %s\n", home)
		fmt.Fprintf(os.Stderr, "  to replace it, stop that process and run this again\n")
		return exitUnavailable
	default:
		errorf("%v", err)
		return exitUnavailable
	}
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

// autostartDaemon starts the daemon in the background if it isn't running. A
// failure is only worth a mention under --verbose: no command calling this
// needs the daemon, so its absence must not change what they do or print.
//
// `omni <agent>` deliberately doesn't call this. Agents run with no daemon, and
// launching one must stay exactly as cheap and as quiet as it was.
func autostartDaemon(inv *Invocation) {
	err := func() error {
		home, err := config.Home()
		if err != nil {
			return err
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return daemon.Autostart(home, exe)
	}()
	if err != nil && (inv.Has("--verbose") || inv.Has("-v")) {
		errorf("warning: daemon not started: %v", err)
	}
}
