package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// The CLI is an ordinary client of the daemon. Everything `omni sessions`,
// `omni attach` and `omni chat` know about a session comes over the protocol in
// internal/daemon/api, the same one the desktop and the phone speak. The daemon
// package is here only to find its socket and start it.

const (
	clientName = "omni-cli"
	// connectWait is how long a daemon gets to come up, autostarted or not.
	connectWait = 5 * time.Second
	// reconnectWait is how long a daemon gets to come back. It covers a restart,
	// which an upgrade does. The session isn't lost past it, only this client.
	reconnectWait = 10 * time.Second
	dialRetry     = 50 * time.Millisecond
)

// failure is an error for a person: what failed, then why and what to do next.
type failure struct {
	code  int
	msg   string
	hints []string
}

func (f *failure) Error() string { return f.msg }

// report prints err and returns the exit code it calls for.
func report(err error) int {
	var f *failure
	if !errors.As(err, &f) {
		f = &failure{code: exitUnavailable, msg: err.Error()}
		var refused *api.Error
		if errors.As(err, &refused) {
			f.msg = refused.Message
		}
	}
	if len(f.hints) == 0 {
		errorf("%s", f.msg)
		return f.code
	}
	errorf("%s\n", f.msg)
	for _, hint := range f.hints {
		fmt.Fprintf(os.Stderr, "  %s\n", hint)
	}
	return f.code
}

// signalContext is cancelled by the signals that mean "leave". Leaving a session
// is the normal way out of attach and chat, and the session carries on.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
}

// daemonConn is a connection to the daemon that can be replaced. A clientMsgId
// is only unique per client, so the identity stays the same for the whole run,
// and a retry on a new connection is still a retry.
type daemonConn struct {
	socket string
	hello  api.HelloParams

	// remote is this device's name for the paired device the connection goes to,
	// or empty for the local daemon. local is the local daemon's hello answer.
	remote string
	local  api.HelloResult
	// remoteName is what the remote daemon calls itself.
	remoteName string

	mu sync.Mutex
	c  *api.Client
}

// connect reaches the daemon, starting it if it isn't running.
func connect(ctx context.Context) (*daemonConn, error) {
	home, err := config.Home()
	if err != nil {
		return nil, &failure{code: exitConfig, msg: err.Error()}
	}
	if _, err := os.Stat(home); os.IsNotExist(err) {
		return nil, &failure{code: exitConfig, msg: fmt.Sprintf("%s does not exist", home),
			hints: []string{"sessions live under the omni home, and there isn't one yet", "create it with: omni init"}}
	}
	tellRetentionOnTerminal(home)
	exe, err := os.Executable()
	if err != nil {
		return nil, &failure{code: exitSoftware, msg: fmt.Sprintf("cannot locate the omni binary: %v", err)}
	}
	if err := daemon.Autostart(home, exe); err != nil {
		return nil, unreachable(home, err)
	}
	d := &daemonConn{
		socket: daemon.PathsFor(home).Socket,
		hello: api.HelloParams{
			Protocol: api.ProtocolVersion,
			Client:   clientInfo(),
		},
	}
	dial := func() error {
		wait, cancel := context.WithTimeout(ctx, connectWait)
		defer cancel()
		_, err := d.client(wait)
		return err
	}
	err = dial()
	// A daemon left from before an upgrade answers, in this protocol or another.
	if otherBuild(err, d.local.Daemon.Version) && settleDaemon(ctx, home) {
		d.close()
		err = dial()
	}
	if err != nil {
		var refused *api.Error
		if errors.As(err, &refused) || ctx.Err() != nil {
			return nil, err
		}
		return nil, unreachable(home, err)
	}
	return d, nil
}

// otherBuild reports whether a handshake shows a daemon that isn't this omni's build.
func otherBuild(err error, daemonVersion string) bool {
	var refused *api.Error
	if errors.As(err, &refused) {
		return refused.Data.Code == api.CodeVersionMismatch
	}
	return err == nil && daemonVersion != version
}

