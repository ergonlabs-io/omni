package relay

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"
)

// Path is where the relay serves its WebSocket, under its origin.
const Path = "/v1/relay"

const (
	// deliveryWindow caps envelopes sent on a connection and not yet acked.
	deliveryWindow = 32
	// outboundFrames caps replies waiting to be written. A device that stops
	// reading fills it and is hung up on.
	outboundFrames = 256
	// outboundBytes caps the bytes of replies waiting to be written, past the
	// one at the head of the line: what a device that asks and doesn't read can
	// make the relay hold.
	outboundBytes = 1 << 20
	writeTimeout  = 30 * time.Second
)

// Authorizer decides who may sign in and send, for an operator's own rules. The
// default allows any device with a key. Recipients' signed allow-lists and the
// per-sender quotas apply whatever it says.
type Authorizer interface {
	AllowDevice(dev ID, pub ed25519.PublicKey) error
	AllowSend(from, to ID, size int) error
}

type allowAll struct{}

func (allowAll) AllowDevice(ID, ed25519.PublicKey) error { return nil }
func (allowAll) AllowSend(ID, ID, int) error             { return nil }

// Server is a relay.
type Server struct {
	cfg   Config
	store *Store
	allow *allowLists
	boxes *mailboxes
	limit *limiter[ID]     // sends and mailbox messages, per device
	acks  *limiter[ID]     // acks, per device
	srcs  *limiter[string] // connections, sends and mailbox messages, per source
	log   *slog.Logger
	now   func() time.Time
	auth  Authorizer
	slots chan struct{}
	// trusted are the proxies whose ClientIPHeader is believed: see sourceOf.
	trusted []netip.Prefix

	srcMu    sync.Mutex
	srcConns map[string]int // open connections by source

	mu     sync.Mutex
	conns  map[ID]*conn
	closed bool
	active sync.WaitGroup // connections being served
}

// Option changes how New makes a Server.
type Option func(*Server)

// WithLogger sends the relay's log to l. The log holds ids, sizes and addresses,
// never an envelope's bytes.
func WithLogger(l *slog.Logger) Option { return func(s *Server) { s.log = l } }

// WithClock gives the relay a clock for expiry and retention. Network timeouts
// keep to the real one.
func WithClock(now func() time.Time) Option { return func(s *Server) { s.now = now } }

// WithAuthorizer puts a in the way of every sign-in and send.
func WithAuthorizer(a Authorizer) Option { return func(s *Server) { s.auth = a } }

// New opens the relay's store and makes a Server. It refuses a config Validate
// refuses.
func New(cfg Config, opts ...Option) (*Server, error) {
	cfg.Origin = strings.TrimRight(cfg.Origin, "/")
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg = cfg.fitted()
	trusted, err := parseTrusted(cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}
	store, err := OpenStore(cfg.DataDir, StoreLimits{
		Retention:          cfg.Retention.D(),
		MaxQueueBytes:      cfg.MaxQueueBytes,
		MaxStoreBytes:      cfg.MaxStoreBytes,
		MaxQueueEntries:    cfg.MaxQueueEntries,
		MaxSenderBytes:     cfg.MaxSenderBytes,
		MaxSenderEntries:   cfg.MaxSenderEntries,
		MaxOutboundBytes:   cfg.MaxOutboundBytes,
		MaxOutboundEntries: cfg.MaxOutboundEntries,
		MaxSourceBytes:     cfg.MaxSourceBytes,
		MaxSourceEntries:   cfg.MaxSourceEntries,
		DedupWindow:        cfg.DedupWindow.D(),
	})
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg: cfg, store: store,
		boxes: newMailboxes(cfg),
		limit: newLimiter[ID](cfg.RatePerSecond, cfg.RateBurst),
		acks:  newLimiter[ID](cfg.AckRatePerSecond, cfg.AckBurst),
		srcs:  newLimiter[string](cfg.SourceRatePerSecond, cfg.SourceRateBurst),
		log:   slog.Default(),
		now:   time.Now,
		auth:  allowAll{},
		slots: make(chan struct{}, cfg.MaxConnections),
		conns: map[ID]*conn{},

		trusted:  trusted,
		srcConns: map[string]int{},
	}
	for _, o := range opts {
		o(s)
	}
	if s.allow, err = openAllowLists(cfg.DataDir, cfg, s.log); err != nil {
		return nil, err
	}
	return s, nil
}

