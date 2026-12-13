package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/projectlink"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// The daemon's side of the relays. It keeps a connection to each relay in relay.urls,
// one supervisor apiece, receives on all of them and sends on the first that is up.
//
// Nothing is lost on the way in: an envelope is opened, checked against the replay
// state, stored in the peer inbox, and only then acknowledged, so the relay sends
// anything not acknowledged again on the next connection, and the inbox and the
// replay state between them make sure it is stored once. Nothing a peer sent is
// logged: refusals are logged by relay id and size.

// Defaults for how a supervisor paces itself.
const (
	relayBackoffMin = time.Second
	relayBackoffMax = 5 * time.Minute
	// relayPingEvery keeps a quiet connection open; the relay's idle_timeout is two
	// minutes by default.
	relayPingEvery   = 30 * time.Second
	relayPingTimeout = 15 * time.Second
	// relaySendTimeout is how long one relay has to take an envelope before the next
	// is tried.
	relaySendTimeout = 15 * time.Second
	// relayAckRetry is how soon an acknowledgement the relay refused for its rate is
	// sent again.
	relayAckRetry = time.Second
	// relayFailingAfter is how many tries in a row fail before a relay reads as
	// failing rather than backing off.
	relayFailingAfter = 5
	// relayStableAfter is how long a connection must last for the backoff to start
	// again from the bottom. One a relay drops sooner counts as a failed try, so a
	// relay that takes the sign-in and hangs up isn't dialed every second.
	relayStableAfter = time.Minute
	// relayStallAfter is how long an envelope delivered and not stored may sit on a
	// connection. The relay sends what isn't acknowledged again only on the next
	// connection, and holds at most relayWindow in flight on each, so the daemon hangs
	// up and connects again, after the backoff, to have it sent again.
	relayStallAfter = 10 * time.Second
	// relayRecheck is how often envelopes waiting on this device's clock are opened
	// again, and how often a connection holding envelopes it couldn't store is
	// renewed so the relay sends them again.
	relayRecheck = 5 * time.Minute
	// relayPauseCheck is how often the pause switch is read, apart from at each envelope.
	relayPauseCheck = time.Second
	// relayWindow is the relay's delivery window: envelopes in flight on a connection.
	relayWindow = 32
	// relayDropLogEvery is how often a relay's drops are logged: the first of each
	// reason, then a count of the rest. Status counts every one.
	relayDropLogEvery = time.Minute
	// maxReasonBytes bounds a reason that came from a relay, in the log and in status.
	maxReasonBytes = 200
)

// errLinkClosed is a send after Close.
var errLinkClosed = errors.New("the daemon's relay connections are closed")

// PeerLinkOptions are what a PeerLink needs.
type PeerLinkOptions struct {
	Home   string
	URLs   []string
	Key    *identity.Key
	Device identity.DeviceID
	Peers  peerproto.Peers
	Log    *slog.Logger

	// RelayRootCAs trusts a test relay's CA. Nil uses the system roots.
	RelayRootCAs *x509.CertPool

	// What tests change.
	now          func() time.Time
	insecure     bool // allow ws:// to a loopback relay
	backoffMin   time.Duration
	backoffMax   time.Duration
	pingEvery    time.Duration
	sendTimeout  time.Duration
	stallAfter   time.Duration
	recheck      time.Duration                    // how often what waits on the clock is tried again
	pauseCheck   time.Duration                    // how often the pause switch is read, for the log and status
	allowEvery   time.Duration                    // how often the pins are read for an allow-list to publish
	noAllowList  bool                             // publish no allow-list: the relay passes anything on
	openHook     func(*peerproto.Delivered) error // runs first when an envelope has opened
	refusalsLost func(*relay.Client) uint64
	beforeCommit func(key string) error // runs before each commit, after the replay record
	afterStore   func(c *relay.Client)  // runs between storing and acknowledging
	// keyRefusalEvery is how often refused key changes are written to the pins.
	keyRefusalEvery time.Duration
	bundleEvery     time.Duration // how often the bundle is checked and sent: see peerbundle.go
	nackEvery       time.Duration // the least time between NACKs
	noBundles       bool          // send peers no bundles: for tests that count envelopes
	org             *org.Source   // where the org's policy is; nil is this device's
	orgEvery        time.Duration // how often a connected relay is asked for the org's policy
	orgFetched      func()        // test hook: runs after each ask for the org's policy, whatever came of it
	renewed         func()        // test hook: runs after a connection ended to be made again for no fault
	rechecked       func()        // test hook: runs when a recheck found only envelopes held for a pause, and went on
	pausedPass      func()        // test hook: runs when a pass of delivery stops at a pause
	pastStall       func()        // test hook: runs when an envelope has been held past stallAfter for a reason that doesn't stall
}

