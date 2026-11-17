package relay

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"
)

// Signer is a device's identity key. *identity.Key is one.
type Signer interface {
	Public() ed25519.PublicKey
	Sign(message []byte) []byte
}

// DialOptions change how Dial connects.
type DialOptions struct {
	// AllowInsecure lets Dial use plain ws://, and only to a loopback address.
	AllowInsecure bool
	// TLSConfig is for wss://. Nil uses the system's roots.
	TLSConfig *tls.Config
	// Timeout bounds connecting and signing in. Zero is 15 seconds.
	Timeout time.Duration
	// MaxEnvelopeBytes bounds what the client takes from the relay. Zero is the
	// relay's default.
	MaxEnvelopeBytes int
}

// MailboxMessage is a message the other side left in a pairing mailbox.
type MailboxMessage struct {
	Mailbox ID
	Seq     uint32
	Data    []byte
}

// Client is a device's connection to a relay.
type Client struct {
	ws  *websocket.Conn
	dev ID

	deliveries chan []byte
	mailbox    chan MailboxMessage
	pongs      chan struct{}
	orgPolicy  chan []byte
	orgMu      sync.Mutex // one ask for the org's policy at a time
	refusals   chan *RejectError
	lost       atomic.Uint64 // refusals dropped for want of room
	done       chan struct{}

	mu      sync.Mutex
	sends   map[ID]chan error
	puts    map[ID][]chan putResult
	allow   chan error // the allow-list being published, if one is
	err     error
	closing sync.Once
}

type putResult struct {
	seq uint32
	err error
}

// CheckOrigin refuses a relay origin a device shouldn't dial: anything but wss://,
// or ws:// to a loopback host when insecure is allowed.
func CheckOrigin(origin string, allowInsecure bool) (*url.URL, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("relay origin %q: want wss://host[:port][/path]", origin)
	}
	switch u.Scheme {
	case "wss":
		return u, nil
	case "ws":
		ip := net.ParseIP(u.Hostname())
		if !allowInsecure || !(u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
			return nil, fmt.Errorf("relay origin %q: plain ws:// is only for a loopback test relay", origin)
		}
		return u, nil
	}
	return nil, fmt.Errorf("relay origin %q: want wss://", origin)
}