// Store is the relay's offline queue.
func (s *Server) Store() *Store { return s.store }

// Handler serves the relay's WebSocket at Path, and /healthz.
func (s *Server) Handler() http.Handler {
	ws := websocket.Server{
		// Devices aren't browsers, so the Origin header means nothing here. Who a
		// device is comes from its signature.
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   s.serve,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+Path, func(w http.ResponseWriter, r *http.Request) {
		// One address's share first, so that it can't take the global slots
		// before it is refused.
		src := s.sourceOf(r)
		if !s.srcs.allow(src, s.now()) {
			s.log.Warn("connection refused: source_rate_per_second", "remote", r.RemoteAddr, "source", src)
			http.Error(w, "relay busy", http.StatusServiceUnavailable)
			return
		}
		if !s.takeSource(src) {
			s.log.Warn("connection refused: at max_connections_per_source", "remote", r.RemoteAddr, "source", src)
			http.Error(w, "relay busy", http.StatusServiceUnavailable)
			return
		}
		defer s.releaseSource(src)
		select {
		case s.slots <- struct{}{}:
		default:
			s.log.Warn("connection refused: at max_connections", "remote", r.RemoteAddr)
			http.Error(w, "relay busy", http.StatusServiceUnavailable)
			return
		}
		defer func() { <-s.slots }()
		ws.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

func (s *Server) sourceOf(r *http.Request) string {
	return sourceOf(r, s.cfg.ClientIPHeader, s.trusted, s.cfg.IPv6SourcePrefix)
}

// takeSource counts a connection against src, if src has room.
func (s *Server) takeSource(src string) bool {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	if s.srcConns[src] >= s.cfg.MaxConnectionsPerSource {
		return false
	}
	s.srcConns[src]++
	return true
}

func (s *Server) releaseSource(src string) {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	if s.srcConns[src]--; s.srcConns[src] <= 0 {
		delete(s.srcConns, src)
	}
}

// ListenAndServe listens as the config says, sweeps on its interval, and runs
// until ctx ends.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve is ListenAndServe on a listener of the caller's.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	hs := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: s.cfg.AuthTimeout.D(),
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	// Counted from accept, before TLS: see capListener.
	ln = s.capListener(ln)
	if s.cfg.TLSCert != "" {
		cert, err := tls.LoadX509KeyPair(s.cfg.TLSCert, s.cfg.TLSKey)
		if err != nil {
			ln.Close()
			return fmt.Errorf("load the TLS certificate: %w", err)
		}
		hs.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
		ln = tls.NewListener(ln, hs.TLSConfig)
	}
	s.log.Info("relay listening", "addr", ln.Addr().String(), "origin", s.cfg.Origin,
		"tls", s.cfg.TLSCert != "", "data_dir", s.cfg.DataDir, "retention", s.cfg.Retention.D().String(),
		"require_allow_lists", s.cfg.RequireAllowLists)

	done := make(chan struct{})
	go func() {
		t := time.NewTicker(s.cfg.SweepInterval.D())
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				s.Sweep()
			}
		}
	}()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
		s.Close()
	}()
	s.Sweep()
	err := hs.Serve(ln)
	close(done)
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	// Shutdown doesn't wait for WebSockets, which the HTTP server no longer
	// tracks; nothing touches the store once Serve has returned.
	<-stopped
	s.active.Wait()
	return nil
}

// Close hangs up on every device.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	conns := make([]*conn, 0, len(s.conns))
	for _, c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
}

// Sweep drops expired envelopes, mailboxes and rate-limit state.
func (s *Server) Sweep() {
	now := s.now()
	dropped, err := s.store.Sweep(now)
	for _, d := range dropped {
		s.log.Info("envelope dropped: expired", "to", d.To.String(), "relay_id", d.RelayID.String(), "size", d.Size)
	}
	if err != nil {
		s.log.Error("sweep the queue", "err", err)
	}
	if n := s.boxes.sweep(now); n > 0 {
		s.log.Info("mailboxes expired", "count", n)
	}
	if n := s.allow.sweep(now, s.Connected); n > 0 {
		s.log.Info("allow-lists dropped: their devices haven't signed in for the retention", "count", n)
	}
	s.limit.sweep(now)
	s.acks.sweep(now)
	s.srcs.sweep(now)
}

