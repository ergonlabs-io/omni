package relay

import (
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// putFrom queues an envelope for to from from, sent from src, and returns its
// relay id and size.
func putFrom(t *testing.T, s *Store, from ID, src string, to *device, now time.Time) (ID, int, error) {
	t.Helper()
	env, rid := seal(t, to, []byte("x"), now.Add(30*time.Minute))
	h, _ := ParseHeader(env)
	_, err := s.Put(from, src, h, env, now)
	return rid, len(env), err
}

// Throwaway keys, each sending to a throwaway recipient of its own, can't take
// more of the store than their one address may.
func TestStoreCapsWhatOneSourceHasWaiting(t *testing.T) {
	limits := testLimits
	limits.MaxSourceEntries = 3
	s, err := OpenStore(dataDir(t), limits)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const src = "203.0.113.7"
	for i := range 3 {
		if _, _, err := putFrom(t, s, newDevice(t).id, src, newDevice(t), now); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	if _, _, err := putFrom(t, s, newDevice(t).id, src, newDevice(t), now); !errors.Is(err, errSourceQuota) {
		t.Fatalf("a fourth from one address: got %v, want its quota full", err)
	}
	// Another address, and what came from no known address, are unaffected.
	if _, _, err := putFrom(t, s, newDevice(t).id, "198.51.100.1", newDevice(t), now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := putFrom(t, s, newDevice(t).id, "", newDevice(t), now); err != nil {
		t.Fatal(err)
	}
	if _, n := s.SourceUsage(src); n != 3 {
		t.Fatalf("%d waiting from %s, want 3", n, src)
	}
}

// The bytes cap counts the delivery records an address's envelopes leave, so
// acking its own junk doesn't free its share; they go when the records do.
func TestSourceBytesCountDeliveryRecords(t *testing.T) {
	me := newDevice(t)
	now := time.Now()
	probe, _ := seal(t, me, []byte("x"), now.Add(time.Hour))
	size := int64(len(probe))
	limits := testLimits
	limits.DedupWindow = time.Minute
	limits.MaxQueueEntries = 2 // records past two go, oldest first
	limits.MaxSourceBytes = 2*size + TombstoneCost
	s, err := OpenStore(dataDir(t), limits)
	if err != nil {
		t.Fatal(err)
	}
	const src = "203.0.113.7"
	rid, _, err := putFrom(t, s, me.id, src, me, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := putFrom(t, s, me.id, src, me, now); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Ack(me.id, rid, now); !ok || err != nil {
		t.Fatalf("ack: %v %v", ok, err)
	}
	if b, n := s.SourceUsage(src); b != size+TombstoneCost || n != 1 {
		t.Fatalf("after an ack: %d bytes, %d waiting; want %d, 1", b, n, size+TombstoneCost)
	}
	// One envelope and one record leave room for one more envelope only.
	if _, _, err := putFrom(t, s, me.id, src, me, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := putFrom(t, s, me.id, src, me, now); !errors.Is(err, errSourceQuota) {
		t.Fatalf("got %v, want the address's bytes full", err)
	}
	// The record expires, and its share with it.
	if _, err := s.Sweep(now.Add(2 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if b, n := s.SourceUsage(src); b != 2*size || n != 2 {
		t.Fatalf("after the record expired: %d bytes, %d waiting; want %d, 2", b, n, 2*size)
	}

	// Records trimmed past max_queue_entries free their share too.
	for _, r := range s.Pending(me.id, func(ID) bool { return false }, 10) {
		if ok, err := s.Ack(me.id, r, now); !ok || err != nil {
			t.Fatalf("ack: %v %v", ok, err)
		}
	}
	for range 3 {
		putAck(t, s, me, now) // from no known address: records that push the others out
	}
	if b, n := s.SourceUsage(src); b != 0 || n != 0 {
		t.Fatalf("after its records were trimmed: %d bytes, %d waiting; want none", b, n)
	}
}

// One key sending to many recipients that list it can't take more than its own
// share, whatever address it uses.
func TestStoreCapsWhatOneSenderHasWaiting(t *testing.T) {
	limits := testLimits
	limits.MaxOutboundEntries = 2
	dir := dataDir(t)
	s, err := OpenStore(dir, limits)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	me, first := newDevice(t), newDevice(t)
	rid, _, err := putFrom(t, s, me.id, "203.0.113.7", first, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := putFrom(t, s, me.id, "198.51.100.1", newDevice(t), now); err != nil {
		t.Fatal(err)
	}
	to := newDevice(t)
	if _, _, err := putFrom(t, s, me.id, "198.51.100.2", to, now); !errors.Is(err, errOutboundQuota) {
		t.Fatalf("a third from one key: got %v, want its quota full", err)
	}
	if _, _, err := putFrom(t, s, newDevice(t).id, "198.51.100.2", to, now); err != nil {
		t.Fatalf("another key: %v", err)
	}

	// After a restart the sender's share is rebuilt from disk, which keeps its
	// id; its address isn't on disk, so it counts against no address.
	s, err = OpenStore(dir, limits)
	if err != nil {
		t.Fatal(err)
	}
	if b, n := s.SourceUsage("203.0.113.7"); b != 0 || n != 0 {
		t.Fatalf("an address's share survived a restart: %d bytes, %d waiting", b, n)
	}
	if _, n := s.OutboundUsage(me.id); n != 2 {
		t.Fatalf("%d waiting from the sender after a restart, want 2", n)
	}
	if _, _, err := putFrom(t, s, me.id, "198.51.100.2", to, now); !errors.Is(err, errOutboundQuota) {
		t.Fatalf("after a restart: got %v, want its quota full", err)
	}
	// What it has waiting going frees its share.
	if ok, err := s.Ack(first.id, rid, now); !ok || err != nil {
		t.Fatalf("ack: %v %v", ok, err)
	}
	if _, _, err := putFrom(t, s, me.id, "198.51.100.2", to, now); err != nil {
		t.Fatalf("after one was delivered: %v", err)
	}
}

// Throwaway keys from one address can't hold every allow-list; a device that
// already has its list can still change it, and one that moves takes its list's
// place with it.
func TestAllowListsAreCappedPerSource(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Origin = "wss://relay.example.com"
	cfg.MaxAllowListsPerSource = 2
	dir := dataDir(t)
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	a, err := openAllowLists(dir, cfg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	publish := func(d *device, src string) error {
		raw, err := SignAllowList(d, cfg.Origin, []ID{{1}}, now)
		if err != nil {
			t.Fatal(err)
		}
		l, err := ParseAllowList(raw)
		if err != nil {
			t.Fatal(err)
		}
		return a.publish(d.id, src, raw, l, now)
	}
	d1, d2, d3 := newDevice(t), newDevice(t), newDevice(t)
	const src = "203.0.113.7"
	if err := publish(d1, src); err != nil {
		t.Fatal(err)
	}
	if err := publish(d2, src); err != nil {
		t.Fatal(err)
	}
	if err := publish(d3, src); !errors.Is(err, errListsBySource) {
		t.Fatalf("a third list from one address: got %v, want refused", err)
	}
	if err := publish(d1, src); err != nil {
		t.Fatalf("republishing: %v", err)
	}
	if err := publish(d3, "198.51.100.1"); err != nil {
		t.Fatalf("from another address: %v", err)
	}
	// d1 moves away, and its place at the first address is free.
	if err := publish(d1, "198.51.100.1"); err != nil {
		t.Fatal(err)
	}
	d4 := newDevice(t)
	if err := publish(d4, src); err != nil {
		t.Fatalf("after a device moved: %v", err)
	}
	// After a restart the lists have no address. Their devices may still change
	// them, even from an address that is full, and they count there from then on.
	b, err := openAllowLists(dir, cfg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(b.bySource) != 0 {
		t.Fatalf("addresses survived a restart: %v", b.bySource)
	}
	reload := a
	a = b
	if err := publish(d3, src); err != nil {
		t.Fatalf("republishing a list loaded from disk: %v", err)
	}
	if a.bySource[src] != 1 {
		t.Fatalf("%d lists counted at %s, want 1", a.bySource[src], src)
	}
	a = reload
	// A list that is dropped frees its place too.
	if n := a.sweep(now.Add(cfg.Retention.D()), func(ID) bool { return false }); n != 4 {
		t.Fatalf("swept %d lists, want 4", n)
	}
	if len(a.bySource) != 0 {
		t.Fatalf("counts left after every list went: %v", a.bySource)
	}

	// Through the relay: every key here comes from 127.0.0.1.
	tr := startRelay(t, "", func(c *Config) { c.MaxAllowListsPerSource = 2 })
	refused := 0
	for range 3 {
		d := newDevice(t)
		raw, err := SignAllowList(d, tr.origin, []ID{{1}}, now)
		if err != nil {
			t.Fatal(err)
		}
		switch err := tr.dial(t, d).PublishAllowList(ctx5(t), raw); {
		case err == nil:
		case rejectCode(err) == CodeRateLimited:
			refused++
		default:
			t.Fatal(err)
		}
	}
	if refused != 1 {
		t.Fatalf("%d of three lists from one address refused, want 1", refused)
	}
}

// rawDial opens a WebSocket to the relay with a header of the test's, and reads
// the challenge, which the relay sends only to a connection it has taken.
func dialWithHeader(tr *testRelay, xff string) (*websocket.Conn, error) {
	cfg, err := websocket.NewConfig(tr.origin+Path, "http://localhost/")
	if err != nil {
		return nil, err
	}
	if xff != "" {
		cfg.Header.Set("X-Forwarded-For", xff)
	}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		return nil, err
	}
	var msg []byte
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	if err := websocket.Message.Receive(ws, &msg); err != nil || len(msg) == 0 || msg[0] != msgChallenge {
		ws.Close()
		return nil, errors.New("no challenge")
	}
	return ws, nil
}

func TestConnectionsAreCappedPerSource(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) {
		c.MaxConnectionsPerSource = 2
		c.ClientIPHeader = "X-Forwarded-For"
	})
	var held []*websocket.Conn
	t.Cleanup(func() {
		for _, ws := range held {
			ws.Close()
		}
	})
	for i := range 2 {
		ws, err := dialWithHeader(tr, "198.51.100.1")
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		held = append(held, ws)
	}
	if ws, err := dialWithHeader(tr, "198.51.100.1"); err == nil {
		ws.Close()
		t.Fatal("a third connection from one address was taken")
	}
	// The proxy on loopback is trusted by default, so another client behind it
	// is another source.
	ws, err := dialWithHeader(tr, "198.51.100.2")
	if err != nil {
		t.Fatalf("another address: %v", err)
	}
	held = append(held, ws)
	// A connection that ends frees its place.
	held[0].Close()
	waitFor(t, "the first address to have room again", func() bool {
		ws, err := dialWithHeader(tr, "198.51.100.1")
		if err != nil {
			return false
		}
		held = append(held, ws)
		return true
	})
	if !strings.Contains(string(tr.logs.Bytes()), "max_connections_per_source") {
		t.Fatal("the refusal isn't logged")
	}
}

// A client that isn't a trusted proxy can't pick its own source with the header,
// and so can't spread its connections over made-up addresses.
func TestClientIPHeaderIsIgnoredFromUntrustedPeers(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) {
		c.MaxConnectionsPerSource = 2
		c.ClientIPHeader = "X-Forwarded-For"
		c.TrustedProxies = []string{"192.0.2.0/24"} // not loopback, where the test dials from
	})
	var held []*websocket.Conn
	t.Cleanup(func() {
		for _, ws := range held {
			ws.Close()
		}
	})
	for i, fwd := range []string{"198.51.100.1", "198.51.100.2"} {
		ws, err := dialWithHeader(tr, fwd)
		if err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		held = append(held, ws)
	}
	if ws, err := dialWithHeader(tr, "198.51.100.3"); err == nil {
		ws.Close()
		t.Fatal("a header from an untrusted peer made another source")
	}
}

// Keys cost nothing, so what everyone at one address sends together is limited
// as well as what each device sends.
func TestSourceRateLimitsEveryKeyTogether(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) {
		c.RatePerSecond, c.RateBurst = 0.001, 2
		c.SourceRatePerSecond, c.SourceRateBurst = 0.001, 4
	})
	a := tr.dial(t, newDevice(t)) // a token
	b := tr.dial(t, newDevice(t)) // a token
	for i := range 2 {
		if _, err := a.MailboxPut(ctx5(t), ID{byte(i + 1)}, []byte("x")); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	// b has its own tokens, but its address has none left.
	if _, err := b.MailboxPut(ctx5(t), ID{9}, []byte("x")); rejectCode(err) != CodeRateLimited {
		t.Fatalf("got %v, want rate limited by the address", err)
	}
	if _, err := dialWithHeader(tr, ""); err == nil {
		t.Fatal("a connection past the address's rate was taken")
	}
}

// A device that asks and doesn't read can make the relay hold only so much for
// it before it is hung up on.
func TestRepliesWaitingAreCappedInBytes(t *testing.T) {
	got := make(chan *websocket.Conn, 1)
	hold := make(chan struct{})
	srv := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		got <- ws
		<-hold
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(hold) })
	client, err := websocket.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), "", "http://localhost/")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	ws := <-got

	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	c := &conn{s: s, ws: ws, out: make(chan []byte, outboundFrames), done: make(chan struct{})}
	closed := func() bool {
		select {
		case <-c.done:
			return true
		default:
			return false
		}
	}
	// One reply bigger than the cap goes, when nothing is ahead of it.
	c.reply(make([]byte, 2*outboundBytes))
	if closed() {
		t.Fatal("hung up on one big reply")
	}
	<-c.out
	c.outBytes.Add(-2 * outboundBytes) // as the writer does once it is out
	const size = 64 << 10
	for i := range outboundBytes / size {
		c.reply(make([]byte, size))
		if closed() {
			t.Fatalf("hung up after %d replies, within the cap", i+1)
		}
	}
	c.reply(make([]byte, size))
	if !closed() {
		t.Fatal("not hung up past the cap")
	}
	if c.outBytes.Load() != outboundBytes {
		t.Fatalf("%d bytes counted waiting, want %d", c.outBytes.Load(), outboundBytes)
	}
}