// Dial connects to the relay at origin and signs in with key. origin is the
// relay's public URL, the same string it is configured with.
func Dial(ctx context.Context, origin string, key Signer, opts DialOptions) (*Client, error) {
	origin = strings.TrimRight(origin, "/")
	u, err := CheckOrigin(origin, opts.AllowInsecure)
	if err != nil {
		return nil, err
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	if d, ok := ctx.Deadline(); ok && time.Until(d) < timeout {
		timeout = time.Until(d)
	}
	cfg, err := websocket.NewConfig(origin+Path, origin)
	if err != nil {
		return nil, err
	}
	cfg.TlsConfig = opts.TLSConfig
	if u.Scheme == "wss" && cfg.TlsConfig == nil {
		cfg.TlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	cfg.Dialer = &net.Dialer{Timeout: timeout}
	ws, err := cfg.DialContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("dial the relay: %w", err)
	}
	ws.PayloadType = websocket.BinaryFrame
	maxEnv := opts.MaxEnvelopeBytes
	if maxEnv == 0 {
		maxEnv = DefaultConfig().MaxEnvelopeBytes
	}
	ws.MaxPayloadBytes = 1 + maxEnv
	_ = ws.SetDeadline(time.Now().Add(timeout))

	dev, err := signIn(ws, origin, key)
	if err != nil {
		ws.Close()
		return nil, err
	}
	_ = ws.SetDeadline(time.Time{})
	c := &Client{
		ws: ws, dev: dev,
		deliveries: make(chan []byte, 256),
		mailbox:    make(chan MailboxMessage, 64),
		pongs:      make(chan struct{}, 1),
		orgPolicy:  make(chan []byte, 1),
		refusals:   make(chan *RejectError, 64),
		done:       make(chan struct{}),
		sends:      map[ID]chan error{},
		puts:       map[ID][]chan putResult{},
	}
	go c.readLoop()
	return c, nil
}

func signIn(ws *websocket.Conn, origin string, key Signer) (ID, error) {
	var msg []byte
	if err := websocket.Message.Receive(ws, &msg); err != nil {
		return ID{}, fmt.Errorf("read the relay's challenge: %w", err)
	}
	if len(msg) != 1+challengeLen || msg[0] != msgChallenge {
		return ID{}, errors.New("the relay didn't send a challenge")
	}
	sig := key.Sign(AuthMessage(msg[1:], origin))
	if err := websocket.Message.Send(ws, frame(msgAuth, key.Public(), sig)); err != nil {
		return ID{}, err
	}
	if err := websocket.Message.Receive(ws, &msg); err != nil {
		return ID{}, fmt.Errorf("read the relay's answer: %w", err)
	}
	switch {
	case len(msg) >= 2 && msg[0] == msgError:
		return ID{}, &RejectError{Code: Code(msg[1]), Reason: string(msg[2:])}
	case len(msg) != 1+len(ID{}) || msg[0] != msgAuthOK:
		return ID{}, errors.New("the relay didn't accept the sign-in")
	}
	dev := ID(msg[1:])
	if want := DeviceID(key.Public()); dev != want {
		return ID{}, fmt.Errorf("the relay signed this device in as %s, not %s", dev, want)
	}
	return dev, nil
}

// ID is this device's id, as the relay routes by it.
func (c *Client) ID() ID { return c.dev }

// Deliveries are envelopes for this device. Each stays queued at the relay, and
// comes again on the next connection, until it is acked.
func (c *Client) Deliveries() <-chan []byte { return c.deliveries }

// Mailbox is messages from the other side of a pairing mailbox.
func (c *Client) Mailbox() <-chan MailboxMessage { return c.mailbox }

// Refusals are refusals that answer no Send or MailboxPut: an ack over the rate
// limit, or a MailboxGet the relay turned down. A refused ack can be sent again.
// Refusals the caller doesn't take in time are dropped, and RefusalsLost counts them.
func (c *Client) Refusals() <-chan *RejectError { return c.refusals }

// RefusalsLost is how many refusals were dropped because Refusals was full. After
// one, the caller can't know which acks the relay refused: the relay still holds
// those envelopes in flight on this connection, and sends them again only on the
// next, so the caller should hang up and connect again.
func (c *Client) RefusalsLost() uint64 { return c.lost.Load() }

// Done is closed when the connection ends; Err then says why.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the connection ended, or nil while it's open.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close hangs up.
func (c *Client) Close() error {
	c.shut(errors.New("closed"))
	return nil
}

func (c *Client) shut(err error) {
	c.closing.Do(func() {
		c.mu.Lock()
		c.err = err
		for _, ch := range c.sends {
			ch <- err
		}
		c.sends = map[ID]chan error{}
		for _, list := range c.puts {
			for _, ch := range list {
				ch <- putResult{err: err}
			}
		}
		c.puts = map[ID][]chan putResult{}
		if c.allow != nil {
			c.allow <- err
			c.allow = nil
		}
		c.mu.Unlock()
		c.ws.Close()
		close(c.done)
	})
}

func (c *Client) write(f []byte) error {
	_ = c.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
	return websocket.Message.Send(c.ws, f)
}

// Send hands env to the relay, and returns once the relay has stored it or
// refused it. Sending the same envelope again is safe: the relay keeps one.
func (c *Client) Send(ctx context.Context, env []byte) error {
	h, err := ParseHeader(env)
	if err != nil {
		return err
	}
	ch := make(chan error, 1)
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.err
	}
	if _, busy := c.sends[h.RelayID]; busy {
		c.mu.Unlock()
		return fmt.Errorf("envelope %s is already being sent", h.RelayID)
	}
	c.sends[h.RelayID] = ch
	c.mu.Unlock()
	if err := c.write(frame(msgSend, env)); err != nil {
		c.shut(err)
		return err
	}
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.sends, h.RelayID)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// PublishAllowList hands the relay this device's signed allow-list (see
// SignAllowList), and returns once the relay has kept it or refused it. From then
// on the relay queues envelopes for this device only from the senders it names. One
// publish at a time.
func (c *Client) PublishAllowList(ctx context.Context, list []byte) error {
	ch := make(chan error, 1)
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return c.err
	}
	if c.allow != nil {
		c.mu.Unlock()
		return errors.New("an allow-list is already being published")
	}
	c.allow = ch
	c.mu.Unlock()
	if err := c.write(frame(msgAllowList, list)); err != nil {
		c.shut(err)
		return err
	}
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		c.mu.Lock()
		if c.allow == ch {
			c.allow = nil
		}
		c.mu.Unlock()
		return ctx.Err()
	}
}

func (c *Client) resolveAllow(err error) {
	c.mu.Lock()
	ch := c.allow
	c.allow = nil
	c.mu.Unlock()
	if ch != nil {
		ch <- err
	}
}

// Ack tells the relay an envelope has been taken care of, so it is not
// delivered again.
func (c *Client) Ack(relayID ID) error { return c.write(frame(msgAck, relayID[:])) }