// Connected reports whether dev is signed in now.
func (s *Server) Connected(dev ID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[dev] != nil
}

func (s *Server) serve(ws *websocket.Conn) {
	defer ws.Close()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.active.Add(1)
	s.mu.Unlock()
	defer s.active.Done()
	ws.PayloadType = websocket.BinaryFrame
	// Until it has signed in, a connection may send nothing bigger than a
	// sign-in.
	ws.MaxPayloadBytes = authLen
	remote := ws.Request().RemoteAddr
	src := s.sourceOf(ws.Request())

	dev, err := s.authenticate(ws)
	if err != nil {
		s.log.Warn("sign-in refused", "remote", remote, "err", err)
		return
	}
	ws.MaxPayloadBytes = s.cfg.maxFrame()
	c := &conn{
		s: s, ws: ws, dev: dev, src: src,
		out:      make(chan []byte, outboundFrames),
		kick:     make(chan struct{}, 1),
		done:     make(chan struct{}),
		inflight: map[ID]bool{},
	}
	if !s.register(c) {
		return
	}
	if err := signedIn(ws, dev); err != nil {
		s.log.Warn("sign-in not sent", "device", dev.String(), "remote", remote, "err", err)
		c.close()
		s.unregister(c)
		return
	}
	s.allow.signedIn(dev, s.now())
	s.log.Info("device connected", "device", dev.String(), "remote", remote, "source", src, "queued_bytes", s.store.QueueBytes(dev))
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		c.writeLoop()
	}()
	c.poke()
	c.readLoop()
	// Let what the reader queued, such as an error, go out before hanging up.
	select {
	case c.out <- nil:
	case <-c.done:
	case <-time.After(writeTimeout):
	}
	select {
	case <-writerDone:
	case <-time.After(writeTimeout):
	}
	c.close()
	<-writerDone
	s.unregister(c)
	s.log.Info("device disconnected", "device", dev.String(), "remote", remote)
}

// authenticate sends a fresh challenge and checks the device's signature over it
// and this relay's origin. A signature made for another connection has another
// challenge in it, and one made for another relay another origin, so neither
// verifies here.
func (s *Server) authenticate(ws *websocket.Conn) (ID, error) {
	_ = ws.SetDeadline(time.Now().Add(s.cfg.AuthTimeout.D()))
	challenge := make([]byte, challengeLen)
	if _, err := rand.Read(challenge); err != nil {
		return ID{}, err
	}
	if err := websocket.Message.Send(ws, frame(msgChallenge, challenge)); err != nil {
		return ID{}, fmt.Errorf("send the challenge: %w", err)
	}
	var msg []byte
	if err := websocket.Message.Receive(ws, &msg); err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			_ = ws.SetDeadline(time.Now().Add(time.Second))
			_ = websocket.Message.Send(ws, errorFrame(CodeTimeout, "no sign-in"))
			return ID{}, errors.New("no sign-in before auth_timeout")
		}
		if errors.Is(err, websocket.ErrFrameTooLarge) {
			_ = websocket.Message.Send(ws, errorFrame(CodeUnauthorized, "the first message must sign in"))
			return ID{}, errors.New("a message bigger than a sign-in before signing in")
		}
		return ID{}, fmt.Errorf("read the sign-in: %w", err)
	}
	refuse := func(why string) (ID, error) {
		_ = websocket.Message.Send(ws, errorFrame(CodeUnauthorized, why))
		return ID{}, errors.New(why)
	}
	if len(msg) != authLen || msg[0] != msgAuth {
		return refuse("the first message must sign in")
	}
	pub := ed25519.PublicKey(msg[1 : 1+ed25519.PublicKeySize])
	sig := msg[1+ed25519.PublicKeySize:]
	if !ed25519.Verify(pub, AuthMessage(challenge, s.cfg.Origin), sig) {
		return refuse("bad signature")
	}
	dev := DeviceID(pub)
	if err := s.auth.AllowDevice(dev, pub); err != nil {
		s.log.Warn("device not allowed", "device", dev.String(), "err", err)
		return refuse("device not allowed")
	}
	return dev, nil
}

