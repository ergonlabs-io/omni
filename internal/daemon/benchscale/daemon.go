package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

const rssEvery = 100 * time.Millisecond

// proc is a daemon this run started. It is always stopped by its own PID. A watcher
// samples its memory, and kills it if it passes the cap, because a daemon reading a
// 10 GB log into memory must not take the machine down with it.
type proc struct {
	cmd     *exec.Cmd
	home    string
	stderr  string
	started time.Time

	peak   atomic.Int64
	capped atomic.Bool
	done   chan struct{}
	once   sync.Once
	err    error
}

// startDaemon runs `omni serve` on home. A non-zero fdLimit starts it with that
// soft file limit, and the hard limit too if hard is set.
func (h *harness) startDaemon(ctx context.Context, home string, fdLimit int, hard bool) (*proc, error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	stderr := filepath.Join(home, "daemon.stderr")
	logFile, err := os.Create(stderr)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	var cmd *exec.Cmd
	if fdLimit > 0 {
		flag := "-Sn"
		if hard {
			flag = "-n"
		}
		cmd = exec.Command("/bin/sh", "-c", fmt.Sprintf(`ulimit %s %d && exec "$0" serve`, flag, fdLimit), h.omni)
	} else {
		cmd = exec.Command(h.omni, "serve")
	}
	cmd.Env = append(os.Environ(), "OMNI_HOME="+home)
	cmd.Stderr = logFile
	p := &proc{cmd: cmd, home: home, stderr: stderr, started: time.Now(), done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	go p.watch(h.rssCap)
	if err := p.waitReady(ctx); err != nil {
		p.stop()
		return nil, err
	}
	return p, nil
}

func (p *proc) watch(rssCap int64) {
	tick := time.NewTicker(rssEvery)
	defer tick.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-tick.C:
		}
		rss, err := rssOf(p.cmd.Process.Pid)
		if err != nil {
			continue
		}
		if rss > p.peak.Load() {
			p.peak.Store(rss)
		}
		if rss > rssCap {
			p.capped.Store(true)
			p.cmd.Process.Kill()
			return
		}
	}
}

// waitReady returns once a client gets an answer.
func (p *proc) waitReady(ctx context.Context) error {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			return fmt.Errorf("daemon exited: %v", p.err)
		default:
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if daemon.Ready(p.home) {
			c, err := p.dial(ctx)
			if err == nil {
				c.Close()
				return nil
			}
		}
		time.Sleep(time.Millisecond)
	}
	return errors.New("daemon never answered")
}

func (p *proc) dial(ctx context.Context) (*api.Client, error) {
	return dial(ctx, p.home)
}

var clientNumber atomic.Int64

func dial(ctx context.Context, home string) (*api.Client, error) {
	id := strconv.FormatInt(clientNumber.Add(1), 10)
	hello := api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "benchscale", ID: id}}
	c, _, err := api.Dial(ctx, daemon.PathsFor(home).Socket, hello)
	return c, err
}

// stop asks the daemon to leave, and kills it if it won't.
func (p *proc) stop() {
	p.once.Do(func() {
		p.cmd.Process.Signal(os.Interrupt)
		select {
		case <-p.done:
		case <-time.After(30 * time.Second):
			p.cmd.Process.Kill()
			<-p.done
		}
	})
}

func (p *proc) rssMB() float64 {
	rss, err := rssOf(p.cmd.Process.Pid)
	if err != nil {
		return 0
	}
	return float64(rss) / (1 << 20)
}

func (p *proc) peakMB() float64 { return float64(p.peak.Load()) / (1 << 20) }

func (p *proc) fds() (int, error) { return fdsOf(p.cmd.Process.Pid) }

// sampleCall times fn repeatedly: at least low times, at most high, and no more
// than budget in all. It stops early on an error.
func sampleCall(ctx context.Context, low, high int, budget time.Duration, fn func(context.Context, int) error) ([]float64, error) {
	var samples []float64
	start := time.Now()
	for i := 0; i < high; i++ {
		if i >= low && time.Since(start) > budget {
			break
		}
		t0 := time.Now()
		if err := fn(ctx, i); err != nil {
			return samples, err
		}
		samples = append(samples, ms(time.Since(t0)))
	}
	return samples, nil
}
