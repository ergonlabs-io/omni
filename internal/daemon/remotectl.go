package daemon

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// Remote control as the peer link carries it. remotewire.go has the wire.
//
// Dialing (this device's person drives a session on another): remote.connect asks
// Dial for a stream to a paired device by this device's name for it. Dial sends an
// open and waits for the other daemon to accept it or refuse it.
//
// Serving (a person on a paired device drives one here): an open is authorized
// before anything of what comes after it is read, in this order:
//
//  1. inbound traffic isn't paused (take has checked this already: nothing is
//     opened while it is);
//  2. the key that signed it is pinned, its pin is live and has a name, read now;
//  3. the pin lists something a remote client can hold (api.RemoteGrants).
//
// Then the API serves the stream as a connection holding those grants and no more.
// A refusal is logged by this device's name for the sender, the stream id and a
// code, and the sender is told the code.
//
// Either way, a stream is cut off the moment its peer's pin stops allowing it: a
// pause, a revoke, a grant run out, or (serving) a change to what the pin lists. That
// is checked at every part in and out, at every call the API serves, and every
// pauseCheck in between, and the other daemon is told why.
//
// Parts are never stored: a part is opened and checked like any envelope, its
// replay state recorded, and then handed to its stream in memory and acknowledged.
// One for a stream that has gone is dropped. Nothing that travels on a stream is
// logged.

const (
	// remoteSendWait bounds how long one part may take to reach a relay before the
	// stream is given up.
	remoteSendWait = 30 * time.Second
	// remoteCloseWait bounds telling the other daemon a stream has ended.
	remoteCloseWait = 5 * time.Second
	// remoteGapWait is how long a part may be missing, with later ones come, before
	// the stream is given up as lost.
	remoteGapWait = 30 * time.Second
	// remoteEarlyMax is how many parts may come ahead of one that is missing.
	remoteEarlyMax = 64
	// remoteInFrames is how many whole frames wait for the API, or for the client
	// a stream is piped to. Past it the stream is too far behind and is cut.
	remoteInFrames = 1024
	// remoteOutFrames is how many frames wait to be sent.
	remoteOutFrames = 64
	// remotePerPeer bounds the streams one paired device can have open here.
	remotePerPeer = 8
)

// remoteDialWait bounds how long Dial waits for the other device to answer. A test
// shortens it.
var remoteDialWait = 25 * time.Second

// Why a stream ended or was refused, as codes both daemons and the logs use.
const (
	remoteWhyPaused        = "paused"
	remoteWhyRevoked       = "revoked"
	remoteWhyGrantsChanged = "grants_changed"
	remoteWhyNoGrant       = "no_grant"
	remoteWhyNotPaired     = "not_paired"
	remoteWhyUnavailable   = "unavailable"
	remoteWhyTooMany       = "too_many"
	remoteWhyLost          = "lost"
	remoteWhyTooSlow       = "too_slow"
	remoteWhyMalformed     = "malformed"
	remoteWhySendFailed    = "send_failed"
	remoteWhyLeft          = "left"
	remoteWhyClosed        = "closed"
	remoteWhyUnreadable    = "unreadable"
)

// RemoteServer serves remote clients: *api.Server.
type RemoteServer interface {
	ServeRemote(t api.FrameConn, rc api.RemoteClient)
}

// streamKey is a stream by the identity key of the device at its other end and its
// id, so no device can reach another's stream.
type streamKey struct {
	peer [32]byte
	id   streamID
}

// remoteMux is a PeerLink's remote control streams.
type remoteMux struct {
	p      *PeerLink
	server atomic.Pointer[RemoteServer]

	mu      sync.Mutex
	streams map[streamKey]*rstream
	closed  bool
	wg      sync.WaitGroup // send loops, the API serving streams, refusals being sent
}

func newRemoteMux(p *PeerLink) *remoteMux {
	return &remoteMux{p: p, streams: map[streamKey]*rstream{}}
}

