package daemon

import (
	"context"
	"errors"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
)

var _ api.DocumentPasswords = (*Native)(nil)

// passwordsOf is a session's PDF passwords, made on first use. They live in the
// daemon's memory and nowhere else, and go when it does.
func (n *Native) passwordsOf(id event.SessionID) *docs.Passwords {
	n.passwordsMu.Lock()
	defer n.passwordsMu.Unlock()
	if n.passwords == nil {
		n.passwords = map[event.SessionID]*docs.Passwords{}
	}
	p, ok := n.passwords[id]
	if !ok {
		p = docs.NewPasswords()
		n.passwords[id] = p
	}
	return p
}

// DocumentPassword implements api.DocumentPasswords: a person's password for a PDF
// the session asked one for, tried in the worker and kept for the session if it
// opens it. A wrong one is a DocumentPasswordError, to show and try again.
func (n *Native) DocumentPassword(ctx context.Context, meta event.SessionMeta, hash, password string) error {
	n.passwordsMu.Lock()
	p := n.passwords[meta.ID]
	n.passwordsMu.Unlock()
	if _, ok := p.Asked(hash); !ok {
		return api.ErrNoPasswordAsked
	}
	err := p.Give(ctx, hash, password)
	var e *docs.Error
	if errors.As(err, &e) {
		return &api.DocumentPasswordError{Sentence: e.Sentence, Wrong: e.Kind == docs.WrongPassword}
	}
	return err
}

// DocumentAsks implements api.DocumentPasswords: the PDFs a session is waiting on a
// person's password for.
func (n *Native) DocumentAsks(meta event.SessionMeta) []event.DocumentAsk {
	n.passwordsMu.Lock()
	p := n.passwords[meta.ID]
	n.passwordsMu.Unlock()
	var out []event.DocumentAsk
	for _, a := range p.Asks() {
		out = append(out, event.DocumentAsk{Path: a.Path, Hash: a.Hash, Wrong: a.Wrong})
	}
	return out
}