// signedIn tells a device it is in. It goes once the connection is the device's, so
// a device that reconnects at once can't be told it is in on a connection the
// relay then hangs up on for an older one that registered after it.
func signedIn(ws *websocket.Conn, dev ID) error {
	if err := websocket.Message.Send(ws, frame(msgAuthOK, dev[:])); err != nil {
		return err
	}
	return ws.SetDeadline(time.Time{})
}

// register makes c the device's connection, hanging up on any it had: a device
// that reconnects before the relay has noticed it gone keeps the new one.
func (s *Server) register(c *conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if old := s.conns[c.dev]; old != nil {
		s.log.Info("device reconnected: closing its old connection", "device", c.dev.String())
		old.close()
	}
	s.conns[c.dev] = c
	return true
}

func (s *Server) unregister(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns[c.dev] == c {
		delete(s.conns, c.dev)
	}
}

func (s *Server) connFor(dev ID) *conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns[dev]
}

// conn is one signed-in device's connection. The reader handles what the device
// sends; one writer sends replies and deliveries in order.
type conn struct {
	s   *Server
	ws  *websocket.Conn
	dev ID
	src string // the network address mailboxes are counted against: see sourceOf

	out  chan []byte // nil stops the writer once what's ahead of it is out
	kick chan struct{}
	done chan struct{}
	once sync.Once

	mu       sync.Mutex
	inflight map[ID]bool // delivered on this connection, not yet acked

	outBytes atomic.Int64 // bytes in out, not yet written
}

// allow takes a token from the device's bucket and then its source's, so that a
// device over its own rate doesn't use up its neighbours'.
func (c *conn) allow(now time.Time) bool {
	return c.s.limit.allow(c.dev, now) && c.s.srcs.allow(c.src, now)
}

func (c *conn) close() {
	c.once.Do(func() {
		close(c.done)
		c.ws.Close()
	})
}

// reply queues a frame for the writer. A device too slow to take its replies is
// hung up on rather than allowed to hold them.
func (c *conn) reply(f []byte) {
	n := int64(len(f))
	if held := c.outBytes.Add(n); held > n && held > outboundBytes {
		c.outBytes.Add(-n)
		c.s.log.Warn("device not reading: hanging up", "device", c.dev.String())
		c.close()
		return
	}
	select {
	case c.out <- f:
	case <-c.done:
		c.outBytes.Add(-n)
	default:
		c.outBytes.Add(-n)
		c.s.log.Warn("device not reading: hanging up", "device", c.dev.String())
		c.close()
	}
}

// poke asks the writer to look for envelopes to deliver.
func (c *conn) poke() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

func (c *conn) write(f []byte) error {
	_ = c.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
	return websocket.Message.Send(c.ws, f)
}

func (c *conn) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case f := <-c.out:
			if f == nil {
				return
			}
			err := c.write(f)
			c.outBytes.Add(-int64(len(f)))
			if err != nil {
				c.close()
				return
			}
			if f[0] == msgError {
				c.close()
				return
			}
		case <-c.kick:
			if err := c.deliver(); err != nil {
				c.s.log.Warn("deliver", "device", c.dev.String(), "err", err)
				c.close()
				return
			}
		}
	}
}

// deliver sends what waits for the device, up to the window.
func (c *conn) deliver() error {
	c.mu.Lock()
	room := deliveryWindow - len(c.inflight)
	sent := make(map[ID]bool, len(c.inflight))
	for rid := range c.inflight {
		sent[rid] = true
	}
	c.mu.Unlock()
	for _, rid := range c.s.store.Pending(c.dev, func(r ID) bool { return sent[r] }, room) {
		env, ok, err := c.s.store.Get(c.dev, rid)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		c.mu.Lock()
		c.inflight[rid] = true
		c.mu.Unlock()
		if err := c.write(frame(msgDeliver, env)); err != nil {
			return err
		}
		c.s.log.Info("envelope delivered", "to", c.dev.String(), "relay_id", rid.String(), "size", len(env))
	}
	return nil
}