// StartRemoteControl serves remote control streams from paired devices through
// srv. Until it is called, an open is refused as unavailable. It runs once.
func (p *PeerLink) StartRemoteControl(srv RemoteServer) {
	if srv != nil {
		p.remote.server.CompareAndSwap(nil, &srv)
	}
}

// rstream is one stream, dialed from here or served here.
type rstream struct {
	m      *remoteMux
	key    streamKey
	served bool
	name   string // this device's name for the peer, when it opened
	fp     string // the peer's pinned key's fingerprint
	to     peerproto.Recipient
	grants []string // serving: what the pin allowed when it opened
	own    bool     // serving: whether the pin was marked the person's own when it opened

	inMu   sync.Mutex
	next   uint64 // the next seq expected from the other side
	early  map[uint64]remotePart
	gap    *time.Timer
	reader frameReader
	in     chan []byte

	out    chan []byte
	outSeq uint64 // the send loop's alone, once it runs

	accepted chan struct{} // dialing: closed when the other daemon accepts
	refused  string        // dialing: its code, if it refused instead

	done   chan struct{}
	once   sync.Once
	reason string // why it ended, once done is closed
	tell   bool   // whether the other daemon is to be told
	ctx    context.Context
	cancel context.CancelFunc
}

func (m *remoteMux) newStream(key streamKey, served bool, name, fp string, to peerproto.Recipient, grants []string) *rstream {
	ctx, cancel := context.WithCancel(m.p.ctx)
	return &rstream{
		m: m, key: key, served: served, name: name, fp: fp, to: to, grants: grants,
		early: map[uint64]remotePart{}, in: make(chan []byte, remoteInFrames), out: make(chan []byte, remoteOutFrames),
		accepted: make(chan struct{}), done: make(chan struct{}), ctx: ctx, cancel: cancel,
	}
}

// add registers s, unless the link is closing or the peer has too many.
func (m *remoteMux) add(s *rstream) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return remoteWhyUnavailable
	}
	if s.served {
		n := 0
		for k, other := range m.streams {
			if k.peer == s.key.peer && other.served {
				n++
			}
		}
		if n >= remotePerPeer {
			return remoteWhyTooMany
		}
	}
	m.streams[s.key] = s
	return ""
}

func (m *remoteMux) remove(s *rstream) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.streams[s.key] == s {
		delete(m.streams, s.key)
	}
}

func (m *remoteMux) all() []*rstream {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*rstream, 0, len(m.streams))
	for _, s := range m.streams {
		out = append(out, s)
	}
	return out
}

// check reads the switch and the peer's pin now, and says why s may not go on, or
// "" if it may.
func (m *remoteMux) check(s *rstream) string {
	if paused, err := m.p.checkPause(); err != nil {
		return remoteWhyUnreadable
	} else if paused {
		return remoteWhyPaused
	}
	peer, found, err := m.p.opts.Peers.Lookup(s.key.peer)
	switch {
	case err != nil:
		return remoteWhyUnreadable
	case !found || !peer.Live(m.p.opts.now()) || peer.Name == "":
		return remoteWhyRevoked
	case s.served && (!slices.Equal(api.RemoteGrants(peer.Remote), s.grants) || peer.Own != s.own):
		return remoteWhyGrantsChanged
	}
	return ""
}

// cut ends every stream that may no longer go on, telling the other daemons why.
func (m *remoteMux) cut() {
	for _, s := range m.all() {
		if why := m.check(s); why != "" {
			s.end(why, true)
		}
	}
}

// cutAll ends every stream for why.
func (m *remoteMux) cutAll(why string) {
	for _, s := range m.all() {
		s.end(why, true)
	}
}

// watch cuts streams off between parts: a pause, revoke or change of grants when
// nothing is moving still ends them within pauseCheck.
func (m *remoteMux) watch(ctx context.Context) {
	t := time.NewTicker(m.p.opts.pauseCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.cut()
		}
	}
}