// PeerLink is the daemon's connections to its relays.
type PeerLink struct {
	opts   PeerLinkOptions
	links  []*relayLink
	inbox  *PeerInbox
	recv   *peerproto.Receiver
	sender *peerproto.Sender
	keys   *identity.Envelopes

	closers []func() error
	ctx     context.Context // ends at Close
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	inMu      sync.Mutex // one envelope in at a time, whichever relay it came from
	logs      dropLog    // for what isn't from a relay connection
	inboxFull atomic.Bool
	// Refused key changes counted and not yet written to the pins: see noteKeyChange.
	refusalMu      sync.Mutex
	refusals       map[identity.DeviceID]int64
	refusalWritten map[identity.DeviceID]time.Time
	// version is why the last envelope refused for its protocol version was, in
	// words: which omni to update.
	version atomic.Pointer[string]
	countMu sync.Mutex
	counts  api.PeerInboundStatus

	changeMu sync.Mutex
	changed  chan struct{} // closed and replaced when any link's state changes

	// The pause switch (omni peers pause) as this process last saw it. The store is
	// what decides; this is for the log, for status, and to wake what waits on it.
	pauseMu     sync.Mutex
	paused      bool
	pausedSince time.Time
	resumed     chan struct{} // closed and replaced when a pause is seen to end

	// Delivery of session messages from the inbox: see peermail.go.
	taker     atomic.Pointer[RemoteTaker]
	stored    chan struct{} // has a value when something was stored since delivery last looked
	deliverMu sync.Mutex    // one delivery pass at a time
	rates     peerRates     // the per-peer receive limit: see peerrate.go

	remote *remoteMux // remote control streams: see remotectl.go

	bundles *bundlePush // this device's bundle, sent to its peers: see peerbundle.go

	plinks *projectlink.Store // project links with paired devices: see projectlinks.go
}

// StartPeerLink opens what the protocol keeps under the home and starts a supervisor
// for each relay. Close stops them.
func StartPeerLink(opts PeerLinkOptions) (*PeerLink, error) {
	if len(opts.URLs) == 0 {
		return nil, errors.New("no relays")
	}
	if opts.Key == nil || opts.Peers == nil || opts.Device == "" {
		return nil, errors.New("a peer link needs a device key, a name and a peers store")
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.backoffMin <= 0 {
		opts.backoffMin = relayBackoffMin
	}
	if opts.backoffMax <= 0 {
		opts.backoffMax = relayBackoffMax
	}
	if opts.pingEvery <= 0 {
		opts.pingEvery = relayPingEvery
	}
	if opts.sendTimeout <= 0 {
		opts.sendTimeout = relaySendTimeout
	}
	if opts.stallAfter <= 0 {
		opts.stallAfter = relayStallAfter
	}
	if opts.recheck <= 0 {
		opts.recheck = relayRecheck
	}
	if opts.pauseCheck <= 0 {
		opts.pauseCheck = relayPauseCheck
	}
	if opts.allowEvery <= 0 {
		opts.allowEvery = relayAllowEvery
	}
	if opts.bundleEvery <= 0 {
		opts.bundleEvery = bundleRefreshEvery
	}
	if opts.nackEvery <= 0 {
		opts.nackEvery = bundleNackEvery
	}
	if opts.keyRefusalEvery <= 0 {
		opts.keyRefusalEvery = keyRefusalEvery
	}
	if opts.org == nil {
		src := org.System(opts.Home)
		opts.org = &src
	}
	if opts.orgEvery <= 0 {
		opts.orgEvery = orgPolicyEvery
	}
	if opts.refusalsLost == nil {
		opts.refusalsLost = (*relay.Client).RefusalsLost
	}
	p := &PeerLink{opts: opts, changed: make(chan struct{}), resumed: make(chan struct{}), stored: make(chan struct{}, 1), bundles: newBundlePush()}
	p.remote = newRemoteMux(p)
	p.plinks = projectlink.Open(opts.Home)
	p.plinks.SetClock(opts.now)
	p.plinks.SetPinCheck(p.linkPin)
	ok := false
	defer func() {
		if !ok {
			p.closeStores()
		}
	}()
	var err error
	if p.inbox, err = openPeerInbox(opts.Home, opts.now); err != nil {
		return nil, err
	}
	if r := p.inbox.recovered; r != (inboxRecovery{}) {
		opts.Log.Warn("peer inbox cleared of messages that wouldn't be delivered",
			"unusable", r.unusable, "expired", r.expired, "over_quota", r.overQuota)
	}
	keys, err := identity.OpenEnvelopes(opts.Home)
	if err != nil {
		return nil, err
	}
	rotations, err := identity.Rotations(opts.Home)
	if err != nil {
		return nil, err
	}
	past, err := peerproto.PastIdentities(rotations)
	if err != nil {
		return nil, err
	}
	replay, err := peerproto.OpenFileReplay(opts.Home)
	if err != nil {
		return nil, err
	}
	p.closers = append(p.closers, replay.Close)
	counter, err := peerproto.OpenFileCounter(opts.Home)
	if err != nil {
		return nil, err
	}
	p.closers = append(p.closers, counter.Close)
	if p.sender, err = peerproto.NewSender(opts.Key, opts.Device, counter); err != nil {
		return nil, err
	}
	p.sender.SetClock(opts.now)
	p.keys = keys
	p.recv = &peerproto.Receiver{
		Identity: opts.Key, Device: opts.Device, Past: past, Keys: keys,
		Peers: opts.Peers, State: replay, Now: opts.now,
		// The bundle says which session-message bodies this build reads, so a peer
		// sends what it can take.
		MessageVersions: inbox.RemoteVersions,
		// peerproto logs a refusal with its reason, and a reason can quote what the
		// sender wrote inside, such as its device name. receive logs ids and sizes.
		Log: slog.New(slog.DiscardHandler),
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.ctx, p.cancel = ctx, cancel
	for _, u := range opts.URLs {
		l := &relayLink{url: u, p: p, state: api.RelayConnecting, since: opts.now(), logs: dropLog{every: relayDropLogEvery}}
		p.links = append(p.links, l)
	}
	p.logs.every = relayDropLogEvery
	for _, l := range p.links {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			l.run(ctx)
		}()
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		t := time.NewTicker(opts.recheck)
		defer t.Stop()
		for {
			resumed := p.resumes()
			p.retryHeld()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-resumed: // what was kept to open later needn't wait out the tick
			}
		}
	}()
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.watchPause(ctx)
	}()
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		p.remote.watch(ctx)
	}()
	if !opts.noBundles {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			p.refreshBundles(ctx)
		}()
	}
	ok = true
	return p, nil
}

