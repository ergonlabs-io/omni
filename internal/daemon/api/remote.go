package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// callTimeout is how long a submit waits for a writer. A retry with the same
	// clientMsgId is safe, whether or not the first one landed.
	callTimeout = 10 * time.Second
	// adoptTimeout bounds catching up with a session's log when first meeting it:
	// from its summary, or the whole of it if there is none that fits.
	adoptTimeout = 30 * time.Second
	// settleTimeout is how long a submit waits to see its own entry come back. Past
	// it the item is still in, and only the view is behind.
	settleTimeout = time.Second
)

// launchPoll is how often the daemon looks for the launch process behind a writer
// connection. A variable for tests.
var launchPoll = time.Second

var _ sessionWriter = (*remote)(nil)

// remote is a session a launch process writes, seen from the daemon. The launch
// process has the writer. This keeps two connections to it: calls, which is where
// items go in, and mirror, a subscription from seq 0, which is the only way entries
// come out and which keeps a fold of its own.
//
// The two are apart because a subscription's entries can arrive faster than they
// are read, and nothing should stand between a submit and its reply.
type remote struct {
	id     event.SessionID
	socket string
	secret []byte // what proves each connection is the daemon's; nil for none
	info   WriterInfo
	calls  *Client
	mirror *Client

	changed func(event.SessionID)

	mu      sync.Mutex
	fold    *fold         // its mail is what waits for the session to read it
	moved   chan struct{} // closed and replaced whenever fold changes
	streams map[*stream]struct{}

	lost     chan struct{} // closed when the writer has gone
	lostOnce sync.Once
}

// dialWriter connects to a launch process and reads its log up to where it was on
// connecting. It starts from sum, the session's summary, if there is one and the log
// is as far on as that: then only what is past it comes over the socket. The caller
// owns the result, which ends with close.
func dialWriter(ctx context.Context, id event.SessionID, socket string, timeout time.Duration, changed func(event.SessionID), sum *summary, secret []byte) (*remote, error) {
	hello, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	calls, err := connect(hello, socket)
	if err != nil {
		return nil, err
	}
	r := &remote{
		id:      id,
		socket:  socket,
		secret:  secret,
		changed: changed,
		calls:   calls,
		fold:    foldOf(nil),
		moved:   make(chan struct{}),
		streams: map[*stream]struct{}{},
		lost:    make(chan struct{}),
	}
	if err := calls.Call(hello, methodWriterHello, writerHello{WriterProtocol}, &r.info); err != nil {
		calls.Close()
		return nil, err
	}
	if r.info.Session != id {
		calls.Close()
		return nil, fmt.Errorf("api: socket %s is session %s", socket, r.info.Session)
	}
	if err := r.prove(hello, calls); err != nil {
		calls.Close()
		return nil, err
	}
	if r.mirror, err = connect(hello, socket); err != nil {
		calls.Close()
		return nil, err
	}
	if err := r.prove(hello, r.mirror); err != nil {
		r.hangUp()
		return nil, err
	}
	var from uint64
	if sum != nil && sum.fold.lastSeq <= r.info.Head {
		r.fold, from = sum.fold.view(), sum.fold.lastSeq+1
	}
	var head writerSeq
	if err := r.mirror.Call(hello, methodWriterSubscribe, writerSubscribe{from}, &head); err != nil {
		r.hangUp()
		return nil, err
	}
	go r.follow()
	go r.watch()
	adopt, cancel := context.WithTimeout(ctx, adoptTimeout)
	defer cancel()
	if err := r.reach(adopt, head.Seq); err != nil {
		r.hangUp()
		return nil, err
	}
	return r, nil
}

// proveTries is how often a connection answers a writer's challenge before giving up
// on it. A proof can't come out wrong one time and right the next, but a call can fail
// on the way, and a connection that didn't prove itself can take nothing.
const proveTries = 3

// unverifiedError is a writer that answers, but that this daemon and it couldn't show
// each other they are this home's: one has another secret, or something stands
// between them. It isn't stuck, and nothing about it is for killing.
type unverifiedError struct{ reason string }

func (e *unverifiedError) Error() string { return "can't verify the writer: " + e.reason }