// shutdown ends every stream, telling the other daemons, and waits for what serves
// and sends them. Nothing opens after it.
func (m *remoteMux) shutdown() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cutAll(remoteWhyClosed)
	m.wg.Wait()
}

// end ends s for why, once. tell says to let the other daemon know.
func (s *rstream) end(why string, tell bool) {
	s.once.Do(func() {
		s.reason, s.tell = why, tell
		close(s.done)
		s.cancel()
		s.m.remove(s)
		s.m.p.opts.Log.Info("remote control ended", "peer", s.name, "stream", s.key.id.String(), "served", s.served, "why", why)
	})
}

func (s *rstream) isDone() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// deliver takes a part that has been opened and checked, from the device with
// identity key from. The caller holds the link's inMu, so nothing here waits on a
// relay or on a reader.
func (m *remoteMux) deliver(from ed25519.PublicKey, body []byte) {
	part, err := parseRemotePart(body)
	if err != nil {
		m.p.logs.log(m.p.opts.Log, "remote control part dropped", remoteWhyMalformed, "?", len(body), "")
		return
	}
	key := streamKey{peer: identity.IdentityHash(from), id: part.stream}
	m.mu.Lock()
	s := m.streams[key]
	m.mu.Unlock()
	if s == nil {
		if part.op == remoteOpen {
			m.open(from, key, part)
		}
		return // a part for a stream that has gone
	}
	if why := m.check(s); why != "" {
		s.end(why, true)
		return
	}
	s.take(part)
}

// open authorizes a stream a paired device asked for, and serves it or refuses it.
func (m *remoteMux) open(from ed25519.PublicKey, key streamKey, part remotePart) {
	if part.seq != 0 {
		return
	}
	fp := identity.Fingerprint(from)
	refuse := func(name, why string) {
		who := name
		if who == "" {
			who = fp
		}
		m.p.opts.Log.Warn("remote control refused", "peer", who, "stream", key.id.String(), "why", why)
		to, ok := m.recipientByKey(key.peer)
		if !ok {
			return // nothing to seal a refusal to
		}
		m.sendAlone(to, remotePart{op: remoteRefuse, stream: key.id, seq: 0, data: []byte(why)})
	}
	if paused, err := m.p.checkPause(); err != nil || paused {
		refuse("", remoteWhyPaused)
		return
	}
	peer, found, err := m.p.opts.Peers.Lookup(key.peer)
	if err != nil {
		refuse("", remoteWhyUnreadable)
		return
	}
	if !found || !peer.Live(m.p.opts.now()) || peer.Name == "" {
		refuse("", remoteWhyNotPaired)
		return
	}
	grants := api.RemoteGrants(peer.Remote)
	if len(grants) == 0 {
		refuse(peer.Name, remoteWhyNoGrant)
		return
	}
	srv := m.server.Load()
	if srv == nil {
		refuse(peer.Name, remoteWhyUnavailable)
		return
	}
	to, ok := recipientOf(peer, m.p.opts.now())
	if !ok {
		m.p.opts.Log.Warn("remote control refused", "peer", peer.Name, "stream", key.id.String(), "why", "no_bundle")
		return
	}
	s := m.newStream(key, true, peer.Name, fp, to, grants)
	s.own = peer.Own
	s.next = 1
	if why := m.add(s); why != "" {
		s.cancel()
		refuse(peer.Name, why)
		return
	}
	m.p.opts.Log.Info("remote control opened", "peer", peer.Name, "stream", key.id.String(), "grants", grants)
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if err := s.sendPart(s.ctx, remoteAccept, nil); err != nil {
			s.end(remoteWhySendFailed, false)
			return
		}
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			s.sendLoop()
		}()
		rc := api.RemoteClient{Peer: peer.Name, Key: fp, PriorKeys: slices.Clone(peer.PriorKeys), Own: peer.Own, Grants: grants, Check: func(grant string) error {
			if why := m.check(s); why != "" {
				s.end(why, true)
				return fmt.Errorf("this device no longer lets yours in (%s)", why)
			}
			if !slices.Contains(s.grants, grant) {
				return fmt.Errorf("this needs the %s grant", grant)
			}
			return nil
		}}
		(*srv).ServeRemote(servedConn{s}, rc)
		s.end(remoteWhyClosed, true)
	}()
}