func (c *conn) fail(code Code, reason string) {
	c.s.log.Warn("protocol error: hanging up", "device", c.dev.String(), "code", code.String(), "reason", reason)
	c.reply(errorFrame(code, reason))
}

func (c *conn) readLoop() {
	for {
		_ = c.ws.SetReadDeadline(time.Now().Add(c.s.cfg.IdleTimeout.D()))
		var msg []byte
		if err := websocket.Message.Receive(c.ws, &msg); err != nil {
			if errors.Is(err, websocket.ErrFrameTooLarge) {
				c.fail(CodeTooLarge, fmt.Sprintf("over max_envelope_bytes (%d)", c.s.cfg.MaxEnvelopeBytes))
			}
			return
		}
		select {
		case <-c.done:
			return
		default:
		}
		if len(msg) == 0 {
			c.fail(CodeMalformed, "empty message")
			return
		}
		switch body := msg[1:]; msg[0] {
		case msgSend:
			c.handleSend(body)
		case msgAck:
			if len(body) != len(ID{}) {
				c.fail(CodeMalformed, "ack carries one relay id")
				return
			}
			c.handleAck(ID(body))
		case msgMailboxPut:
			if len(body) <= len(ID{}) {
				c.fail(CodeMalformed, "mailbox put carries an id and a message")
				return
			}
			c.handleMailboxPut(ID(body[:16]), body[16:])
		case msgMailboxGet:
			if len(body) != len(ID{})+4 {
				c.fail(CodeMalformed, "mailbox get carries an id and a sequence number")
				return
			}
			c.handleMailboxGet(ID(body[:16]), binary.BigEndian.Uint32(body[16:]))
		case msgPing:
			c.reply(frame(msgPong))
		case msgAllowList:
			c.handleAllowList(body)
		case msgOrgGet:
			c.handleOrgGet()
		default:
			c.fail(CodeMalformed, fmt.Sprintf("unknown message type %#02x", msg[0]))
			return
		}
	}
}

// handleOrgGet hands over the org's signed policy, or nothing. What can't be read
// is nothing as well, and so is an ask over the device's rate: the device keeps the
// policy it had, and asks again later.
func (c *conn) handleOrgGet() {
	path := c.s.cfg.OrgPolicy
	if path == "" || !c.allow(c.s.now()) {
		c.reply(frame(msgOrgPolicy))
		return
	}
	data, err := readOrgPolicy(path, c.s.cfg.maxFrame()-1)
	if err != nil {
		c.s.log.Warn("org policy: can't hand it out", "error", err)
		c.reply(frame(msgOrgPolicy))
		return
	}
	c.reply(frame(msgOrgPolicy, data))
}

func readOrgPolicy(path string, max int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > max {
		return nil, fmt.Errorf("%s is over %d bytes", path, max)
	}
	return data, nil
}

