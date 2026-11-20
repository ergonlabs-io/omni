package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The paths case runs what starts, recovers, forks and hosts a session on one native
// session as big as the big case's, each in a process of its own so that its peak
// memory is its own, and holds each to a memory limit: none of them may hold the log.
const (
	pathsID       event.SessionID = "ses_p" // short, as its writer's socket path has a limit
	pathChildArg                  = "-path-child"
	pathMemTarget                 = 256 // MB of peak RSS each path may reach
	pathLimit                     = 20 * time.Minute
	pathModel                     = "claude-bench"
)

func (h *harness) sessionPaths(ctx context.Context) error {
	home := h.caseDir("paths") // the case's own, which keeps its writer's socket path short
	root := filepath.Join(home, "sessions")
	work := filepath.Join(home, "work")
	for _, dir := range []string{root, work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	t0 := time.Now()
	entries, size, err := seedNative(root, work, pathsID, uint64(h.scaled(bigEntries, 5000)))
	if err != nil {
		return err
	}
	h.report.note("paths session: %d entries, %s, seeded in %s", entries, gb(size), time.Since(t0).Round(time.Second))

	// A run's start, settling what the last one left: here a call that was going.
	if err := h.pathChild(ctx, "loop Settle, a call left open", "settle", root, home); err != nil {
		return err
	}

	// The daemon decides from the session's summary whether it needs settling at
	// start, and forks it. The first start has no summary to go on and builds one.
	if err := h.pathDaemon(ctx, home, "daemon start, first, and session.get", func(ctx context.Context, c *api.Client) error {
		var out api.SessionResult
		return c.Call(ctx, "session.get", api.SessionRef{SessionID: pathsID}, &out)
	}); err != nil {
		return err
	}
	if err := h.pathDaemon(ctx, home, "daemon start, again, and session.get", func(ctx context.Context, c *api.Client) error {
		var out api.SessionResult
		return c.Call(ctx, "session.get", api.SessionRef{SessionID: pathsID}, &out)
	}); err != nil {
		return err
	}
	if err := h.pathDaemon(ctx, home, "session.fork at 1% of it", func(ctx context.Context, c *api.Client) error {
		from := entries / 100
		var out api.ForkResult
		return c.Call(ctx, "session.fork", api.ForkParams{SessionID: pathsID, ClientMsgID: "paths-fork", FromSeq: &from}, &out)
	}); err != nil {
		return err
	}

	// A launch process taking the session's writer, from the summary the daemon saved
	// on its way out, and from the top.
	if err := h.pathChild(ctx, "NewHost, from the daemon's summary", "host", root, home); err != nil {
		return err
	}
	if err := h.pathChild(ctx, "NewHost, from the top", "host-top", root, home); err != nil {
		return err
	}

	// The daemon meeting a launch process that is already writing the session, as it
	// does after a restart. A remote writer is a wrapped session's.
	if err := setKind(root, pathsID, "wrapped:claude"); err != nil {
		return err
	}
	if err := h.pathRemote(ctx, root, home); err != nil {
		return err
	}
	if err := setKind(root, pathsID, "native"); err != nil {
		return err
	}

	// Last, because it ends the session: a run's start, up to where it would drive.
	return h.pathChild(ctx, "loop Run, as far as its first turn", "run", root, home)
}

// seedNative writes a native session with a prefix, the big case's entries, and a call
// still going at the end, as a daemon that died would leave it.
func seedNative(root, work string, id event.SessionID, entries uint64) (uint64, int64, error) {
	meta := event.SessionMeta{ID: id, Kind: "native", Epoch: 1, CreatedAtMs: 1, Model: pathModel,
		Folders: []event.Folder{{Path: work, Access: event.AccessRW}}}
	dir, err := seedMeta(root, meta)
	if err != nil {
		return 0, 0, err
	}
	w, err := newSeedWriter(dir, id)
	if err != nil {
		return 0, 0, err
	}
	prefix, err := project.Freeze(project.Spec{Family: provider.FamilyAnthropic, Model: pathModel, System: "bench",
		Params: []byte(`{"max_tokens":1024}`), CacheKey: string(id)})
	if err != nil {
		return 0, 0, err
	}
	if err := w.add(prefix); err != nil {
		return 0, 0, err
	}
	r := rand.New(rand.NewPCG(3, 4))
	for i := uint64(1); i < entries; i++ {
		if err := w.add(event.Item{ID: event.ItemID("itm_" + strconv.FormatUint(i, 10)), Body: bigBody(r, i)}); err != nil {
			return 0, 0, err
		}
	}
	open := event.ToolCall{ToolCallID: "call-open", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "run a command",
		Status: event.ToolInProgress, RawInput: json.RawMessage(`{"command":"true"}`)}
	if err := w.add(event.Item{ID: "tool:call-open", Body: open}); err != nil {
		return 0, 0, err
	}
	size := int64(0)
	segs, _ := filepath.Glob(filepath.Join(dir, "log", "*.seg"))
	for _, s := range segs {
		if info, err := os.Stat(s); err == nil {
			size += info.Size()
		}
	}
	return w.seq, size, w.finish()
}

// setKind rewrites a session's kind, which is all that tells the daemon whose
// writer it is.
func setKind(root string, id event.SessionID, kind event.SessionKind) error {
	path := filepath.Join(root, string(id), "meta.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var meta event.SessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return err
	}
	meta.Kind = kind
	_, err = seedMeta(root, meta)
	return err
}

// child is a process this case runs, watched for memory like a daemon.
type child struct {
	cmd    *exec.Cmd
	out    *bufio.Reader
	in     io.WriteCloser
	peak   atomic.Int64
	capped atomic.Bool
	done   chan struct{}
	err    error
}

func (h *harness) startChild(mode, root, home string) (*child, error) {
	cmd := exec.Command(os.Args[0], pathChildArg, mode, root, home, string(pathsID))
	cmd.Env = append(os.Environ(), "OMNI_HOME="+home)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	c := &child{cmd: cmd, out: bufio.NewReader(out), in: in, done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		tick := time.NewTicker(rssEvery)
		defer tick.Stop()
		for {
			select {
			case <-c.done:
				return
			case <-tick.C:
			}
			if rss, err := rssOf(cmd.Process.Pid); err == nil {
				if rss > c.peak.Load() {
					c.peak.Store(rss)
				}
				if rss > h.rssCap {
					c.capped.Store(true)
					cmd.Process.Kill()
					return
				}
			}
		}
	}()
	return c, nil
}

// wait ends the child and returns its peak RSS in MB, from the kernel if it says.
func (c *child) wait() float64 {
	c.in.Close()
	c.err = c.cmd.Wait()
	close(c.done)
	peak := c.peak.Load()
	if c.cmd.ProcessState != nil {
		peak = max(peak, maxRSS(c.cmd.ProcessState))
	}
	return float64(peak) / (1 << 20)
}

// pathChild runs one path in a child and reports its time and peak memory.
func (h *harness) pathChild(ctx context.Context, metric, mode, root, home string) error {
	c, err := h.startChild(mode, root, home)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { c.cmd.Process.Kill() })
	defer stop()
	timer := time.AfterFunc(pathLimit, func() { c.cmd.Process.Kill() })
	defer timer.Stop()
	line, _ := c.out.ReadString('\n')
	peak := c.wait()
	took, perr := strconv.ParseFloat(strings.TrimSpace(line), 64)
	h.pathResult(metric, peak, took, c.capped.Load(), errors.Join(c.err, perr))
	return ctx.Err()
}

