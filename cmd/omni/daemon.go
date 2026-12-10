package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

const daemonHelp = `omni daemon — see, restart, stop or uninstall the daemon

USAGE
    omni daemon [status]
    omni daemon restart [--force]
    omni daemon stop [--force]
    omni daemon uninstall [--force]

After an upgrade the daemon that was running goes on running. A newer omni that
finds an older one restarts it, if that cuts nothing off; if it would, it says
what is in the way. It never restarts a newer daemon.

restart and stop refuse while a native session is in the middle of a turn, a
session is waiting for an answer, a background task is unfinished or a schedule
is active, which a restart holds. Agents in a terminal don't count: they carry
on without a daemon, and the next one finds them.

uninstall stops the daemon, removes the service ` + "`omni serve --install`" + ` wrote,
and says what is left for you to delete. It deletes nothing of yours.

FLAGS
    --force    go ahead even though it cuts something off
`

// probeWait is how long a daemon has to say what it is.
const probeWait = 2 * time.Second

func clientInfo() api.ClientInfo {
	return api.ClientInfo{Name: clientName, Version: version, ID: rand.Text()}
}

func probeDaemon(ctx context.Context, home string) (*daemon.Running, error) {
	ctx, cancel := context.WithTimeout(ctx, probeWait)
	defer cancel()
	return daemon.Probe(ctx, home)
}

// settleDaemon deals with a daemon of another build than this omni, which is what an
// upgrade leaves behind. An older one is restarted if that cuts nothing off. Anything
// else is only said, on stderr: a newer daemon is never replaced by an older omni,
// so two copies on one machine don't take turns. It reports whether it restarted it.
// With no daemon, or one of this build, it does and says nothing.
func settleDaemon(ctx context.Context, home string) bool {
	r, err := probeDaemon(ctx, home)
	if err != nil {
		return false
	}
	defer r.Close()
	if r.Version == version || r.Version == "" {
		return false
	}
	say := func(msg string, hints ...string) bool {
		report(&failure{msg: msg, hints: hints})
		return false
	}
	switch {
	case daemon.Older(version, r.Version):
		return say(fmt.Sprintf("the daemon is omni %s, newer than this one (%s)", r.Version, version),
			"update this omni, or run this one instead with: omni daemon restart")
	case !daemon.Older(r.Version, version):
		return say(fmt.Sprintf("the daemon is omni %s, and this is %s", r.Version, version),
			"to run this one: omni daemon restart")
	}
	old := fmt.Sprintf("the daemon is still omni %s, from before this one (%s)", r.Version, version)

	exe, err := os.Executable()
	if err != nil {
		return say(old, "to run this one: omni daemon restart")
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return say(old, "to run this one: omni daemon restart")
	}
	// Restarting would only bring back what the service runs, each time.
	if svc, ok := daemon.FindService(userHome, home); ok && !svc.Runs(exe) && svc.Loaded() {
		return say(old, "its service runs "+svc.Exe, "to point it at this one: omni serve --install, then omni daemon restart")
	}

	ctx, cancel := context.WithTimeout(ctx, connectWait)
	defer cancel()
	busy, err := r.Busy(ctx, clientInfo())
	if err != nil {
		return say(old, fmt.Sprintf("it couldn't say what it is doing, so it was left: %v", err), "to restart it anyway: omni daemon restart --force")
	}
	if len(busy) > 0 {
		hints := append([]string{"it was left running, because a restart would cut this off:"}, indent(busy)...)
		return say(old, append(hints, "restart it when that's done: omni daemon restart", "or now: omni daemon restart --force")...)
	}
	// Not ctx, which is for the questions: stopping and starting have their own limits.
	if err := r.Stop(context.Background()); err != nil {
		return say(old, err.Error())
	}
	if err := daemon.Start(context.Background(), home, userHome, exe); err != nil {
		return say("stopped the older daemon, and the new one didn't start: " + err.Error())
	}
	// Whatever else starts daemons on this machine may have got there first.
	if now, err := probeDaemon(ctx, home); err == nil {
		defer now.Close()
		if now.Version != version {
			report(&failure{msg: fmt.Sprintf("restarted the daemon, and the one that answers now is omni %s, not %s", now.Version, version),
				hints: []string{"something else on this machine starts it: see omni daemon status"}})
			return true
		}
	}
	errorf("restarted the daemon: it was omni %s, and this is %s", r.Version, version)
	return true
}

func indent(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = "  " + l
	}
	return out
}

func runDaemon(inv *Invocation) int {
	verb, force := "", false
	for _, arg := range inv.SubcommandArgs {
		switch {
		case arg == "--help" || arg == "-h" || arg == "help":
			fmt.Fprint(os.Stdout, daemonHelp)
			return exitOK
		case arg == "--force":
			force = true
		case verb == "" && (arg == "status" || arg == "restart" || arg == "stop" || arg == "uninstall"):
			verb = arg
		default:
			return usageErr(daemonHelp, "daemon: unknown argument %q", arg)
		}
	}
	home, err := config.Home()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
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
	ctx, cancel := signalContext()
	defer cancel()
	c := daemonCommand{home: home, userHome: userHome, exe: exe, out: os.Stdout}
	switch verb {
	case "restart":
		err = c.restart(ctx, force)
	case "stop":
		err = c.stop(ctx, force)
	case "uninstall":
		err = c.uninstall(ctx, force)
	default:
		err = c.status(ctx)
	}
	if err != nil {
		return report(err)
	}
	return exitOK
}

type daemonCommand struct {
	home, userHome, exe string
	out                 io.Writer
}

