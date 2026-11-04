package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// stopGrace is how long a server gets to stop once it has been told to.
const stopGrace = 2 * time.Second

// serverEnv are the only variables offered to a server. The sandbox keeps to its own
// list, and this holds without one: nothing from the daemon's environment reaches a
// server by being left in.
var serverEnv = []string{"PATH", "USER", "LOGNAME", "SHELL", "TZ", "LANG", "LC_ALL"}

// connectStdio starts a server and connects to it. Variables it declares are set by
// env inside the sandbox, because a variable handed to the sandbox's own wrapper
// would run before confinement does: LD_PRELOAD is one. The sandbox would drop them
// in any case.
func connectStdio(ctx context.Context, env tools.Env, s Server, esc tools.Escalation, offer offer) (*client, error) {
	cmd := tools.Command{Argv: argv(s), Dir: env.Workspace, Escalation: esc}
	for _, name := range serverEnv {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	svc, err := tools.StartService(env, cmd)
	if err != nil {
		return nil, err
	}
	stopServer, err := recordServer(svc, s, offer.record)
	if err != nil {
		svc.Stop(stopGrace)
		return nil, err
	}
	pipe := servicePipe{svc}
	// A line past the limit ends the connection: there's no way back into step
	// after one.
	transport := &taskTransport{
		Transport: &sdk.IOTransport{Reader: pipe, Writer: pipe, MaxLineLength: maxMessage},
		follow:    offer.follow,
		caps:      offer.options.Capabilities,
	}
	return connect(ctx, transport, offer, stopServer, func() error {
		if !svc.Ended() {
			return nil
		}
		if text := strings.TrimSpace(svc.Stderr()); text != "" {
			return fmt.Errorf("the server exited, and its last output was: %s", text)
		}
		return errors.New("the server exited")
	})
}

// servicePipe is a service as the SDK wants its two ends. Closing either is closing
// stdin, which is how a server is told to go. Stop does the rest.
type servicePipe struct{ svc *tools.Service }

func (p servicePipe) Read(b []byte) (int, error) {
	n, err := p.svc.Read(b)
	if errors.Is(err, io.ErrClosedPipe) {
		err = io.EOF
	}
	return n, err
}

func (p servicePipe) Write(b []byte) (int, error) { return p.svc.Write(b) }
func (p servicePipe) Close() error                { return p.svc.CloseStdin() }

// argv is what runs inside the sandbox, which is what an approval shows.
func argv(s Server) []string {
	var out []string
	if len(s.Env) > 0 {
		out = append(out, "/usr/bin/env")
		for _, k := range sortedKeys(s.Env) {
			out = append(out, k+"="+s.Env[k])
		}
	}
	return append(append(out, s.Command), s.Args...)
}

// recordServer puts a running server on the log, and returns what stops it. A server
// belongs to no call, so nothing else would tell a new run of the session that it
// was left running, in its sandbox and with the access it was approved. The record
// is closed only once the process is gone: a server that would not stop is left
// open for the next run to try again.
func recordServer(svc *tools.Service, s Server, record func(event.Item) error) (stop func(), err error) {
	if record == nil {
		return func() { svc.Stop(stopGrace) }, nil
	}
	ref, err := svc.Process()
	if err != nil {
		return nil, fmt.Errorf("the server could not be identified, so it is not running: %w", err)
	}
	item := event.Item{ID: event.ItemID("mcp-server:" + s.Name + ":" + randomID()), Version: event.Version,
		Body: event.MCPServer{Server: s.Name, State: event.ServerRunning, Process: &ref}}
	if err := record(item); err != nil {
		return nil, fmt.Errorf("the server could not be logged, so it is not running: %w", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			svc.Stop(stopGrace)
			if !svc.Ended() {
				return
			}
			item.Body = event.MCPServer{Server: s.Name, State: event.ServerStopped, Process: &ref}
			_ = record(item)
		})
	}, nil
}