func (h *harness) pathResult(metric string, peakMB, tookMs float64, capped bool, err error) {
	res := result{Case: "paths", Metric: metric + ", peak RSS", Unit: "MB", Value: peakMB, Target: pathMemTarget,
		Note: fmt.Sprintf("took %.0f ms", tookMs)}
	switch {
	case capped:
		res.Stopped, res.Note = true, fmt.Sprintf("killed at the %d MB memory cap", h.rssCap>>20)
	case err != nil:
		res.Stopped, res.Note = true, "failed: "+err.Error()
	}
	h.report.add(res)
}

// pathDaemon starts a daemon on the home, makes one call, stops it, and reports the
// daemon's peak memory over all of that, start included.
func (h *harness) pathDaemon(ctx context.Context, home, metric string, fn func(context.Context, *api.Client) error) error {
	t := time.Now()
	p, err := h.startDaemon(ctx, home, 0, false)
	if err != nil {
		return err
	}
	c, err := p.dial(ctx)
	if err == nil {
		callCtx, cancel := context.WithTimeout(ctx, pathLimit)
		err = fn(callCtx, c)
		cancel()
		c.Close()
	}
	took := ms(time.Since(t))
	peak := max(p.peakMB(), p.rssMB()) // a short call can fall between samples
	p.stop()
	h.pathResult(metric, peak, took, p.capped.Load(), err)
	return ctx.Err()
}

