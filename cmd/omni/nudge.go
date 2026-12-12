package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/nudge"
	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/profile"
	"github.com/ergonlabs-io/omni/internal/proxy"
)

// nudgeFrom is who turned nudging on for a launch.
const (
	nudgeFromSession = "session"
	nudgeFromProject = "project"
)

// nudgeAsked is who turned nudging on, or "" if nobody did. As for the bridge, only a
// person's own words count: --nudge for one session, or the project's record in
// omni's own files. The environment, config files and repositories have no say, and
// nothing a message or a model says does.
func nudgeAsked(inv *Invocation, plan daemon.WrappedPlan) string {
	switch {
	case inv.Has("--nudge"):
		return nudgeFromSession
	case plan.Nudge:
		return nudgeFromProject
	}
	return ""
}

// idleDelivery is one terminal session's idle delivery. Every wrapped session
// has one: the owner's clients are told when a message is waiting. A person who opted
// in also gets the agent reminded, which needs the agent's hooks, the proxy and the
// terminal, and is skipped whenever any of them can't be had.
type idleDelivery struct {
	host        *api.Host
	mon         *nudge.Monitor
	hooks       *nudge.HookServer
	release     func() // takes the hooks' port off omni's own
	args        []string
	enabled     bool
	unavailable string

	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// planIdle sets up idle delivery for a session this process writes, or returns nil
// when it has no writer to tell the owner through. env is the agent's environment, and
// asked is nudgeAsked.
func planIdle(home string, host *api.Host, p *profile.Profile, agentArgs, env []string, asked string) *idleDelivery {
	if host == nil {
		return nil
	}
	d := &idleDelivery{host: host, mon: nudge.NewMonitor(nil), enabled: asked != ""}
	d.mon.WatchInput()
	d.mon.WatchRequests()
	if !d.enabled {
		return d
	}
	if p.Idle == nil {
		d.unavailable = p.Name + " has no hooks omni can use to tell when it is idle"
	} else if self, err := os.Executable(); err != nil {
		d.unavailable = "omni can't find its own executable: " + err.Error()
	} else if d.hooks, err = nudge.ListenHooks(d.mon); err != nil {
		d.unavailable = "omni couldn't listen for the agent's hooks: " + err.Error()
	} else if d.release, err = ownports.Hold(home, strings.TrimPrefix(d.hooks.Origin(), "http://")); err != nil {
		// A command let out to the whole network mustn't reach them.
		d.unavailable = "omni couldn't listen for the agent's hooks: " + err.Error()
		d.closeHooks()
	} else if launch, err := p.Idle(profile.IdleSpec{Self: self, URL: d.hooks.URL(), Args: agentArgs, Env: env}); err != nil {
		d.unavailable = err.Error()
		d.closeHooks()
	} else {
		d.args = launch.Args
	}
	if d.unavailable != "" {
		errorf("warning: --nudge was asked for and none will be typed: %s. You are still told when a message is waiting", d.unavailable)
	}
	return d
}

func (d *idleDelivery) closeHooks() {
	if d.hooks != nil {
		_ = d.hooks.Close()
		d.hooks = nil
	}
	if d.release != nil {
		d.release()
		d.release = nil
	}
}

// flags are the agent flags that carry the hooks.
func (d *idleDelivery) flags() []string {
	if d == nil {
		return nil
	}
	return d.args
}

// middleware shows the model requests that pass the proxy to the monitor.
func (d *idleDelivery) middleware() []proxy.RawMiddleware {
	if d == nil || !d.enabled {
		return nil
	}
	return []proxy.RawMiddleware{proxy.ActivityMiddleware(nudge.ModelPath, func() func() {
		d.mon.RequestStart()
		return d.mon.RequestEnd
	})}
}

// input shows the monitor what the person types.
func (d *idleDelivery) input() func([]byte) {
	if d == nil || !d.enabled {
		return nil
	}
	return d.mon.Input
}

// start begins following the session's log, with write as the way into the terminal.
// It is called once the agent is running.
func (d *idleDelivery) start(ctx context.Context, write func([]byte) error) {
	if d == nil {
		return
	}
	d.once.Do(func() {
		cfg := nudge.Config{Monitor: d.mon, Log: d.host.Notify, Enabled: d.enabled, Unavailable: d.unavailable}
		if d.enabled && d.unavailable == "" {
			cfg.Write = write
		}
		ctx, d.cancel = context.WithCancel(ctx)
		d.done = make(chan struct{})
		go func() {
			defer close(d.done)
			_ = nudge.Follow(ctx, d.host, nudge.New(cfg), 0)
		}()
	})
}

func (d *idleDelivery) close() {
	if d == nil {
		return
	}
	if d.cancel != nil {
		d.cancel()
		<-d.done
	}
	d.closeHooks()
}

// started is the launcher's callback, or nil when there is nothing to start.
func (d *idleDelivery) started(ctx context.Context) func(func([]byte) error) {
	if d == nil {
		return nil
	}
	return func(write func([]byte) error) { d.start(ctx, write) }
}

// idleHookDeadline bounds the hook command. The agent waits for it, so it is short.
const idleHookDeadline = 3 * time.Second

// runIdleHook is `omni idle-hook <url>`, the command the agent's idle hooks run. No
// person runs it, so it isn't in the help. It passes the event on stdin to the launch
// process and prints nothing. It always exits 0 and never says anything the agent
// could act on, so the worst a failure here does is make the agent look busy, which
// means no nudge.
func runIdleHook(args []string) int {
	if len(args) != 1 || !strings.HasPrefix(args[0], "http://127.0.0.1:") {
		return exitOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), idleHookDeadline)
	defer cancel()
	body, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return exitOK
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, args[0], bytes.NewReader(body))
	if err != nil {
		return exitOK
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := client.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
	}
	return exitOK
}