func (c *conn) handleSend(env []byte) {
	s := c.s
	h, err := ParseHeader(env)
	if err != nil {
		c.reply(rejectFrame(h.RelayID, CodeMalformed, err.Error()))
		return
	}
	reject := func(code Code, reason string) {
		s.log.Info("envelope refused", "from", c.dev.String(), "to", h.To.String(), "relay_id", h.RelayID.String(),
			"size", len(env), "code", code.String())
		c.reply(rejectFrame(h.RelayID, code, reason))
	}
	if len(env) > s.cfg.MaxEnvelopeBytes {
		reject(CodeTooLarge, "over max_envelope_bytes")
		return
	}
	now := s.now()
	if !c.allow(now) {
		reject(CodeRateLimited, "slow down")
		return
	}
	if err := s.auth.AllowSend(c.dev, h.To, len(env)); err != nil {
		reject(CodeDenied, "not allowed")
		return
	}
	if err := s.allow.check(h.To, c.dev, s.cfg.RequireAllowLists); err != nil {
		reject(CodeNotListed, err.Error())
		return
	}
	dup, err := s.store.Put(c.dev, c.src, h, env, now)
	switch {
	case errors.Is(err, errOutboundQuota):
		s.log.Warn("outbound quota reached", "from", c.dev.String(), "max_outbound_bytes", s.cfg.MaxOutboundBytes,
			"max_outbound_entries", s.cfg.MaxOutboundEntries)
		reject(CodeSenderQuota, "this device has as much waiting at the relay as one sender may")
		return
	case errors.Is(err, errSourceQuota):
		s.log.Warn("source quota reached", "from", c.dev.String(), "source", c.src,
			"max_source_bytes", s.cfg.MaxSourceBytes, "max_source_entries", s.cfg.MaxSourceEntries)
		reject(CodeRateLimited, "this network address has as much waiting at the relay as one may")
		return
	case errors.Is(err, errSenderQuota):
		bytes, n := s.store.SenderUsage(h.To, c.dev)
		s.log.Warn("sender quota reached", "from", c.dev.String(), "to", h.To.String(),
			"waiting_bytes", bytes, "waiting", n, "max_sender_bytes", s.cfg.MaxSenderBytes, "max_sender_entries", s.cfg.MaxSenderEntries)
		reject(CodeSenderQuota, "this device has as much waiting for that recipient as one sender may")
		return
	case errors.Is(err, errExpired):
		reject(CodeExpired, "past its expiry")
		return
	case errors.Is(err, errQueueFull):
		reject(CodeQueueFull, "recipient's queue is full")
		return
	case errors.Is(err, errStoreFull):
		reject(CodeUnavailable, "relay is full")
		return
	case errors.Is(err, errConflict):
		reject(CodeConflict, "relay id in use")
		return
	case err != nil:
		s.log.Error("queue an envelope", "relay_id", h.RelayID.String(), "err", err)
		reject(CodeUnavailable, "relay couldn't store it")
		return
	}
	s.log.Info("envelope queued", "from", c.dev.String(), "to", h.To.String(), "relay_id", h.RelayID.String(),
		"size", len(env), "duplicate", dup)
	c.reply(frame(msgAccepted, h.RelayID[:]))
	if !dup {
		if to := s.connFor(h.To); to != nil {
			to.poke()
		}
	}
}

func (c *conn) handleAck(rid ID) {
	// An ack writes to disk, so it is limited like a send. One refused stays in
	// flight on this connection: the device can ack it again, and if it doesn't,
	// the envelope comes again on its next connection.
	if !c.s.acks.allow(c.dev, c.s.now()) {
		c.reply(rejectFrame(rid, CodeRateLimited, "ack later"))
		return
	}
	ok, err := c.s.store.Ack(c.dev, rid, c.s.now())
	if err != nil {
		c.s.log.Error("ack", "device", c.dev.String(), "relay_id", rid.String(), "err", err)
		return
	}
	c.mu.Lock()
	delete(c.inflight, rid)
	c.mu.Unlock()
	if ok {
		c.s.log.Info("envelope acked", "device", c.dev.String(), "relay_id", rid.String())
	}
	c.poke()
}

// mailboxTag names a mailbox in the log without giving its id, which is all it
// takes to join one.
func mailboxTag(id ID) string {
	sum := sha256.Sum256(id[:])
	return hex.EncodeToString(sum[:6])
}

func mailboxCode(err error) Code {
	switch {
	case errors.Is(err, errMailboxFull):
		return CodeMailboxFull
	case errors.Is(err, errMailboxClosed):
		return CodeMailboxClosed
	case errors.Is(err, errTooManyBySource):
		return CodeRateLimited
	default:
		return CodeUnavailable
	}
}