// take applies the other side's parts in order, holding back one that comes early.
func (s *rstream) take(part remotePart) {
	s.inMu.Lock()
	defer s.inMu.Unlock()
	if s.isDone() || part.seq < s.next {
		return // ended, or a part had already
	}
	if part.seq > s.next {
		if _, had := s.early[part.seq]; !had && len(s.early) >= remoteEarlyMax {
			s.end(remoteWhyLost, true)
			return
		}
		s.early[part.seq] = part
		if s.gap == nil {
			s.gap = time.AfterFunc(remoteGapWait, func() { s.end(remoteWhyLost, true) })
		}
		return
	}
	for {
		if why, tell := s.apply(part); why != "" {
			s.end(why, tell)
			return
		}
		s.next++
		var ok bool
		if part, ok = s.early[s.next]; !ok {
			break
		}
		delete(s.early, s.next)
	}
	if len(s.early) == 0 && s.gap != nil {
		s.gap.Stop()
		s.gap = nil
	}
}

// apply applies one part, in its turn, and says why the stream ends with it, if it
// does, and whether to tell the other daemon. The caller holds inMu.
func (s *rstream) apply(part remotePart) (why string, tell bool) {
	switch {
	case part.op == remoteAccept && !s.served && part.seq == 0:
		close(s.accepted)
	case part.op == remoteRefuse && !s.served && part.seq == 0:
		// What it says is a code: parseRemotePart has checked it is only that.
		s.refused = string(part.data)
		return s.refused, false
	case part.op == remoteClose:
		return string(part.data), false // the other side ended it
	case part.op == remoteData:
		frames, err := s.reader.add(part.data)
		if err != nil {
			return remoteWhyMalformed, true
		}
		for _, f := range frames {
			select {
			case s.in <- f:
			default:
				return remoteWhyTooSlow, true
			}
		}
	default:
		return remoteWhyMalformed, true
	}
	return "", false
}

// sendPart seals one part and hands it to a relay. Only the send loop calls it once
// the stream runs, so parts go in order.
func (s *rstream) sendPart(ctx context.Context, op byte, data []byte) error {
	seq := s.outSeq
	s.outSeq++
	return s.m.sendTo(ctx, s.to, remotePart{op: op, stream: s.key.id, seq: seq, data: data})
}

func (m *remoteMux) sendTo(ctx context.Context, to peerproto.Recipient, part remotePart) error {
	ctx, cancel := context.WithTimeout(ctx, remoteSendWait)
	defer cancel()
	_, err := m.p.Send(ctx, to, peerproto.Message{Type: RemoteControlType, Body: part.marshal(), TTL: remoteTTL})
	return err
}

// sendAlone sends a part that belongs to no running stream, a refusal, without
// waiting for it.
func (m *remoteMux) sendAlone(to peerproto.Recipient, part remotePart) {
	m.mu.Lock()
	closed := m.closed
	if !closed {
		m.wg.Add(1)
	}
	m.mu.Unlock()
	if closed {
		return
	}
	go func() {
		defer m.wg.Done()
		ctx, cancel := context.WithTimeout(m.p.ctx, remoteCloseWait)
		defer cancel()
		if err := m.sendTo(ctx, to, part); err != nil {
			m.p.opts.Log.Info("remote control: a refusal wasn't sent", "stream", part.stream.String(), "err", cleanReason(err.Error()))
		}
	}()
}