// Close stops every supervisor, hangs up on every relay and waits for them.
func (p *PeerLink) Close() error {
	p.remote.shutdown() // while the relays are up, so the other ends hear why
	p.cancel()
	p.wg.Wait()
	p.flushKeyRefusals()
	return p.closeStores()
}

func (p *PeerLink) closeStores() error {
	var errs []error
	for _, c := range p.closers {
		errs = append(errs, c())
	}
	p.closers = nil
	return errors.Join(errs...)
}

// Envelopes is the envelope key store the link opens with. Pruning goes through it,
// so a pruned key leaves this process's memory with its file.
func (p *PeerLink) Envelopes() *identity.Envelopes { return p.keys }

// Inbox is where messages from peers are kept.
func (p *PeerLink) Inbox() *PeerInbox { return p.inbox }

// Status is each relay's state, in relay.urls' order, and what has come in.
func (p *PeerLink) Status() ([]api.RelayStatus, *api.PeerInboundStatus) {
	out := make([]api.RelayStatus, 0, len(p.links))
	for _, l := range p.links {
		out = append(out, l.status())
	}
	// Under inMu, so the counts and what waits are read between envelopes: retryHeld
	// stores a held envelope and then removes it from those waiting, and a status read
	// in between would show a message both arrived and still waiting.
	p.inMu.Lock()
	p.countMu.Lock()
	in := p.counts
	in.Dropped, in.Held, in.Refused = maps.Clone(p.counts.Dropped), maps.Clone(p.counts.Held), maps.Clone(p.counts.Refused)
	p.countMu.Unlock()
	in.Waiting = p.inbox.heldCount()
	p.inMu.Unlock()
	in.Paused, in.PausedSince = p.pauseState()
	switch {
	case in.Paused:
		in.Problem = pausedProblem
	case p.version.Load() != nil:
		in.Problem = *p.version.Load()
	case in.Waiting > 0:
		in.Problem = "messages from paired devices are waiting because their send time is out of range by this device's clock; if the clock is wrong, set it right and they will arrive"
	case p.inboxFull.Load():
		in.Problem = "the peer inbox is full: messages wait at the relay until some are read and removed"
	}
	return out, &in
}

// Send seals payload to a peer and hands it to the first relay that takes it, trying
// each in relay.urls' order and waiting for one to come up when none will. It returns
// once a relay has accepted it, or ctx ends. The Sealed it returns is what to give
// Resend to try again: the same envelope, with the same relay id and message id, so
// a relay that already has it keeps one, and the peer stores it once.
func (p *PeerLink) Send(ctx context.Context, to peerproto.Recipient, m peerproto.Message) (peerproto.Sealed, error) {
	sealed, err := p.sender.Seal(to, m)
	if err != nil {
		return peerproto.Sealed{}, err
	}
	return sealed, p.Resend(ctx, sealed.Envelope)
}