func (c *conn) handleMailboxPut(id ID, data []byte) {
	s := c.s
	if len(data) > s.cfg.MailboxMaxBytes {
		c.reply(rejectFrame(id, CodeTooLarge, "over mailbox_max_bytes"))
		return
	}
	now := s.now()
	if !c.allow(now) {
		c.reply(rejectFrame(id, CodeRateLimited, "slow down"))
		return
	}
	seq, other, hasOther, err := s.boxes.put(id, c.dev, c.src, data, now)
	if err != nil {
		s.log.Info("mailbox put refused", "device", c.dev.String(), "mailbox", mailboxTag(id), "err", err)
		c.reply(rejectFrame(id, mailboxCode(err), err.Error()))
		return
	}
	s.log.Info("mailbox put", "device", c.dev.String(), "mailbox", mailboxTag(id), "seq", seq, "size", len(data))
	c.reply(frame(msgMailboxOK, id[:], binary.BigEndian.AppendUint32(nil, seq)))
	if hasOther {
		if oc := s.connFor(other); oc != nil {
			oc.reply(frame(msgMailboxMsg, id[:], binary.BigEndian.AppendUint32(nil, seq), data))
		}
	}
}

func (c *conn) handleMailboxGet(id ID, after uint32) {
	s := c.s
	now := s.now()
	if !c.allow(now) {
		c.reply(rejectFrame(id, CodeRateLimited, "slow down"))
		return
	}
	msgs, err := s.boxes.get(id, c.dev, c.src, after, now)
	if err != nil {
		c.reply(rejectFrame(id, mailboxCode(err), err.Error()))
		return
	}
	for _, m := range msgs {
		c.reply(frame(msgMailboxMsg, id[:], binary.BigEndian.AppendUint32(nil, m.seq), m.data))
	}
}

// handleAllowList takes a signed allow-list from the device it belongs to.
func (c *conn) handleAllowList(raw []byte) {
	s := c.s
	refuse := func(code Code, err error) {
		s.log.Info("allow-list refused", "device", c.dev.String(), "code", code.String(), "err", err)
		c.reply(frame(msgAllowNo, []byte{byte(code)}, []byte(err.Error())))
	}
	now := s.now()
	if !c.allow(now) {
		refuse(CodeRateLimited, errors.New("slow down"))
		return
	}
	l, err := ParseAllowList(raw)
	if err != nil {
		refuse(CodeMalformed, err)
		return
	}
	switch err := s.allow.publish(c.dev, c.src, raw, l, now); {
	case errors.Is(err, errAllowNotOwner), errors.Is(err, errAllowNotHere):
		refuse(CodeDenied, err)
		return
	case errors.Is(err, errAllowTooLong):
		refuse(CodeTooLarge, err)
		return
	case errors.Is(err, errTooManyLists):
		refuse(CodeUnavailable, err)
		return
	case errors.Is(err, errListsBySource):
		refuse(CodeRateLimited, err)
		return
	case err != nil:
		s.log.Error("keep an allow-list", "device", c.dev.String(), "err", err)
		refuse(CodeUnavailable, errors.New("relay couldn't store it"))
		return
	}
	s.log.Info("allow-list published", "device", c.dev.String(), "senders", len(l.Senders))
	c.reply(frame(msgAllowOK))
}

// sourceOf is the network address a connection is counted against: its IPv4
// address, or the leading v6bits of its IPv6 address (see IPv6SourcePrefix).
// From a peer in trusted, with header set, it is the client that header names, as
// the proxy put it there: read right to left, the first address that isn't itself
// a trusted proxy. What a client wrote further left is never reached while a proxy
// appends, and a header from anyone not trusted is ignored, so no client picks its
// own source. A value that doesn't parse ends the walk at the proxy before it.
func sourceOf(r *http.Request, header string, trusted []netip.Prefix, v6bits int) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.WithZone("").Unmap()
	if header != "" && isTrusted(ip, trusted) {
		var hops []string
		for _, v := range r.Header.Values(header) {
			hops = append(hops, strings.Split(v, ",")...)
		}
		for i := len(hops) - 1; i >= 0; i-- {
			hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
			if err != nil {
				break
			}
			ip = hop.WithZone("").Unmap()
			if !isTrusted(ip, trusted) {
				break
			}
		}
	}
	if ip.Is4() {
		return ip.String()
	}
	return netip.PrefixFrom(ip, v6bits).Masked().String()
}

func isTrusted(ip netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// AllowList is the senders dev's allow-list names here, and whether it has one.
func (s *Server) AllowList(dev ID) ([]ID, bool) { return s.allow.Senders(dev) }
