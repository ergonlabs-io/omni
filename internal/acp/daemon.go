package acp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Backend keeps the adapter an ordinary client and makes tests independent of
// homes, secrets, model processes and a running daemon.
type Backend interface {
	Call(context.Context, string, any, any) error
	Subscribe(context.Context, event.SessionID, uint64) (Stream, error)
}
type Stream interface {
	Snapshot() api.SubscribeResult
	Next(context.Context) (event.Entry, error)
	Close()
}

// Daemon uses separate connections for subscriptions so notifications cannot be
// stolen by another session. Hello's identity stays fixed across retries.
type Daemon struct {
	Socket string
	Hello  api.HelloParams
}

func (d *Daemon) dial(ctx context.Context) (*api.Client, error) {
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		c, _, err := api.Dial(wait, d.Socket, d.Hello)
		var refused *api.Error
		if err == nil || errors.As(err, &refused) {
			return c, err
		}
		select {
		case <-wait.Done():
			return nil, fmt.Errorf("cannot reach daemon: %w", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
func (d *Daemon) Call(ctx context.Context, method string, p, out any) error {
	for attempt := 0; ; attempt++ {
		c, err := d.dial(ctx)
		if err != nil {
			return err
		}
		err = c.Call(ctx, method, p, out)
		c.Close()
		var refused *api.Error
		if err == nil || errors.As(err, &refused) || ctx.Err() != nil || attempt == 1 {
			return err
		}
	}
}
func (d *Daemon) Subscribe(ctx context.Context, id event.SessionID, from uint64) (Stream, error) {
	c, err := d.dial(ctx)
	if err != nil {
		return nil, err
	}
	s := &daemonStream{c: c}
	if err = c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: id, From: &from}, &s.snap); err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

type daemonStream struct {
	c    *api.Client
	snap api.SubscribeResult
}

func (s *daemonStream) Snapshot() api.SubscribeResult { return s.snap }
func (s *daemonStream) Close()                        { s.c.Close() }
func (s *daemonStream) Next(ctx context.Context) (event.Entry, error) {
	for {
		select {
		case <-ctx.Done():
			return event.Entry{}, ctx.Err()
		case n, ok := <-s.c.Notifications():
			if !ok {
				return event.Entry{}, errors.New("daemon connection closed")
			}
			switch n.Method {
			case api.NotifyEntry:
				p, err := params[api.EntryParams](n.Params)
				if err != nil {
					return event.Entry{}, err
				}
				if p.SubscriptionID == s.snap.SubscriptionID {
					return p.Entry, nil
				}
			case api.NotifyGap:
				return event.Entry{}, errors.New("daemon subscription gap")
			}
		}
	}
}