// Resend hands a sealed envelope to the first relay that takes it, as Send does. A
// relay that refuses it for good, for its own limit or policy, is passed over; the
// send fails only once every relay has, or at once when the refusal is about the
// envelope itself, which any relay would make.
func (p *PeerLink) Resend(ctx context.Context, env peerproto.Envelope) error {
	var last error
	refused := make([]error, len(p.links)) // each relay's refusal for good, if it made one
	for {
		if p.ctx.Err() != nil {
			return errLinkClosed
		}
		wait := p.changes()
		for i, l := range p.links {
			c := l.client()
			if c == nil || refused[i] != nil {
				continue
			}
			sctx, cancel := context.WithTimeout(ctx, p.opts.sendTimeout)
			err := c.Send(sctx, env)
			cancel()
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return errors.Join(ctx.Err(), err)
			}
			var re *relay.RejectError
			isRefusal := errors.As(err, &re)
			last = fmt.Errorf("%s: %s", l.url, cleanReason(err.Error()))
			switch {
			case isRefusal && envelopeRefusal(re.Code):
				return last
			case isRefusal && relayRefusal(re.Code):
				refused[i] = last
			case errors.Is(err, context.DeadlineExceeded):
				// The relay took too long: hang up, and the supervisor dials again.
				c.Close()
			}
		}
		if !slices.Contains(refused, nil) {
			return fmt.Errorf("every relay refused the envelope: %w", errors.Join(refused...))
		}
		select {
		case <-ctx.Done():
			if last == nil {
				last = errors.New("no relay is connected")
			}
			return errors.Join(ctx.Err(), last)
		case <-p.ctx.Done():
			return errLinkClosed
		case <-wait:
		case <-time.After(p.opts.backoffMin):
		}
	}
}

// envelopeRefusal is a refusal about the envelope itself, which any relay would make.
func envelopeRefusal(c relay.Code) bool {
	return c == relay.CodeMalformed || c == relay.CodeExpired
}

// relayRefusal is a refusal for good from one relay, by its own limit or policy:
// another relay may take the envelope, and this one won't.
func relayRefusal(c relay.Code) bool {
	return c == relay.CodeTooLarge || c == relay.CodeDenied || c == relay.CodeConflict
}