// sendLoop sends what is queued, as many frames to a part as are waiting, checking
// the pin before each part, and the close once the stream ends.
func (s *rstream) sendLoop() {
	for {
		var batch []byte
		select {
		case <-s.done:
			s.sendClose()
			return
		case f := <-s.out:
			batch = appendFrame(nil, f)
		}
	more:
		for len(batch) < remotePartMax {
			select {
			case f := <-s.out:
				batch = appendFrame(batch, f)
			default:
				break more
			}
		}
		for len(batch) > 0 && !s.isDone() {
			if why := s.m.check(s); why != "" {
				s.end(why, true)
				break
			}
			n := min(len(batch), remotePartMax)
			if err := s.sendPart(s.ctx, remoteData, batch[:n]); err != nil {
				if !s.isDone() {
					s.end(remoteWhySendFailed, false)
				}
				break
			}
			batch = batch[n:]
		}
	}
}

func (s *rstream) sendClose() {
	if !s.tell {
		return
	}
	ctx, cancel := context.WithTimeout(s.m.p.ctx, remoteCloseWait)
	defer cancel()
	if err := s.sendPart(ctx, remoteClose, []byte(s.reason)); err != nil {
		s.m.p.opts.Log.Info("remote control: the close wasn't sent", "peer", s.name, "stream", s.key.id.String(), "err", cleanReason(err.Error()))
	}
}

// queue waits for room for a frame to send, until ctx ends or the stream does.
func (s *rstream) queue(ctx context.Context, frame []byte) error {
	if s.isDone() {
		return errStreamEnded
	}
	select {
	case s.out <- frame:
		return nil
	case <-s.done:
		return errStreamEnded
	case <-ctx.Done():
		return ctx.Err()
	}
}

var errStreamEnded = errors.New("the remote control stream has ended")

// servedConn is a served stream as the API's connection.
type servedConn struct{ s *rstream }

func (c servedConn) Receive() ([]byte, error) {
	if c.s.isDone() {
		return nil, io.EOF
	}
	select {
	case f := <-c.s.in:
		if c.s.isDone() {
			return nil, io.EOF // cut off: what came before the cut and wasn't read stays unread
		}
		return f, nil
	case <-c.s.done:
		return nil, io.EOF
	}
}

func (c servedConn) Send(frame []byte, deadline time.Time) error {
	ctx, cancel := context.WithDeadline(c.s.ctx, deadline)
	defer cancel()
	return c.s.queue(ctx, frame)
}

func (c servedConn) Close() error {
	c.s.end(remoteWhyClosed, true)
	return nil
}

// CloseWith ends the stream for why, telling the other daemon: the API cuts a
// paired device off this way when what is shared with it may have changed.
func (c servedConn) CloseWith(why string) { c.s.end(why, true) }

// dialedStream is a stream dialed from here, as remote.connect pipes it.
type dialedStream struct{ s *rstream }

func (d dialedStream) Send(ctx context.Context, frame []byte) error { return d.s.queue(ctx, frame) }
func (d dialedStream) Frames() <-chan []byte                        { return d.s.in }
func (d dialedStream) Done() <-chan struct{}                        { return d.s.done }
func (d dialedStream) Reason() string                               { return d.s.reason }
func (d dialedStream) Close(why string)                             { d.s.end(why, true) }

