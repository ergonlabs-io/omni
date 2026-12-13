package daemon

import (
	"context"
	"crypto/x509"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// pruneEvery is how often the daemon deletes envelope keys past their keeping, and
// staged inbox messages nothing can commit any more.
const pruneEvery = time.Hour

// startRelays starts the daemon's PeerLink if omni.conf lists relays. With none, or
// with a [relay] table that has an error, it starts nothing and returns nil. A change
// to relay.urls takes effect when the daemon starts again.
func startRelays(home string, key *identity.Key, logger *log.Logger, roots *x509.CertPool) *PeerLink {
	eff, err := config.LoadFrom(home, NativeAgent, config.AgentDefaults{})
	if err != nil {
		logger.Printf("relays: reading omni.conf: %v; connecting to none", err)
		return nil
	}
	urls := eff.Relay.URLs
	if len(urls) == 0 {
		return nil
	}
	device, ok, err := identity.DeviceName(home)
	if err != nil {
		logger.Printf("relays: %v; connecting to none", err)
		return nil
	}
	if !ok {
		device = identity.DefaultDeviceName()
	}
	peers, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		logger.Printf("relays: open the paired devices: %v; connecting to none", err)
		return nil
	}
	link, err := StartPeerLink(PeerLinkOptions{
		Home: home, URLs: urls, Key: key, Device: identity.DeviceID(device), Peers: peers,
		Log:          slog.New(slog.NewTextHandler(logger.Writer(), nil)),
		RelayRootCAs: roots,
	})
	if err != nil {
		logger.Printf("relays: %v; connecting to none", err)
		return nil
	}
	logger.Printf("relays: connecting to %d", len(urls))
	return link
}

// prunePeerKeys runs the protocol's housekeeping at start and every pruneEvery until
// ctx ends: it deletes envelope keys nothing sealed to can still be in flight, which
// is the forward secrecy, and the inbox's stale staged messages and tombstones. link
// is the running PeerLink, or nil with none: pruning goes through its key store and
// inbox, so a pruned key leaves the memory of what opens envelopes with it. It
// returns a function that waits for it to stop.
func prunePeerKeys(ctx context.Context, home string, link *PeerLink, now func() time.Time, every time.Duration, logf func(string, ...any)) (wait func()) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			prunePeerKeysOnce(home, link, now(), logf)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return wg.Wait
}

// prunePeerKeysOnce prunes what is there, through link's stores if it isn't nil. A
// home with no envelope keys or no inbox has nothing made for it.
func prunePeerKeysOnce(home string, link *PeerLink, now time.Time, logf func(string, ...any)) {
	var keys *identity.Envelopes
	var inbox *PeerInbox
	if link != nil {
		keys, inbox = link.Envelopes(), link.Inbox()
	}
	if keys != nil || dirExists(filepath.Join(identity.KeyDir(home), "envelope")) {
		var err error
		if keys == nil {
			keys, err = identity.OpenEnvelopes(home)
		}
		if err == nil {
			var gone []identity.KeyID
			gone, err = keys.Prune(now)
			for _, id := range gone {
				logf("envelope key %s deleted: nothing sealed to it can still arrive", id)
			}
		}
		if err != nil {
			logf("pruning envelope keys: %v", err)
		}
	}
	if inbox != nil || dirExists(filepath.Join(identity.KeyDir(home), inboxDirName)) {
		var err error
		if inbox == nil {
			inbox, err = openPeerInbox(home, time.Now)
		}
		if err == nil && link != nil {
			link.deliverMu.Lock() // not while a pass has one in hand
			link.expireMail(now)
			link.deliverMu.Unlock()
		} else if err == nil {
			var n int
			if n, err = inbox.expire(now); n > 0 {
				logf("%d peer messages expired before they were delivered", n)
			}
		}
		if err == nil {
			err = inbox.sweep(now)
		}
		if err != nil {
			logf("sweeping the peer inbox: %v", err)
		}
	}
}

func dirExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}