// cleanReason makes a reason that may have come from a relay fit for a log line and
// for status: control and format characters (such as a right-to-left override)
// become spaces, and it's cut to maxReasonBytes.
func cleanReason(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	if len(s) <= maxReasonBytes {
		return s
	}
	cut := maxReasonBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func (p *PeerLink) changes() <-chan struct{} {
	p.changeMu.Lock()
	defer p.changeMu.Unlock()
	return p.changed
}

func (p *PeerLink) notify() {
	p.changeMu.Lock()
	close(p.changed)
	p.changed = make(chan struct{})
	p.changeMu.Unlock()
}

// receive takes one envelope from a relay, and says whether to acknowledge it: yes
// once it is stored, kept to open later, or refused for good; no when it couldn't be
// stored for now, with why, so the relay keeps it and sends it again.
//
// One whose send time is out of range by this device's clock comes from a paired
// device and is signed by it, so it is kept, as it came, in the inbox's small store
// of envelopes to open later, and acknowledged. The relay sends what isn't
// acknowledged oldest first, so leaving such envelopes there would fill its window
// on every connection, and nothing newer would get through.
//
// A device may have only so many kept. Past that, they are left at the relay when no
// other device is paired to be held up behind them, and dropped otherwise.
func (p *PeerLink) receive(l *relayLink, env []byte) (ack bool, held string) {
	p.inMu.Lock()
	defer p.inMu.Unlock()
	rid := relayIDOf(env)
	ack, why, err := p.take(&l.logs, env)
	if ack {
		return true, ""
	}
	if why == heldClock && rid != "?" {
		var from []byte
		if ce := (*peerproto.ClockError)(nil); errors.As(err, &ce) {
			from = ce.From[:]
		}
		if herr := p.inbox.hold(rid, from, env); herr == nil {
			p.countHeld(heldClock)
			l.logs.log(p.opts.Log, "peer envelope kept to open later", why, rid, len(env), cleanReason(err.Error()))
			return true, ""
		} else if errors.Is(herr, errPeerQuota) {
			if !p.onlyPeer(from) {
				why = heldOverQuota
			}
		} else if !errors.Is(herr, errHoldFull) {
			err = herr
			why = heldNotStored
		}
	}
	if why == heldOverQuota {
		// Dropped, not left at the relay: there it would take up the delivery window,
		// and keep every other device's messages behind it.
		p.count(dropOverQuota, false)
		l.logs.log(p.opts.Log, "peer envelope dropped", dropOverQuota, rid, len(env), "")
		return true, ""
	}
	if why == heldInboxFull {
		p.inboxFull.Store(true)
	}
	p.countHeld(why)
	l.logs.log(p.opts.Log, "peer envelope not stored", why, rid, len(env), cleanReason(err.Error()))
	return false, why
}

// onlyPeer reports whether from, an identity hash, is the one device paired here, so
// that what waits at the relay from it is in no other device's way.
func (p *PeerLink) onlyPeer(from []byte) bool {
	pins, ok := p.opts.Peers.(interface {
		LiveBesides([32]byte, time.Time) (bool, error)
	})
	if !ok || len(from) != 32 {
		return false
	}
	others, err := pins.LiveBesides([32]byte(from), p.opts.now())
	return err == nil && !others
}

// retryHeld opens again what receive kept to open later. What opens is stored, what
// is refused for good is dropped, and what is still out of range stays.
func (p *PeerLink) retryHeld() {
	p.inMu.Lock()
	defer p.inMu.Unlock()
	if paused, err := p.checkPause(); paused || err != nil {
		return // nothing is opened while paused; it is tried again at resume
	}
	names, err := p.inbox.heldNames()
	if err != nil {
		p.logs.log(p.opts.Log, "peer envelopes kept to open later can't be read", heldNotStored, "?", 0, cleanReason(err.Error()))
		return
	}
	for _, name := range names {
		env, err := p.inbox.readHeld(name)
		if err != nil {
			p.logs.log(p.opts.Log, "peer envelope kept to open later can't be read", heldNotStored, "?", 0, cleanReason(err.Error()))
			continue
		}
		ack, why, err := p.take(&p.logs, env)
		if !ack {
			if why != heldClock {
				p.logs.log(p.opts.Log, "peer envelope kept to open later not stored", why, relayIDOf(env), len(env), cleanReason(err.Error()))
			}
			continue
		}
		if err := p.inbox.unhold(name); err != nil {
			p.logs.log(p.opts.Log, "peer envelope kept to open later not removed", heldNotStored, relayIDOf(env), len(env), cleanReason(err.Error()))
		}
	}
}

func relayIDOf(env []byte) string {
	h, err := relay.ParseHeader(env)
	if err != nil {
		return "?"
	}
	return h.RelayID.String()
}

// take opens, checks and stores one envelope. ack is true once it is stored or
// refused for good; otherwise why says what it waits for, and err what went wrong.
// The caller holds inMu.
func (p *PeerLink) take(logs *dropLog, env []byte) (ack bool, why string, err error) {
	rid := relayIDOf(env)
	// First, before anything is opened: a paused daemon decrypts, stages, records and
	// acknowledges nothing. The envelope stays at the relay. If the switch can't be
	// read, that is the same, since it can't be said not to be on.
	if paused, perr := p.checkPause(); perr != nil {
		return false, heldNotStored, perr
	} else if paused {
		return false, heldPaused, errPaused
	}
	var st stageResult
	staged := false
	var live, bundle, vouch *peerproto.Delivered
	unread := false
	_, err = p.recv.OpenKeep(env, func(d *peerproto.Delivered) error {
		if p.opts.openHook != nil {
			if err := p.opts.openHook(d); err != nil {
				return err
			}
		}
		if d.Type == RemoteControlType {
			// Remote control is live: it goes to its stream once the replay state
			// has it, and is never stored.
			live = d
			return nil
		}
		if d.Type == peerproto.BundleType {
			// A peer's bundle is for the daemon: it goes to the pin once the replay
			// state has it, and is never stored.
			bundle = d
			return nil
		}
		if d.Type == peerproto.VouchType {
			// So is a vouch: it goes to the pins, to wait for this device's person.
			vouch = d
			return nil
		}
		if !storedTypes[d.Type] {
			// Nothing here would ever take it out of the inbox. The replay state records
			// it, so the relay doesn't send it again.
			unread = true
			return nil
		}
		var err error
		st, err = p.inbox.stage(d)
		staged = err == nil
		return err
	})
	if err == nil && live != nil {
		p.remote.deliver(live.FromIdentity, live.Body)
		return true, "", nil
	}
	if err == nil && bundle != nil {
		p.takeBundle(bundle)
		return true, "", nil
	}
	if err == nil && vouch != nil {
		p.takeVouch(vouch)
		p.count("", false)
		return true, "", nil
	}
	if err == nil && unread {
		p.count(dropUnknownType, false)
		logs.log(p.opts.Log, "peer envelope dropped", dropUnknownType, rid, len(env), "")
		return true, "", nil
	}
	if err == nil {
		if err := p.commit(st.key); err != nil {
			return false, heldNotStored, err
		}
		p.count("", st.committed)
		p.noteStored()
		return true, "", nil
	}
	p.noteKeyChange(err)
	if uk := (*peerproto.UnknownKeyError)(nil); errors.As(err, &uk) {
		p.noteUnknownKey(uk.RelayID)
	}
	if errors.Is(err, peerproto.ErrReplay) || errors.Is(err, peerproto.ErrDuplicate) {
		switch {
		case staged && st.committed:
			// Stored or taken already: a replay of it, or the relay sending it again.
			// It is acknowledged and goes no further, and that is logged by ids alone.
			p.count("", true)
			logs.log(p.opts.Log, "peer envelope already taken", "duplicate", rid, len(env), "")
			return true, "", nil
		case staged && st.staged:
			// An earlier try was recorded and staged and never committed: this is
			// that message, so it is committed now.
			if err := p.commit(st.key); err != nil {
				return false, heldNotStored, err
			}
			p.count("", false)
			p.noteStored()
			return true, "", nil
		}
	}
	if staged && st.created {
		if uerr := p.inbox.unstage(st.key); uerr != nil {
			// What is left staged would be committed if the envelope came again and
			// was recorded, so it isn't acknowledged as refused.
			return false, heldNotStored, fmt.Errorf("drop a refused message: %w", uerr)
		}
	}
	switch {
	case errors.Is(err, peerproto.ErrClock):
		// The send time is out of range by this device's clock. If the clock is what's
		// wrong, dropping it would lose every message until it was set right. (receive
		// keeps it, and past the sender's quota for those, see there.)
		return false, heldClock, err
	case errors.Is(err, errInboxFull):
		return false, heldInboxFull, err
	case errors.Is(err, errPeerQuota):
		// receive drops it; retryHeld keeps the one it holds until there is room.
		return false, heldOverQuota, err
	}
	reason := dropReason(err)
	if reason == "" {
		// Not the envelope's fault: a disk that failed. The relay keeps it.
		return false, heldNotStored, err
	}
	p.count(reason, false)
	if ve := (*peerproto.VersionError)(nil); errors.As(err, &ve) {
		msg := "a message from a paired device was refused: " + ve.Error()
		p.version.Store(&msg)
	}
	logs.log(p.opts.Log, "peer envelope dropped", reason, rid, len(env), "")
	return true, "", nil
}

// commit commits a staged message.
func (p *PeerLink) commit(key string) error {
	if p.opts.beforeCommit != nil {
		if err := p.opts.beforeCommit(key); err != nil {
			return err
		}
	}
	if err := p.inbox.commit(key); err != nil {
		return err
	}
	p.inboxFull.Store(false)
	return nil
}

// Why an envelope was left at the relay, for PeerInboundStatus.Held.
const (
	heldClock     = "clock"
	heldInboxFull = "inbox_full"
	heldNotStored = "not_stored"
	heldPaused    = "paused"
	// heldOverQuota is an envelope from a device with too much waiting here.
	heldOverQuota = "peer_quota"
)

// Drop reasons that are this daemon's own, for PeerInboundStatus.Dropped.
const (
	dropUnknownType = "unknown_type"
	dropOverQuota   = "over_quota"
)

// heldWords says what a held envelope is waiting for, for a relay's status.
func heldWords(why string) string {
	switch why {
	case heldClock:
		return "its send time is out of range by this device's clock; if the clock is wrong, set it right and it will arrive"
	case heldInboxFull:
		return "the peer inbox is full"
	case heldPaused:
		return "inbound peer traffic is paused; omni peers resume lets it in"
	}
	return "the peer inbox couldn't be written"
}

// count adds one envelope to the counts: dropped for reason, or else stored, or a
// duplicate of one stored.
func (p *PeerLink) count(reason string, duplicate bool) {
	p.countMu.Lock()
	defer p.countMu.Unlock()
	switch {
	case reason != "":
		if p.counts.Dropped == nil {
			p.counts.Dropped = map[string]int64{}
		}
		p.counts.Dropped[reason]++
	case duplicate:
		p.counts.Duplicates++
	default:
		p.counts.Stored++
	}
}

func (p *PeerLink) countHeld(why string) {
	p.countMu.Lock()
	defer p.countMu.Unlock()
	if p.counts.Held == nil {
		p.counts.Held = map[string]int64{}
	}
	p.counts.Held[why]++
}

// dropLog logs a relay's drops and holds at most once per relayDropLogEvery for each
// reason: the first, then, with the next after the interval, how many it left out.
type dropLog struct {
	mu    sync.Mutex
	every time.Duration
	last  map[string]time.Time
	quiet map[string]int
}

func (d *dropLog) log(l *slog.Logger, msg, why, rid string, size int, detail string) {
	d.mu.Lock()
	if d.last == nil {
		d.last, d.quiet = map[string]time.Time{}, map[string]int{}
	}
	key := msg + "\x00" + why
	if t, ok := d.last[key]; ok && time.Since(t) < d.every {
		d.quiet[key]++
		d.mu.Unlock()
		return
	}
	left := d.quiet[key]
	d.last[key], d.quiet[key] = time.Now(), 0
	d.mu.Unlock()
	attrs := []any{"why", why, "relay_id", rid, "bytes", size}
	if detail != "" {
		attrs = append(attrs, "reason", detail)
	}
	if left > 0 {
		attrs = append(attrs, "more_since_last_logged", left)
	}
	l.Warn(msg, attrs...)
}

// dropReason names a refusal that is the envelope's, for good: what to count it as.
// It is "" for anything else, such as a disk that failed.
func dropReason(err error) string {
	for _, r := range []struct {
		err  error
		name string
	}{
		{peerproto.ErrMalformed, "malformed"},
		{peerproto.ErrUnknownSuite, "malformed"},
		{relay.ErrMalformed, "malformed"},
		{peerproto.ErrNewerVersion, "newer_version"},
		{peerproto.ErrOldVersion, "old_version"},
		{peerproto.ErrTooLarge, "too_large"},
		{peerproto.ErrExpired, "expired"},
		{peerproto.ErrNotForMe, "not_for_me"},
		{peerproto.ErrUnknownKeyID, "unknown_key"},
		{peerproto.ErrDecrypt, "undecryptable"},
		{peerproto.ErrUnknownSender, "unknown_sender"},
		{peerproto.ErrRevoked, "revoked"},
		{peerproto.ErrGrantExpired, "grant_expired"},
		{peerproto.ErrKeyChanged, "key_changed"},
		{peerproto.ErrBadSignature, "bad_signature"},
		{peerproto.ErrMisaddressed, "misaddressed"},
		{peerproto.ErrClonedIdentity, "cloned"},
		{peerproto.ErrReplay, "replay"},
		{peerproto.ErrDuplicate, "replay"},
	} {
		if errors.Is(err, r.err) {
			return r.name
		}
	}
	return ""
}

// backoff is how long to wait before try n+1 after n failures in a row: doubling
// from min, capped at max, and from half to all of that at random, so devices a
// relay dropped at once don't all come back at once.
func backoff(n int, min, max time.Duration) time.Duration {
	d := min
	for i := 1; i < n && d < max; i++ {
		d *= 2
	}
	d = minDuration(d, max)
	half := d / 2
	return half + rand.N(d-half+1)
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// relayLink is the supervisor of one relay's connection.
type relayLink struct {
	url  string
	p    *PeerLink
	logs dropLog

	mu       sync.Mutex
	c        *relay.Client
	state    string
	since    time.Time
	next     time.Time
	reason   string
	failures int

	noAllowLists atomic.Bool // the relay is too old to take allow-lists: see peerallow.go
}

func (l *relayLink) client() *relay.Client {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.c
}

func (l *relayLink) status() api.RelayStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := api.RelayStatus{URL: l.url, State: l.state, Since: l.since.UTC().Format(time.RFC3339), Reason: l.reason, Failures: l.failures}
	if !l.next.IsZero() {
		s.NextTry = l.next.UTC().Format(time.RFC3339)
	}
	return s
}

func (l *relayLink) set(fn func()) {
	l.mu.Lock()
	fn()
	l.since = l.p.opts.now()
	l.mu.Unlock()
	l.p.notify()
}

func (l *relayLink) run(ctx context.Context) {
	opts := l.p.opts
	dial := relay.DialOptions{AllowInsecure: opts.insecure, Timeout: opts.sendTimeout}
	if opts.RelayRootCAs != nil {
		dial.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: opts.RelayRootCAs}
	}
	failed := 0 // tries in a row that failed, or connections that didn't last
	for ctx.Err() == nil {
		c, err := relay.Dial(ctx, l.url, opts.Key, dial)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			failed++
			if !l.wait(ctx, err, failed) {
				return
			}
			continue
		}
		watchAllow, err := l.startAllowList(ctx, c)
		if err != nil {
			c.Close()
			if ctx.Err() != nil {
				return
			}
			failed++
			if !l.wait(ctx, err, failed) {
				return
			}
			continue
		}
		var allowDone sync.WaitGroup
		if watchAllow != nil {
			allowDone.Go(watchAllow)
		}
		allowDone.Go(func() { l.watchOrgPolicy(ctx, c) })
		l.set(func() {
			l.c, l.state, l.next, l.reason, l.failures = c, api.RelayConnected, time.Time{}, "", 0
		})
		opts.Log.Info("relay connected", "relay", l.url)
		up := time.Now()
		err = l.serve(ctx, c)
		allowDone.Wait() // serve has hung up, which ends it
		l.set(func() { l.c = nil })
		if ctx.Err() != nil {
			return
		}
		opts.Log.Info("relay connection ended", "relay", l.url, "reason", cleanReason(err.Error()))
		var again *errReconnect
		if errors.As(err, &again) {
			l.set(func() { l.state, l.next, l.reason, l.failures = api.RelayConnecting, time.Time{}, "", 0 })
			failed = 0
			if opts.renewed != nil {
				opts.renewed()
			}
			continue
		}
		if time.Since(up) >= relayStableAfter {
			failed = 0
		}
		failed++
		if !l.wait(ctx, err, failed) {
			return
		}
	}
}

