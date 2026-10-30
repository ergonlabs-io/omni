package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// Native runs native sessions inside the daemon.
type Native struct {
	// Root is the sessions directory, which a session's files live under.
	Root string
	// Provider picks the model API for a session.
	Provider func(event.SessionMeta) (provider.Provider, error)
	// Confine makes a session's sandbox, for a run. Nil means the real one. It
	// exists for tests: a host that can't sandbox has no way to run a session.
	Confine func(api.NativeSession) (Confinement, error)
	Limits  loop.Limits
}

// Confinement is a session's sandbox for the length of a run.
type Confinement interface {
	tools.Sandbox
	// Scratch is a directory the session can reach. The session's own files
	// aren't: they're under the omni home.
	Scratch() string
	Close() error
}

// noticeSandbox is what a session says when it can't run. Input is accepted before
// a run starts, so the log is the only place left to say so.
const noticeSandbox = "sandbox_unavailable"

// confine makes a run's sandbox. Grants are read from the log, so one takes effect
// on the next command with no restart. It never falls back to no sandbox.
func (n *Native) confine(s api.NativeSession) (Confinement, error) {
	if n.Confine != nil {
		return n.Confine(s)
	}
	return sandbox.New(sandbox.Options{Policy: sandbox.FromLog(s.Log, s.Meta.Folders, false)})
}

var _ api.Native = (*Native)(nil)

// config is what one session runs with.
func (n *Native) config(s api.NativeSession, sb tools.Sandbox, requests loop.RequestStore, outputDir string) (loop.Config, error) {
	p, err := n.Provider(s.Meta)
	if err != nil {
		return loop.Config{}, err
	}
	return loop.Config{
		Meta:      s.Meta,
		Log:       s.Log,
		Lease:     s.Lease,
		Provider:  p,
		Requests:  requests,
		OutputDir: outputDir,
		Sandbox:   sb,
		Gate:      loop.Gate{Log: s.Log},
		Deltas:    s.Delta,
		Limits:    n.Limits,
	}, nil
}

// Prepare implements api.Native. A session that can't be sandboxed is refused here,
// where the client can be told. The sandbox lasts only as long as the instructions
// take to read.
func (n *Native) Prepare(ctx context.Context, s api.NativeSession) error {
	sb, err := n.confine(s)
	if err != nil {
		return err
	}
	defer sb.Close()
	cfg, err := n.config(s, sb, nil, "")
	if err != nil {
		return err
	}
	session, err := loop.New(cfg)
	if err != nil {
		return err
	}
	return session.Prepare(ctx)
}

// Run implements api.Native.
func (n *Native) Run(ctx context.Context, s api.NativeSession) error {
	dir, err := sessionlog.Dir(n.Root, s.Meta.ID)
	if err != nil {
		return err
	}
	sb, err := n.confine(s)
	if err != nil {
		item := event.Item{ID: event.ItemID("sandbox:" + strconv.FormatInt(time.Now().UnixNano(), 36)), Version: event.Version,
			Body: event.Notice{Level: "error", Code: noticeSandbox, Text: err.Error()}}
		return errors.Join(err, appendOnly(ctx, s, item))
	}
	defer sb.Close()
	requests := sessionlog.OpenRequests(dir)
	defer requests.Close()
	cfg, err := n.config(s, sb, requests, filepath.Join(sb.Scratch(), "output"))
	if err != nil {
		return err
	}
	session, err := loop.New(cfg)
	if err != nil {
		return err
	}
	return session.Run(ctx)
}

func appendOnly(ctx context.Context, s api.NativeSession, item event.Item) error {
	_, err := s.Log.Append(ctx, s.Lease.Epoch(), item)
	return err
}