// prove shows the writer at the other end of c that this is the daemon, and has the
// writer show it is this home's, each with the secret and the PIDs the kernel gave
// each end (Host.ExpectDaemon). With no secret it does nothing, and only a writer in
// this process takes anything on c. A writer in this process needs no proof either.
func (r *remote) prove(ctx context.Context, c *Client) error {
	if len(r.secret) == 0 {
		return nil
	}
	daemon := os.Getpid()
	if c.server <= 0 {
		return &unverifiedError{fmt.Sprintf("the kernel didn't say which process serves %s", r.socket)}
	}
	if c.server == daemon {
		return nil
	}
	var err error
	for range proveTries {
		var b [32]byte
		if _, err = rand.Read(b[:]); err != nil {
			return err
		}
		mine := hex.EncodeToString(b[:])
		var ch writerChallenge
		if err = c.Call(ctx, methodWriterChallenge, writerChallengeParams{mine}, &ch); err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if !hmac.Equal([]byte(ch.MAC), []byte(writerHostMAC(r.secret, r.id, mine, c.server, daemon))) {
			return &unverifiedError{"the writer couldn't show it has this home's secret"}
		}
		p := writerProof{MAC: writerProofMAC(r.secret, r.id, ch.Nonce, daemon, c.server), Daemon: daemon, Host: c.server}
		if err = c.Call(ctx, methodWriterProve, p, nil); err == nil {
			return nil
		}
		var e *Error
		if errors.As(err, &e) && e.Data.Code == CodeNotPermitted {
			return &unverifiedError{"the writer refused this daemon's proof: " + e.Message}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return fmt.Errorf("api: writer of %s: proving this is the daemon: %w", r.id, err)
}

// follow keeps the fold up to date until the writer goes. A gap here isn't worth
// mending: the mirror reads as fast as it can, so one means something is wrong, and
// connecting again starts from a clean replay.
func (r *remote) follow() {
	defer func() {
		r.drop()
		for range r.mirror.Notifications() {
		}
	}()
	for n := range r.mirror.Notifications() {
		if n.Method != noteWriterEntry {
			return
		}
		var e event.Entry
		if err := json.Unmarshal(n.Params, &e); err != nil {
			return
		}
		r.mu.Lock()
		r.fold.apply(e)
		close(r.moved)
		r.moved = make(chan struct{})
		r.mu.Unlock()
		r.changed(r.id)
	}
}

// watch hangs up once the launch process has gone, whether or not its connections have
// closed. A connection can outlive its process: a descriptor something else kept
// open, or a process stopped somewhere between the two, and then the writer would
// count as there for as long as that lasted, with what was kept for it, such as its
// browser, kept up too. The process is the one the writer named and started when it
// did, so a later process given its PID doesn't count. A writer in this process, or on
// a platform whose process table can't be read, is followed by its connections alone.
func (r *remote) watch() {
	pid := r.info.PID
	if pid <= 0 || pid == os.Getpid() {
		return
	}
	first, err := peer.Get(pid)
	if err != nil {
		return
	}
	tick := time.NewTicker(launchPoll)
	defer tick.Stop()
	for {
		select {
		case <-r.lost:
			return
		case <-tick.C:
		}
		if now, err := peer.Get(pid); err != nil || now.Start != first.Start {
			r.hangUp()
			return
		}
	}
}

// changes is closed the next time the fold moves on.
func (r *remote) changes() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.moved
}

// unread is how many messages are waiting for this session to read them.
func (r *remote) unread() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fold.mail.Len()
}