// pathRemote has a child host the session's writer on its socket, and a daemon meet it.
func (h *harness) pathRemote(ctx context.Context, root, home string) error {
	c, err := h.startChild("serve", root, home)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { c.cmd.Process.Kill() })
	defer stop()
	if line, err := c.out.ReadString('\n'); err != nil {
		c.wait()
		return fmt.Errorf("writer child: %v: %q", err, line)
	}
	err = h.pathDaemon(ctx, home, "daemon meeting a writer already going, session.get", func(ctx context.Context, cl *api.Client) error {
		var out api.SessionResult
		if err := cl.Call(ctx, "session.get", api.SessionRef{SessionID: pathsID}, &out); err != nil {
			return err
		}
		if out.Session.State == api.StateUnknown {
			return errors.New("the daemon didn't reach the writer")
		}
		return nil
	})
	peak := c.wait()
	h.report.add(result{Case: "paths", Metric: "launch process serving it, peak RSS", Unit: "MB", Value: peak, Target: pathMemTarget})
	return err
}

// runPathChild is one path, in a process of its own. It prints how long the path took.
func runPathChild(args []string) {
	if len(args) != 4 {
		os.Exit(2)
	}
	mode, root, home, id := args[0], args[1], args[2], event.SessionID(args[3])
	if err := pathChild(mode, root, home, id); err != nil {
		fmt.Fprintln(os.Stderr, "path child:", err)
		os.Exit(1)
	}
}

func pathChild(mode, root, home string, id event.SessionID) error {
	ctx := context.Background()
	store := sessionlog.NewStore(root)
	lease, err := store.Acquire(ctx, id)
	if err != nil {
		return err
	}
	defer lease.Release()
	log, err := store.Open(ctx, id)
	if err != nil {
		return err
	}
	defer log.Close()
	t := time.Now()
	switch mode {
	case "settle", "run":
		s, err := benchSession(ctx, store, root, id, log, lease)
		if err != nil {
			return err
		}
		if mode == "settle" {
			err = s.Settle(ctx)
		} else {
			// Ended at its tail, a run stops once it has started, before any turn: what is
			// measured is its start.
			item := event.Item{ID: "bench-cancel", Body: event.Notice{Level: "info", Code: loop.NoticeCancelled, Text: "bench"}}
			if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
				return err
			}
			err = s.Run(ctx)
		}
		if err != nil {
			return err
		}
	case "host", "host-top":
		summaries := summaryFile(home)
		if mode == "host-top" {
			summaries = ""
		}
		host, err := newHost(ctx, id, log, lease, summaries)
		if err != nil {
			return err
		}
		// Close closes the log too, and the deferred Close finds it closed.
		defer host.Close()
	case "serve":
		host, err := newHost(ctx, id, log, lease, summaryFile(home))
		if err != nil {
			return err
		}
		defer host.Close()
		ln, err := daemon.ListenWriter(home, id)
		if err != nil {
			return err
		}
		secret, err := daemon.WriterSecret(home)
		if err != nil {
			return err
		}
		host.ExpectDaemon(secret, daemon.PathsFor(home).Owner, daemon.PathsFor(home).Socket)
		host.Serve(ln)
		fmt.Println(ms(time.Since(t)))
		io.Copy(io.Discard, os.Stdin) // until the harness is done with it
		return nil
	default:
		return fmt.Errorf("no path %q", mode)
	}
	fmt.Println(ms(time.Since(t)))
	return nil
}

// benchSession is a session with all a start needs, and a provider nothing calls.
func benchSession(ctx context.Context, store sessionlog.Store, root string, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) (*loop.Session, error) {
	meta, err := store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	dir, err := sessionlog.Dir(root, id)
	if err != nil {
		return nil, err
	}
	p, err := provider.NewAnthropic(provider.Options{BaseURL: "http://127.0.0.1:9"})
	if err != nil {
		return nil, err
	}
	return loop.New(loop.Config{
		Meta: meta, Log: log, Lease: lease, Provider: p, Sandbox: tools.Unconfined{},
		Capacity: capacity.New(capacity.Options{}).Account("bench", 1),
		Requests: sessionlog.OpenRequests(dir),
		Limits:   loop.Limits{Grace: time.Second},
	})
}