// MailboxPut leaves data in a pairing mailbox, and returns its sequence number.
func (c *Client) MailboxPut(ctx context.Context, mailbox ID, data []byte) (uint32, error) {
	ch := make(chan putResult, 1)
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return 0, c.err
	}
	c.puts[mailbox] = append(c.puts[mailbox], ch)
	c.mu.Unlock()
	if err := c.write(frame(msgMailboxPut, mailbox[:], data)); err != nil {
		c.shut(err)
		return 0, err
	}
	select {
	case r := <-ch:
		return r.seq, r.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// MailboxGet asks for the other side's messages after seq; they arrive on
// Mailbox. It opens the mailbox if nobody has yet, so that what the other side
// leaves later comes straight to this connection.
func (c *Client) MailboxGet(mailbox ID, after uint32) error {
	return c.write(frame(msgMailboxGet, mailbox[:], binary.BigEndian.AppendUint32(nil, after)))
}

// Ping checks the connection, and keeps an idle one open.
func (c *Client) Ping(ctx context.Context) error {
	if err := c.write(frame(msgPing)); err != nil {
		return err
	}
	select {
	case <-c.pongs:
		return nil
	case <-c.done:
		return c.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// OrgPolicy asks the relay for the organization's signed policy. Nil with no error
// means the relay has none. The relay can hand over anything, so what comes back is
// only bytes to check: see org.Install.
func (c *Client) OrgPolicy(ctx context.Context) ([]byte, error) {
	c.orgMu.Lock()
	defer c.orgMu.Unlock()
	// One the relay sent unasked, or late for an ask that gave up, isn't an answer.
	select {
	case <-c.orgPolicy:
	default:
	}
	if err := c.write(frame(msgOrgGet)); err != nil {
		return nil, err
	}
	select {
	case p := <-c.orgPolicy:
		if len(p) == 0 {
			return nil, nil
		}
		return p, nil
	case <-c.done:
		return nil, c.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Client) readLoop() {
	for {
		var msg []byte
		if err := websocket.Message.Receive(c.ws, &msg); err != nil {
			c.shut(err)
			return
		}
		if len(msg) == 0 {
			continue
		}
		body := msg[1:]
		switch msg[0] {
		case msgDeliver:
			select {
			case c.deliveries <- body:
			case <-c.done:
				return
			}
		case msgAccepted, msgRejected:
			if len(body) < 16 {
				continue
			}
			id := ID(body[:16])
			var err error
			switch {
			case msg[0] == msgRejected && len(body) >= 17:
				err = &RejectError{ID: id, Code: Code(body[16]), Reason: string(body[17:])}
			case msg[0] == msgRejected:
				// A refusal all the same: nil would read as the relay having stored it.
				// Unavailable, as the relay gave no reason that is the envelope's.
				err = &RejectError{ID: id, Code: CodeUnavailable, Reason: "a refusal with no code"}
			}
			c.resolve(id, msg[0] == msgAccepted, err)
		case msgMailboxOK:
			if len(body) == 20 {
				c.resolvePut(ID(body[:16]), putResult{seq: binary.BigEndian.Uint32(body[16:])})
			}
		case msgMailboxMsg:
			if len(body) < 20 {
				continue
			}
			m := MailboxMessage{Mailbox: ID(body[:16]), Seq: binary.BigEndian.Uint32(body[16:20]), Data: body[20:]}
			select {
			case c.mailbox <- m:
			case <-c.done:
				return
			}
		case msgAllowOK:
			c.resolveAllow(nil)
		case msgAllowNo:
			err := &RejectError{Code: CodeUnavailable, Reason: "a refusal with no code"}
			if len(body) >= 1 {
				err = &RejectError{Code: Code(body[0]), Reason: string(body[1:])}
			}
			c.resolveAllow(err)
		case msgOrgPolicy:
			select {
			case c.orgPolicy <- body:
			default:
			}
		case msgPong:
			select {
			case c.pongs <- struct{}{}:
			default:
			}
		case msgError:
			err := errors.New("relay hung up")
			if len(body) >= 1 {
				err = &RejectError{Code: Code(body[0]), Reason: string(body[1:])}
			}
			c.shut(err)
			return
		}
	}
}

// resolve answers a Send, or, for a refusal that names a mailbox, a MailboxPut.
func (c *Client) resolve(id ID, accepted bool, err error) {
	c.mu.Lock()
	ch, ok := c.sends[id]
	if ok {
		delete(c.sends, id)
	}
	c.mu.Unlock()
	if ok {
		ch <- err
		return
	}
	if !accepted && !c.resolvePut(id, putResult{err: err}) {
		var re *RejectError
		if errors.As(err, &re) {
			select {
			case c.refusals <- re:
			default:
				c.lost.Add(1)
			}
		}
	}
}

func (c *Client) resolvePut(mailbox ID, r putResult) bool {
	c.mu.Lock()
	list := c.puts[mailbox]
	var ch chan putResult
	if len(list) > 0 {
		ch, list = list[0], list[1:]
		if len(list) == 0 {
			delete(c.puts, mailbox)
		} else {
			c.puts[mailbox] = list
		}
	}
	c.mu.Unlock()
	if ch != nil {
		ch <- r
	}
	return ch != nil
}