// wait records the failed'th failure in a row, and waits out the backoff before the
// next try. It reports false if ctx ended first.
func (l *relayLink) wait(ctx context.Context, err error, failed int) bool {
	opts := l.p.opts
	var re *relay.RejectError
	refused := errors.As(err, &re) && (re.Code == relay.CodeDenied || re.Code == relay.CodeUnauthorized)
	d := backoff(failed, opts.backoffMin, opts.backoffMax)
	l.set(func() {
		l.failures = failed
		l.next = opts.now().Add(d)
		l.reason = cleanReason(err.Error())
		l.state = api.RelayBackingOff
		if refused || failed >= relayFailingAfter {
			l.state = api.RelayFailing
		}
	})
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	}
	l.set(func() { l.state, l.next = api.RelayConnecting, time.Time{} })
	return true
}

// errStalled ends a connection that holds envelopes the daemon couldn't store, so
// that the relay sends them again on the next.
type errStalled struct {
	n   int
	why string
}

func (e *errStalled) Error() string {
	what := "an envelope"
	if e.n > 1 {
		what = fmt.Sprintf("%d envelopes", e.n)
	}
	return fmt.Sprintf("%s not stored (%s): connecting again so the relay sends them again", what, heldWords(e.why))
}

// heldAt is an envelope delivered and not stored: since when, and why.
type heldAt struct {
	since time.Time
	why   string
}