func unreachable(home string, err error) error {
	return &failure{code: exitUnavailable, msg: fmt.Sprintf("cannot reach the daemon: %v", err), hints: []string{
		"sessions are served by the daemon, and it isn't answering",
		"its log is " + daemon.PathsFor(home).Log,
		"run it in the foreground to see why: omni serve",
	}}
}

// client returns the connection, dialling until ctx ends if there is none.
func (d *daemonConn) client(ctx context.Context) (*api.Client, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.c != nil {
		return d.c, nil
	}
	for {
		var c *api.Client
		var err error
		if d.remote != "" {
			var hello api.HelloResult
			c, hello, _, err = api.DialVia(ctx, d.socket, d.hello, d.remote, d.hello)
			if err == nil {
				d.remoteName = hello.Daemon.Device
			}
		} else {
			var hello api.HelloResult
			c, hello, err = api.Dial(ctx, d.socket, d.hello)
			if err == nil {
				d.local = hello
			}
		}
		if err == nil {
			d.c = c
			return c, nil
		}
		var refused *api.Error
		if errors.As(err, &refused) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(dialRetry):
		}
	}
}

// reconnect is client with the time a daemon gets to come back.
func (d *daemonConn) reconnect(ctx context.Context) (*api.Client, error) {
	wait, cancel := context.WithTimeout(ctx, reconnectWait)
	defer cancel()
	return d.client(wait)
}

// drop forgets a connection that has failed, unless someone already has.
func (d *daemonConn) drop(c *api.Client) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c.Close()
	if d.c == c {
		d.c = nil
	}
}

func (d *daemonConn) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.c != nil {
		d.c.Close()
		d.c = nil
	}
}

// call makes a request, and makes it again once on a new connection if the first
// one fails. Every command carries a clientMsgId, so the retry can't land twice.
func (d *daemonConn) call(ctx context.Context, method string, params, out any) error {
	var err error
	for range 2 {
		var c *api.Client
		if c, err = d.reconnect(ctx); err != nil {
			return err
		}
		err = c.Call(ctx, method, params, out)
		var refused *api.Error
		if err == nil || errors.As(err, &refused) || ctx.Err() != nil {
			return err
		}
		d.drop(c)
	}
	return err
}

// rewriteAddress gives arg, a session address, the remote daemon's own name for
// its device, which is how that daemon reads addresses. Anything that isn't an
// address with a device part is returned as it was.
func rewriteAddress(arg, remoteName string) string {
	a, err := address.Parse(arg)
	if err != nil || a.Device == "" {
		return arg
	}
	a.Device = remoteName
	return a.String()
}

// remoteDevice is the device an address names, if it is not the local one.
func remoteDevice(arg, local string) string {
	a, err := address.Parse(arg)
	if err != nil || a.Device == "" || a.Device == local {
		return ""
	}
	return a.Device
}

// toDevice makes d a connection to the paired device this one calls device,
// through the local daemon. On an error d is closed.
func (d *daemonConn) toDevice(ctx context.Context, device string) error {
	d.close()
	d.remote = device
	wait, cancel := context.WithTimeout(ctx, connectWait)
	defer cancel()
	if _, err := d.client(wait); err != nil {
		d.close()
		var refused *api.Error
		if errors.As(err, &refused) || ctx.Err() != nil {
			return err
		}
		return &failure{code: exitUnavailable, msg: fmt.Sprintf("cannot reach %s: %v", device, err),
			hints: []string{"it must be paired, online, and allow this device: omni peers allow on that device"}}
	}
	return nil
}

// connectFor connects to the daemon that arg, a session address, belongs to: the
// local one for a bare name or this device's own address, or a paired device's,
// through the local daemon. In the second case it rewrites *arg to carry the
// remote daemon's own name for itself, which is how that daemon reads addresses.
func connectFor(ctx context.Context, arg *string) (*daemonConn, error) {
	d, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	device := remoteDevice(*arg, d.local.Daemon.Device)
	if device == "" {
		return d, nil
	}
	if err := d.toDevice(ctx, device); err != nil {
		return nil, err
	}
	if d.remoteName != "" {
		*arg = rewriteAddress(*arg, d.remoteName)
	}
	return d, nil
}