func TestFittedKeepsSharesWithinTheirWholes(t *testing.T) {
	c := DefaultConfig()
	c.MaxConnections = 10
	c.MaxStoreBytes = 128 << 20
	c.MaxAllowLists = 5
	c.RatePerSecond, c.RateBurst = 500, 5000
	f := c.fitted()
	if f.MaxConnectionsPerSource != 10 || f.MaxSourceBytes != 64<<20 || f.MaxOutboundBytes != 64<<20 ||
		f.MaxAllowListsPerSource != 5 || f.SourceRatePerSecond != 500 || f.SourceRateBurst != 5000 {
		t.Fatalf("fitted: %+v", f)
	}
	c = DefaultConfig()
	c.MaxSenderBytes, c.MaxSenderEntries = 32<<20, 32768
	c.MaxQueueEntries = 32768
	if f := c.fitted(); f.MaxOutboundBytes != 64<<20 || f.MaxOutboundEntries != 32768 || f.MaxSourceEntries != 65536 {
		t.Fatalf("fitted: %+v", f)
	}
	c = DefaultConfig()
	c.MaxSenderBytes, c.MaxQueueBytes = 128<<20, 128<<20
	if f := c.fitted(); f.MaxOutboundBytes != 128<<20 || f.MaxSourceBytes != 128<<20 {
		t.Fatalf("fitted: %+v", f)
	}
}