// running is the daemon, or nil if there is none. One that holds the lock and doesn't
// answer is an error: nothing here ends a process it can't ask the kernel about.
func (c daemonCommand) running(ctx context.Context) (*daemon.Running, error) {
	r, err := probeDaemon(ctx, c.home)
	if err == nil {
		return r, nil
	}
	if pid := daemon.LockHolder(c.home); pid > 0 {
		return nil, &failure{code: exitUnavailable, msg: fmt.Sprintf("a daemon, pid %d by its lock file, is there and doesn't answer: %v", pid, err),
			hints: []string{"its log is " + daemon.PathsFor(c.home).Log, "end that process yourself, then run this again"}}
	}
	return nil, nil
}

// end stops the daemon if there is one, and returns it. Without force it refuses
// while that would cut something off.
func (c daemonCommand) end(ctx context.Context, verb string, force bool) (*daemon.Running, error) {
	r, err := c.running(ctx)
	if err != nil || r == nil {
		return nil, err
	}
	defer r.Close()
	if !force {
		anyway := "to go ahead anyway: omni daemon " + verb + " --force"
		asked, cancel := context.WithTimeout(ctx, connectWait)
		defer cancel()
		busy, err := r.Busy(asked, clientInfo())
		if err != nil {
			return nil, &failure{code: exitUnavailable, msg: fmt.Sprintf("the daemon couldn't say what it is doing: %v", err), hints: []string{anyway}}
		}
		if len(busy) > 0 {
			return nil, &failure{code: exitUnavailable, msg: "not done, because it would cut this off:", hints: append(busy, anyway)}
		}
	}
	if err := r.Stop(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

func (c daemonCommand) status(ctx context.Context) error {
	r, err := c.running(ctx)
	if err != nil {
		return err
	}
	if r == nil {
		fmt.Fprintln(c.out, "the daemon isn't running")
	} else {
		defer r.Close()
		fmt.Fprintf(c.out, "the daemon is running: omni %s, pid %d, for %s\n", r.Version, r.PID, c.home)
		if r.Version != version {
			fmt.Fprintf(c.out, "this omni is %s; to run it instead: omni daemon restart\n", version)
		}
	}
	if svc, ok := daemon.FindService(c.userHome, c.home); ok {
		fmt.Fprintf(c.out, "service: %s, which runs %s\n", svc.Path, svc.Exe)
	}
	return nil
}

func (c daemonCommand) stop(ctx context.Context, force bool) error {
	r, err := c.end(ctx, "stop", force)
	if err != nil {
		return err
	}
	if r == nil {
		fmt.Fprintln(c.out, "the daemon isn't running")
		return nil
	}
	fmt.Fprintf(c.out, "stopped the daemon (omni %s, pid %d); the next command that needs one starts it again\n", r.Version, r.PID)
	if _, ok := daemon.FindService(c.userHome, c.home); ok {
		fmt.Fprintln(c.out, "its service starts it again at your next login")
	}
	return nil
}

func (c daemonCommand) restart(ctx context.Context, force bool) error {
	if _, err := os.Stat(c.home); errors.Is(err, os.ErrNotExist) {
		return &failure{code: exitConfig, msg: c.home + " does not exist", hints: []string{"create it with: omni init"}}
	}
	if _, err := c.end(ctx, "restart", force); err != nil {
		return err
	}
	if err := daemon.Start(ctx, c.home, c.userHome, c.exe); err != nil {
		return err
	}
	return c.status(ctx)
}

func (c daemonCommand) uninstall(ctx context.Context, force bool) error {
	r, err := c.end(ctx, "uninstall", force)
	if err != nil {
		return err
	}
	if r != nil {
		fmt.Fprintf(c.out, "stopped the daemon (pid %d)\n", r.PID)
	}
	if svc, ok := daemon.FindService(c.userHome, c.home); ok {
		if err := svc.Remove(); err != nil {
			return &failure{code: exitUnavailable, msg: err.Error(), hints: []string{"the service definition is still at " + svc.Path}}
		}
		fmt.Fprintf(c.out, "removed the service %s\n", svc.Path)
	} else {
		fmt.Fprintln(c.out, "no service was installed for this home")
	}
	fmt.Fprint(c.out, leftBehind(c.home, c.exe, runtime.GOOS))
	return nil
}

// leftBehind is what uninstall doesn't delete, and how a person does, on goos.
func leftBehind(home, exe, goos string) string {
	var b strings.Builder
	b.WriteString("\nLeft for you to delete, if you want them gone:\n")
	fmt.Fprintf(&b, "  %s\n      sessions, settings and what omni downloaded: rm -rf %s\n", home, shellWord(home))
	b.WriteString(`  your keychain
      API keys and MCP sign-ins you added, under omni-provider-keys, omni-mcp-auth
      and omni-skill-identity. ` + "`omni key remove`" + ` and ` + "`omni mcp logout`" + ` remove
      them; run ` + "`omni daemon stop`" + ` again afterwards.
`)
	if goos == "darwin" {
		// Chrome for Testing makes it the first time omni's browser keeps cookies under
		// an OS key. Any Chromium build uses the same name, so it may not be omni's alone.
		fmt.Fprintf(&b, "  the Keychain item %q\n      the key omni's Chrome for Testing kept browser cookies under. Other Chromium-based\n"+
			"      browsers use the same item: delete it only if you run none, with\n      security delete-generic-password -s %s\n",
			driver.KeychainItem, shellWord(driver.KeychainItem))
	}
	fmt.Fprintf(&b, "  %s\n      the program: rm %s\n", exe, shellWord(exe))
	b.WriteString("\nAny other omni command starts a daemon again.\n")
	return b.String()
}

// shellWord is s as one word of a shell command.
func shellWord(s string) string {
	if !strings.ContainsAny(s, " \t\n'\"\\$`&;|<>()*?[]{}#~!") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