// reach waits until the mirror has seen seq.
func (r *remote) reach(ctx context.Context, seq uint64) error {
	for {
		r.mu.Lock()
		last, moved := r.fold.lastSeq, r.moved
		r.mu.Unlock()
		if last >= seq {
			return nil
		}
		select {
		case <-moved:
		case <-r.lost:
			return sessionlog.ErrClosed
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// decision waits for the answer to an approval, as the mirror sees it.
func (r *remote) decision(ctx context.Context, id event.ApprovalID) (event.ApprovalDecision, error) {
	for {
		r.mu.Lock()
		d, ok := r.fold.decided[id]
		moved := r.moved
		r.mu.Unlock()
		if ok {
			return d, nil
		}
		select {
		case <-moved:
		case <-r.lost:
			return event.ApprovalDecision{}, sessionlog.ErrClosed
		case <-ctx.Done():
			return event.ApprovalDecision{}, ctx.Err()
		}
	}
}

// drop is the writer going away. Whoever is keeping this hears it on lost.
func (r *remote) drop() {
	r.lostOnce.Do(func() { close(r.lost) })
}

// hangUp closes every connection, which ends every stream.
func (r *remote) hangUp() {
	r.drop()
	r.calls.Close()
	if r.mirror != nil {
		r.mirror.Close()
	}
	r.mu.Lock()
	streams := make([]*stream, 0, len(r.streams))
	for s := range r.streams {
		streams = append(streams, s)
	}
	r.mu.Unlock()
	for _, s := range streams {
		s.c.Close()
	}
}

func (r *remote) close() { r.hangUp() }

func (r *remote) epoch() uint64 { return r.info.Epoch }

func (r *remote) look(fn func(f *fold)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(r.fold)
}

func (r *remote) view() *fold {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fold.view()
}

// once puts an item in through the writer, which applies the guard, and then waits
// to see it, so that what the caller reads next includes what it just did.
func (r *remote) once(ctx context.Context, item event.Item, g guard) (uint64, error) {
	var out writerSeq
	if err := r.call(ctx, methodWriterSubmit, writerSubmit{item, g}, &out); err != nil {
		return 0, err
	}
	settle, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	_ = r.reach(settle, out.Seq)
	return out.Seq, nil
}

func (r *remote) call(ctx context.Context, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err := r.calls.Call(ctx, method, params, out)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: writer of %s", sessionlog.ErrLeaseHeld, r.id)
	}
	var e *Error
	if err != nil && !errors.As(err, &e) && ctx.Err() == nil {
		return fmt.Errorf("%w: writer of %s: %v", sessionlog.ErrLeaseHeld, r.id, err)
	}
	return err
}

// Submit is how anything else gets an item into the log. An item with no ID takes
// one from clientKey.
func (r *remote) Submit(ctx context.Context, clientKey string, item event.Item) (uint64, error) {
	if item.ID == "" {
		item.ID = itemIDFor(clientKey)
	}
	return r.once(ctx, item, guardNone)
}

// SetTaint records that the session has taken in untrusted content.
func (r *remote) SetTaint(ctx context.Context, t event.Taint) error {
	return r.call(ctx, methodWriterTaint, t, nil)
}

// ping asks the writer to show it can take an item. It answers within timeout or
// fails.
func (r *remote) ping(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.calls.Call(ctx, methodWriterPing, struct{}{}, nil)
}

// Subscribe follows the log on a connection of its own, so that a slow client holds
// up nobody but itself.
func (r *remote) Subscribe(ctx context.Context, from uint64) (sessionlog.Subscription, error) {
	dial, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	c, err := connect(dial, r.socket)
	if err != nil {
		return nil, fmt.Errorf("%w: writer of %s: %v", sessionlog.ErrLeaseHeld, r.id, err)
	}
	if err := r.prove(dial, c); err != nil {
		c.Close()
		return nil, err
	}
	if err := c.Call(dial, methodWriterSubscribe, writerSubscribe{from}, nil); err != nil {
		c.Close()
		return nil, err
	}
	s := &stream{c: c, entries: make(chan event.Entry)}
	r.mu.Lock()
	r.streams[s] = struct{}{}
	r.mu.Unlock()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	go func() {
		defer stop()
		s.pump(ctx)
		c.Close()
		for range c.Notifications() {
		}
		r.mu.Lock()
		delete(r.streams, s)
		r.mu.Unlock()
	}()
	return s, nil
}

// snapshot needs no help from the writer. The view stops at some seq, and the
// subscription replays from just past it, so whatever lands between the two is
// delivered and not lost.
func (r *remote) snapshot(ctx context.Context, from *uint64) (*fold, sessionlog.Subscription, uint64, error) {
	view := r.view()
	start := view.lastSeq + 1
	if from != nil {
		start = *from
	}
	sub, err := r.Subscribe(ctx, start)
	if err != nil {
		return nil, nil, 0, err
	}
	return view, sub, start, nil
}

// entries returns the log as far as the mirror has it.
func (r *remote) entries(ctx context.Context) ([]event.Entry, error) {
	var entries []event.Entry
	err := r.each(ctx, 0, func(e event.Entry) error {
		entries = append(entries, e)
		return nil
	})
	return entries, err
}

// each calls fn on the log from seq from as far as the mirror has it, an entry at a
// time, over a subscription of its own.
func (r *remote) each(ctx context.Context, from uint64, fn func(event.Entry) error) error {
	head := r.view().lastSeq
	if head == 0 || head < from {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sub, err := r.Subscribe(ctx, from)
	if err != nil {
		return err
	}
	for e := range sub.Entries() {
		if err := fn(e); err != nil {
			return err
		}
		if e.Seq >= head {
			return nil
		}
	}
	return sub.Err()
}

// stream is one subscription on a writer socket.
type stream struct {
	c       *Client
	entries chan event.Entry
	err     error
}

func (s *stream) Entries() <-chan event.Entry { return s.entries }

func (s *stream) Err() error { return s.err }

func (s *stream) pump(ctx context.Context) {
	defer close(s.entries)
	s.err = sessionlog.ErrClosed
	for n := range s.c.Notifications() {
		if n.Method == noteWriterEnd {
			var end writerEnd
			if json.Unmarshal(n.Params, &end) == nil && end.Reason == endGap {
				s.err = sessionlog.ErrGap
			}
			return
		}
		var e event.Entry
		if err := json.Unmarshal(n.Params, &e); err != nil {
			s.err = err
			return
		}
		select {
		case s.entries <- e:
		case <-ctx.Done():
			s.err = ctx.Err()
			return
		}
	}
	if ctx.Err() != nil {
		s.err = ctx.Err()
	}
}
