package daemon

import (
	"context"
	"crypto/ed25519"
	"errors"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/relay"
)

// The daemon's allow-list at each relay (D34, C3-15). Each relay queues envelopes
// for this device only from the devices its signed list names, so a stranger's key
// can't fill this device's queue. The list is every paired device whose pin is live:
// not revoked, not replaced by a newer key and not run out. It is published as soon
// as a connection is up, and again whenever that set changes: a pairing, a revoke,
// a renew or a grant that runs out, all read from the peers file the CLI writes.
//
// A device that has just paired may send before the list naming it is published.
// The relay refuses that as not listed, and the sender's Resend tries again rather
// than give that relay up, so it goes once the list is there.

// relayAllowEvery is how often the pinned set is read for a change to publish.
const relayAllowEvery = 2 * time.Second

// liveLister is a peers store that can list its live pins' keys.
// *peerproto.PinnedPeers is one; with a store that isn't, no list is published.
type liveLister interface {
	LiveIdentities(now time.Time) ([]ed25519.PublicKey, error)
}

// allowedSenders are the relay ids of the paired devices whose pins are live now,
// ascending. ok is false when the peers store can't list them.
func (p *PeerLink) allowedSenders() (ids []relay.ID, ok bool, err error) {
	ls, ok := p.opts.Peers.(liveLister)
	if !ok {
		return nil, false, nil
	}
	keys, err := ls.LiveIdentities(p.opts.now())
	if err != nil {
		return nil, true, err
	}
	for _, k := range keys {
		ids = append(ids, relay.DeviceID(k))
	}
	slices.SortFunc(ids, compareIDs)
	return slices.Compact(ids), true, nil
}

func compareIDs(a, b relay.ID) int {
	for i := range a {
		switch {
		case a[i] < b[i]:
			return -1
		case a[i] > b[i]:
			return 1
		}
	}
	return 0
}

// errNoAllowLists is a relay that hung up on an allow-list: one older than them.
var errNoAllowLists = errors.New("the relay doesn't take allow-lists: it is older than this omni, and queues for this device from anyone")

// publishAllowList publishes this device's list on c, and returns what it named.
func (l *relayLink) publishAllowList(ctx context.Context, c *relay.Client) ([]relay.ID, error) {
	p := l.p
	ids, ok, err := p.allowedSenders()
	if err != nil || !ok {
		return nil, err
	}
	list, err := relay.SignAllowList(p.opts.Key, l.url, ids, p.opts.now())
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, p.opts.sendTimeout)
	defer cancel()
	err = c.PublishAllowList(pctx, list)
	var re *relay.RejectError
	if errors.As(err, &re) && re.Code == relay.CodeMalformed && c.Err() != nil {
		// An old relay answers a message it doesn't know with an error and hangs up.
		return nil, errNoAllowLists
	}
	if err != nil {
		return nil, err
	}
	p.opts.Log.Info("allow-list published", "relay", l.url, "senders", len(ids))
	return ids, nil
}

// keepAllowList publishes the list on c, and returns what publishes it again each
// time the set changes, until c or ctx ends. A list the relay refused, such as for
// being at max_allow_lists, is tried again at each tick: the connection stays, so
// what is queued here still comes. It fails only for a relay that doesn't take lists
// or a connection that has ended.
func (l *relayLink) keepAllowList(ctx context.Context, c *relay.Client) (watch func(), err error) {
	last, err := l.publishAllowList(ctx, c)
	if err != nil && (errors.Is(err, errNoAllowLists) || c.Err() != nil || ctx.Err() != nil) {
		return nil, err
	}
	published := err == nil
	if !published {
		l.p.opts.Log.Warn("allow-list not published: trying again", "relay", l.url, "reason", cleanReason(err.Error()))
	}
	return func() {
		t := time.NewTicker(l.p.opts.allowEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.Done():
				return
			case <-t.C:
			}
			ids, ok, err := l.p.allowedSenders()
			if err != nil || !ok || (published && slices.Equal(ids, last)) {
				continue
			}
			got, err := l.publishAllowList(ctx, c)
			if err != nil {
				published = false
				l.p.opts.Log.Warn("allow-list not published: trying again", "relay", l.url, "reason", cleanReason(err.Error()))
				continue
			}
			last, published = got, true
		}
	}, nil
}

// startAllowList publishes the list on a new connection, and returns what keeps it
// current, to run while the connection lasts; nil for a relay that doesn't take
// them. An error (that, or the connection ending) ends the connection as a failed
// try; for a relay that doesn't take them, the next connection goes without.
func (l *relayLink) startAllowList(ctx context.Context, c *relay.Client) (watch func(), err error) {
	if l.noAllowLists.Load() || l.p.opts.noAllowList {
		return nil, nil
	}
	watch, err = l.keepAllowList(ctx, c)
	if errors.Is(err, errNoAllowLists) {
		l.noAllowLists.Store(true)
		l.p.opts.Log.Warn("relay doesn't take allow-lists", "relay", l.url, "reason", err.Error())
	}
	return watch, err
}
