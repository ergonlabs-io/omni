package record

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Presence is a session with recording off: a log and a lease, so that the session
// exists for anything that needs one to, and nothing about the agent's traffic. No
// prompts, no bodies and no model calls reach it, so a session the user didn't opt
// into recording holds what is known of it from outside: what ran, and where.
//
// A session nothing was added to is gone again after Close. It was only ever there
// to be reached, and keeping it would leave one on disk for every run.
type Presence struct {
	dir   string
	log   sessionlog.Log
	lease sessionlog.Lease
	start uint64 // the log's head as opened; anything past it came from elsewhere

	once sync.Once
	err  error
}

// NewPresence makes a session under baseDir, named as [New] names one. Of the
// options, only [WithLogHost] and [WithSessionMeta] mean anything here.
func NewPresence(baseDir, agentName string, opts ...Option) (*Presence, error) {
	if baseDir == "" {
		return nil, fmt.Errorf("record: baseDir must not be empty")
	}
	if agentName == "" {
		return nil, fmt.Errorf("record: agentName must not be empty")
	}
	r := &Recorder{now: time.Now}
	for _, opt := range opts {
		opt(r)
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return nil, fmt.Errorf("record: creating session base directory: %w", err)
	}
	id, log, lease, err := openSession(baseDir, sessionDirName(r.now(), agentName), agentName, r.fill, r.host)
	if err != nil {
		return nil, fmt.Errorf("record: creating session: %w", err)
	}
	return &Presence{dir: filepath.Join(baseDir, string(id)), log: log, lease: lease, start: log.Head()}, nil
}

// Dir returns the session's directory.
func (p *Presence) Dir() string { return p.dir }

// Close ends the session, within reason: it runs on the way out of the agent, so a
// hung disk can't hold it.
func (p *Presence) Close() error {
	p.once.Do(func() {
		done := make(chan error, 1)
		go func() { done <- p.finish() }()
		select {
		case p.err = <-done:
		case <-time.After(callTimeout):
			p.err = errors.New("record: session did not close in time")
		}
	})
	return p.err
}

func (p *Presence) finish() error {
	closed := p.log.Close()
	if closed != nil || p.log.Head() > p.start {
		return errors.Join(closed, p.lease.Release())
	}
	// Under the lease, so nothing can have started writing it. Releasing then has
	// no meta left to update, which is the one thing it can't do here.
	if err := sessionlog.RemoveSession(p.dir); err != nil {
		return errors.Join(err, p.lease.Release())
	}
	_ = p.lease.Release()
	return nil
}