// errReconnect ends a connection to make it again at once, for no fault of the
// relay's: the backoff doesn't grow, and the next try is now.
type errReconnect struct{ why string }

func (e *errReconnect) Error() string { return "connecting again: " + e.why }

// errRefusalsLost ends a connection on which the relay refused acks the daemon
// didn't hear about, or more than it can keep track of.
var errRefusalsLost = errors.New("lost track of acknowledgements the relay refused: connecting again so it sends those envelopes again")

// ackRetries are acknowledgements the relay refused for its rate, to send again: each
// once, and no more than the relay can have in flight.
type ackRetries struct {
	ids  []relay.ID
	seen map[relay.ID]bool
}

// add keeps id to send again. It reports false when that would be more than the
// relay's window, which means the count has gone wrong.
func (a *ackRetries) add(id relay.ID) bool {
	if a.seen == nil {
		a.seen = map[relay.ID]bool{}
	}
	if a.seen[id] {
		return true
	}
	if len(a.ids) >= relayWindow {
		return false
	}
	a.seen[id] = true
	a.ids = append(a.ids, id)
	return true
}

// take empties the list.
func (a *ackRetries) take() []relay.ID {
	ids := a.ids
	a.ids, a.seen = nil, nil
	return ids
}

// serve takes what one connection delivers until it ends, and pings it while it's
// quiet. It returns why it ended.
func (l *relayLink) serve(ctx context.Context, c *relay.Client) error {
	opts := l.p.opts
	var pinger sync.WaitGroup
	// Hang up first: the pinger stops when the connection ends.
	defer func() {
		c.Close()
		pinger.Wait()
	}()
	pinger.Add(1)
	go func() {
		defer pinger.Done()
		t := time.NewTicker(opts.pingEvery)
		defer t.Stop()
		for {
			select {
			case <-c.Done():
				return
			case <-ctx.Done():
				return
			case <-t.C:
				pctx, cancel := context.WithTimeout(ctx, relayPingTimeout)
				err := c.Ping(pctx)
				cancel()
				if err != nil {
					c.Close()
					return
				}
			}
		}
	}()
	var reack ackRetries
	// Envelopes delivered on this connection and not stored. The relay won't send them
	// again on this connection. One held for a failure that may pass, a disk say, ends
	// the connection after stallAfter, as a failed try. One held because the inbox is
	// full ends it once the inbox has room, and one held for a pause ends it once the
	// pause does. Any other held renews it every recheck: a
	// connection made again for no fault isn't a failure.
	held := map[relay.ID]heldAt{}
	var room <-chan struct{}    // closed once the inbox has room, while something waits on it
	var resumed <-chan struct{} // closed once a pause ends, while something is held for it
	tick := max(min(relayAckRetry, opts.stallAfter/4), time.Millisecond)
	retry := time.NewTicker(tick)
	defer retry.Stop()
	recheck := time.NewTicker(opts.recheck)
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.Done():
			return c.Err()
		case <-room:
			return &errReconnect{why: "the peer inbox has room again"}
		case <-recheck.C:
			// Envelopes held for the pause wait for it to end, which has its own case.
			for _, h := range held {
				if h.why != heldPaused || !l.p.isPaused() {
					return &errReconnect{why: "to have the envelopes it couldn't store sent again"}
				}
			}
			if len(held) > 0 && opts.rechecked != nil {
				opts.rechecked()
			}
		case <-resumed:
			return &errReconnect{why: "peer traffic was resumed"}
		case env := <-c.Deliveries():
			h, herr := relay.ParseHeader(env)
			freed := l.p.inbox.Freed()
			resume := l.p.resumes() // before receive reads the switch, so an end isn't missed
			ok, why := l.p.receive(l, env)
			if !ok {
				if herr == nil {
					if _, already := held[h.RelayID]; !already {
						held[h.RelayID] = heldAt{time.Now(), why}
					}
				}
				if why == heldInboxFull && room == nil {
					room = freed
				}
				if why == heldPaused && resumed == nil {
					resumed = resume
				}
				continue
			}
			if herr != nil {
				continue // the relay routed it, so this doesn't happen; it goes when it expires
			}
			delete(held, h.RelayID)
			if opts.afterStore != nil {
				opts.afterStore(c)
			}
			if err := c.Ack(h.RelayID); err != nil {
				return err
			}
		case re := <-c.Refusals():
			if re.Code == relay.CodeRateLimited && !re.ID.IsZero() && !reack.add(re.ID) {
				return errRefusalsLost
			}
		case <-retry.C:
			if opts.refusalsLost(c) > 0 {
				return errRefusalsLost
			}
			for _, id := range reack.take() {
				if err := c.Ack(id); err != nil {
					return err
				}
			}
			for _, h := range held {
				if time.Since(h.since) < opts.stallAfter {
					continue
				}
				if h.why == heldNotStored {
					return &errStalled{n: len(held), why: h.why}
				}
				if opts.pastStall != nil {
					opts.pastStall()
				}
			}
		}
	}
}
