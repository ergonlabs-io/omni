package relay

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock is the relay's clock for expiry and retention.
type fakeClock struct{ ns atomic.Int64 }

func newClock() *fakeClock {
	c := &fakeClock{}
	c.ns.Store(time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}
func (c *fakeClock) Now() time.Time          { return time.Unix(0, c.ns.Load()) }
func (c *fakeClock) Advance(d time.Duration) { c.ns.Add(int64(d)) }

// syncBuffer is a log the test can read while the relay writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

type testRelay struct {
	*Server
	origin string
	dir    string
	clock  *fakeClock
	logs   *syncBuffer
	stop   func()
}

// startRelay runs a relay on a loopback port over plain ws://, with its data in
// dir (a new one if empty).
func startRelay(t *testing.T, dir string, edit func(*Config)) *testRelay {
	t.Helper()
	if dir == "" {
		dir = dataDir(t)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "ws://" + ln.Addr().String()
	cfg.InsecureWS = true
	cfg.DataDir = dir
	cfg.SweepInterval = Duration(time.Hour) // tests sweep by hand
	// Most tests are about routing, not allow-lists: their devices take envelopes
	// from anyone until they publish a list. allow_test.go turns this back on.
	cfg.RequireAllowLists = false
	if edit != nil {
		edit(&cfg)
		// A test that shrinks a queue shrinks one sender's share of it with it,
		// unless it set that itself.
		cfg.MaxSenderEntries = min(cfg.MaxSenderEntries, cfg.MaxQueueEntries)
		cfg.MaxSenderBytes = min(cfg.MaxSenderBytes, cfg.MaxQueueBytes)
	}
	clock := newClock()
	logs := &syncBuffer{}
	srv, err := New(cfg, WithClock(clock.Now), WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
	if err != nil {
		ln.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	tr := &testRelay{Server: srv, origin: cfg.Origin, dir: dir, clock: clock, logs: logs}
	var once sync.Once
	tr.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("relay: %v", err)
			}
		})
	}
	t.Cleanup(tr.stop)
	return tr
}

// device is a fake device: an Ed25519 identity key for the relay, and an
// ML-KEM-768 + X25519 key that envelopes are sealed to.
type device struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
	kem  hpke.PrivateKey
	id   ID
}

func newDevice(t testing.TB) *device {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kem, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return &device{pub: pub, priv: priv, kem: kem, id: DeviceID(pub)}
}

func (d *device) Public() ed25519.PublicKey { return d.pub }
func (d *device) Sign(m []byte) []byte      { return ed25519.Sign(d.priv, m) }

func (tr *testRelay) dial(t *testing.T, d *device) *Client {
	t.Helper()
	c, err := Dial(context.Background(), tr.origin, d, DialOptions{AllowInsecure: true, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

var hpkeInfo = []byte("omni relay test")

// seal makes an envelope for to the way a device would: suite 0x0002, HPKE with
// ML-KEM-768 + X25519 to the recipient's key, with the outer header as associated
// data. It stands in for peerproto's sealing, which the relay must not need to know.
func seal(t testing.TB, to *device, plaintext []byte, expires time.Time) ([]byte, ID) {
	t.Helper()
	enc, sender, err := hpke.NewSender(to.kem.PublicKey(), hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), hpkeInfo)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := EncLen(SuiteHybrid); len(enc) != n {
		t.Fatalf("hpke enc is %d bytes, suite 0x0002 says %d", len(enc), n)
	}
	h := Header{Version: HeaderVersion, Suite: SuiteHybrid, To: to.id, Expires: uint32(expires.Unix()), Enc: enc}
	rand.Read(h.RelayID[:])
	rand.Read(h.ToKeyID[:])
	hdr := AppendHeader(nil, h)
	ct, err := sender.Seal(hdr, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	return append(hdr, ct...), h.RelayID
}

// open is the recipient's side of seal.
func open(t *testing.T, d *device, env []byte) []byte {
	t.Helper()
	h, err := ParseHeader(env)
	if err != nil {
		t.Fatal(err)
	}
	r, err := hpke.NewRecipient(h.Enc, d.kem, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), hpkeInfo)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := r.Open(env[:h.Len()], env[h.Len():])
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return pt
}

func receive(t *testing.T, c *Client) []byte {
	t.Helper()
	select {
	case env := <-c.Deliveries():
		return env
	case <-c.Done():
		t.Fatalf("connection ended: %v", c.Err())
	case <-time.After(5 * time.Second):
		t.Fatal("nothing delivered")
	}
	return nil
}

func expectNothing(t *testing.T, c *Client, wait time.Duration) {
	t.Helper()
	select {
	case env := <-c.Deliveries():
		h, _ := ParseHeader(env)
		t.Fatalf("delivered %s, want nothing", h.RelayID)
	case <-time.After(wait):
	}
}

func rejectCode(err error) Code {
	var re *RejectError
	if errors.As(err, &re) {
		return re.Code
	}
	return 0
}

// waitFor polls cond, for state another goroutine changes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}

// dataDir is a place for a relay to make its data directory.
func dataDir(t *testing.T) string { return filepath.Join(t.TempDir(), "data") }

func ctx5(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}