// Dial opens a stream to the paired device this device's person called name, and
// waits for it to be accepted.
func (m *remoteMux) Dial(ctx context.Context, name string) (api.PeerStream, string, error) {
	if paused, err := m.p.checkPause(); err != nil {
		return nil, "", err
	} else if paused {
		return nil, "", &api.RemoteRefused{Reason: remoteWhyPaused,
			Message: "peer traffic is paused on this device (omni peers pause), which stops remote control too: omni peers resume lets it through"}
	}
	s, ok := m.p.opts.Peers.(pairStore)
	if !ok {
		return nil, "", errors.New("this daemon's peers store can't look up a name")
	}
	peer, found, err := s.ByName(name)
	switch {
	case err != nil:
		return nil, "", err
	case !found:
		return nil, "", fmt.Errorf("%w: %q", peerproto.ErrNoSuchPeer, name)
	case !peer.Live(m.p.opts.now()):
		return nil, "", &api.RemoteRefused{Reason: remoteWhyRevoked, Message: fmt.Sprintf("%q is revoked or its grant has run out", name)}
	}
	to, ok := recipientOf(peer, m.p.opts.now())
	if !ok {
		return nil, "", fmt.Errorf("no current envelope key for %q: pair it again", name)
	}
	fp := identity.Fingerprint(peer.Identity)
	st := m.newStream(streamKey{peer: identity.IdentityHash(peer.Identity), id: newStreamID()}, false, name, fp, to, nil)
	if why := m.add(st); why != "" {
		st.cancel()
		return nil, "", &api.RemoteRefused{Reason: why, Message: "this daemon is stopping"}
	}
	ctx, cancel := context.WithTimeout(ctx, remoteDialWait)
	defer cancel()
	if err := st.sendPart(ctx, remoteOpen, nil); err != nil {
		st.end(remoteWhySendFailed, false)
		return nil, "", err
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		st.sendLoop()
	}()
	select {
	case <-st.accepted:
		m.p.opts.Log.Info("remote control dialed", "peer", name, "stream", st.key.id.String())
		return dialedStream{st}, fp, nil
	case <-st.done:
		why := st.reason
		return nil, "", &api.RemoteRefused{Reason: why, Message: refusedWords(name, why)}
	case <-ctx.Done():
		st.end(remoteWhyLeft, true)
		return nil, "", ctx.Err()
	}
}

// refusedWords says why name refused a stream, for a person.
func refusedWords(name, why string) string {
	switch why {
	case remoteWhyNoGrant:
		return fmt.Sprintf("%q doesn't let this device in as a client: on it, run omni peers allow with this device's name there", name)
	case remoteWhyNotPaired:
		return fmt.Sprintf("%q doesn't pair with this device any more", name)
	case remoteWhyPaused:
		return fmt.Sprintf("peer traffic is paused on %q (omni peers pause)", name)
	case remoteWhyTooMany:
		return fmt.Sprintf("this device has too many connections open to %q", name)
	case remoteWhyUnavailable:
		return fmt.Sprintf("%q isn't taking remote clients now", name)
	}
	return fmt.Sprintf("%q refused the connection (%s)", name, why)
}

// recipientByKey is who to seal to for the pinned identity key with this hash.
func (m *remoteMux) recipientByKey(fp [32]byte) (peerproto.Recipient, bool) {
	peer, found, err := m.p.opts.Peers.Lookup(fp)
	if err != nil || !found {
		return peerproto.Recipient{}, false
	}
	return recipientOf(peer, m.p.opts.now())
}

// recipientOf is peer to seal to, with the bundle pairing kept, if it is valid now.
func recipientOf(peer peerproto.Peer, now time.Time) (peerproto.Recipient, bool) {
	bundle, err := identity.ParseBundle(peer.Bundle)
	if err != nil || bundle.Verify(peer.Identity) != nil || !bundle.ValidAt(now) {
		return peerproto.Recipient{}, false
	}
	return peerproto.Recipient{Identity: peer.Identity, Bundle: bundle}, true
}

// peerControl is what remote.connect dials through: nil with no running PeerLink,
// so the method says there are no relays.
func peerControl(link *PeerLink) api.PeerControl {
	if link == nil {
		return nil
	}
	return link.remote
}

// sharingPeer is the paired device this device calls name, as a peer: sharing entry
// sees it: whether its pin is live, its key, and what it may do as a remote client.
func sharingPeer(pins *peerproto.PinnedPeers, name string) (api.SharingPeer, error) {
	peer, found, err := pins.ByName(name)
	if err != nil || !found {
		return api.SharingPeer{}, err
	}
	return api.SharingPeer{
		Found:     true,
		Live:      peer.Live(time.Now()),
		Own:       peer.Own,
		Key:       identity.Fingerprint(peer.Identity),
		PriorKeys: slices.Clone(peer.PriorKeys),
		Remote:    api.RemoteGrants(peer.Remote),
	}, nil
}
