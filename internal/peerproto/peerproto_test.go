package peerproto

import (
	"bytes"
	"crypto/hpke"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

var t0 = time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// device is one omni install in a fake home: its keys, a sender and a receiver.
type device struct {
	name      identity.DeviceID
	home      string
	key       *identity.Key
	envelopes *identity.Envelopes
	peers     *PinnedPeers
	sender    *Sender
	recv      *Receiver
	clock     *clock
	logs      *bytes.Buffer
}

func newDevice(t testing.TB, name string, c *clock) *device {
	t.Helper()
	home := filepath.Join(t.TempDir(), "omni")
	key, err := identity.DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	envs, err := identity.OpenEnvelopes(home)
	if err != nil {
		t.Fatal(err)
	}
	d := &device{name: identity.DeviceID(name), home: home, key: key, envelopes: envs, peers: NewPinnedPeers(), clock: c, logs: &bytes.Buffer{}}
	d.peers.clock = c.now
	d.sender = d.newSender(t, NewMemoryCounter())
	d.recv = &Receiver{
		Identity: key, Device: d.name, Keys: envs, Peers: d.peers, State: NewMemoryReplay(),
		Log: slog.New(slog.NewTextHandler(d.logs, nil)), Now: c.now,
	}
	return d
}

func (d *device) newSender(t testing.TB, c Counter) *Sender {
	t.Helper()
	s, err := NewSender(d.key, d.name, c)
	if err != nil {
		t.Fatal(err)
	}
	s.now = d.clock.now
	return s
}

func (d *device) bundle(t testing.TB) identity.Bundle {
	t.Helper()
	k, err := d.envelopes.Current(d.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	b, err := identity.NewBundle(d.key, d.name, k)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pin has each device pin the other.
func pin(t testing.TB, a, b *device) {
	t.Helper()
	if err := a.peers.Pin(b.name, b.key.Public()); err != nil {
		t.Fatal(err)
	}
	if err := b.peers.Pin(a.name, a.key.Public()); err != nil {
		t.Fatal(err)
	}
}

func (d *device) to(t testing.TB, r *device) Recipient {
	return Recipient{Identity: r.key.Public(), Bundle: r.bundle(t)}
}

func seal(t testing.TB, s *Sender, r Recipient, m Message) Sealed {
	t.Helper()
	if m.Type == "" {
		m.Type = "note"
	}
	out, err := s.Seal(r, m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func pair2(t testing.TB) (*device, *device, *clock) {
	c := &clock{t: t0}
	a, b := newDevice(t, "priya-mac", c), newDevice(t, "priya-box", c)
	pin(t, a, b)
	return a, b, c
}

func TestARoundTripDeliversWhatWasSent(t *testing.T) {
	a, b, c := pair2(t)
	ch := [32]byte{1, 2, 3}
	for _, m := range []Message{
		{Type: "note", Body: []byte("hello")},
		{Type: "note", Body: nil},
		{Type: "chan.msg", Body: bytes.Repeat([]byte("x"), 5000), Stream: ChannelStream(ch)},
		{Type: "big", Body: bytes.Repeat([]byte{7}, 300_000)},
	} {
		sealed := seal(t, a.sender, a.to(t, b), m)
		got, err := b.recv.Open(sealed.Envelope)
		if err != nil {
			t.Fatal(err)
		}
		if got.FromDevice != a.name || !got.FromIdentity.Equal(a.key.Public()) || got.Type != m.Type ||
			!bytes.Equal(got.Body, m.Body) || got.MsgID != sealed.MsgID || got.Seq != sealed.Seq ||
			got.Stream.String() != m.Stream.String() || !got.SentAt.Equal(c.now()) || got.RelayID != sealed.RelayID {
			t.Errorf("got %+v", got)
		}
		// The size gives away only its bucket.
		inner := len(sealed.Envelope) - hl - tagLen
		if bucket(inner) != inner {
			t.Errorf("an inner message of %d bytes is off its bucket", inner)
		}
	}
	// Each envelope has its own encapsulated key and relay id, so none is reused.
	x, y := seal(t, a.sender, a.to(t, b), Message{Body: []byte("same")}), seal(t, a.sender, a.to(t, b), Message{Body: []byte("same")})
	ox, _, _ := ParseOuter(x.Envelope)
	oy, _, _ := ParseOuter(y.Envelope)
	if bytes.Equal(ox.Enc, oy.Enc) || ox.RelayID == oy.RelayID || bytes.Equal(x.Envelope[hl:], y.Envelope[hl:]) {
		t.Error("two envelopes share an HPKE context")
	}
}

func TestBuckets(t *testing.T) {
	for n, want := range map[int]int{1: 256, 256: 256, 257: 512, 4096: 4096, 4097: 8192, 8192: 8192, 70000: 131072} {
		if got := bucket(n); got != want {
			t.Errorf("bucket(%d) = %d, want %d", n, got, want)
		}
	}
	a, b, _ := pair2(t)
	if _, err := a.sender.Seal(a.to(t, b), Message{Type: "x", Body: make([]byte, MaxInner)}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("got %v", err)
	}
}

// The outer header is exactly the layout the relay reads: these offsets are the
// contract with internal/relay.
func TestTheOuterHeaderLayout(t *testing.T) {
	a, b, c := pair2(t)
	s := seal(t, a.sender, a.to(t, b), Message{Body: []byte("hi")})
	env := s.Envelope
	bundle := b.bundle(t)
	if n, _ := EncLen(SuiteXWing); hl != 47+n || n != 1120 || env[0] != 1 || binary.BigEndian.Uint16(env[1:3]) != 0x0002 {
		t.Fatalf("version/suite: % x", env[:3])
	}
	to := ToFor(b.key.Public())
	if !bytes.Equal(env[3:19], to[:]) || !bytes.Equal(env[19:27], bundle.KeyID[:]) || !bytes.Equal(env[27:43], s.RelayID[:]) {
		t.Error("to, to_key_id or relay_id isn't where it belongs")
	}
	if got := binary.BigEndian.Uint32(env[43:47]); got != uint32(c.now().Add(identity.Retention).Unix()) {
		t.Errorf("expires = %d", got)
	}
	o, ct, err := ParseOuter(env)
	if err != nil || !bytes.Equal(o.Append(nil), env[:hl]) || !bytes.Equal(ct, env[hl:]) {
		t.Errorf("ParseOuter: %v", err)
	}
	if bytes.Contains(env, []byte(a.name)) || bytes.Contains(env, a.key.Public()) {
		t.Error("the envelope names its sender in the clear")
	}
}

func refused(t *testing.T, r *Receiver, env []byte, want ...error) {
	t.Helper()
	got, err := r.Open(env)
	if got != nil {
		t.Errorf("delivered %+v", got)
	}
	for _, w := range want {
		if errors.Is(err, w) {
			return
		}
	}
	t.Errorf("got %v, want one of %v", err, want)
}

func TestTamperingWithAnyHeaderFieldOrTheCiphertextIsRefused(t *testing.T) {
	a, b, c := pair2(t)
	good := seal(t, a.sender, a.to(t, b), Message{Body: []byte("secret body")}).Envelope
	fields := []struct {
		name   string
		lo, hi int
		want   []error
	}{
		{"version", 0, 1, []error{ErrMalformed, ErrNewerVersion}},
		{"suite", 1, 3, []error{ErrUnknownSuite}},
		{"to", 3, 19, []error{ErrNotForMe}},
		{"to_key_id", 19, 27, []error{ErrUnknownKeyID}},
		{"relay_id", 27, 43, []error{ErrDecrypt}},
		{"expires", 43, 47, []error{ErrDecrypt, ErrExpired}},
		{"enc", 47, hl, []error{ErrDecrypt}},
	}
	for _, f := range fields {
		for i := f.lo; i < f.hi; i++ {
			for _, bit := range []byte{0x01, 0x80} {
				env := bytes.Clone(good)
				env[i] ^= bit
				refused(t, b.recv, env, f.want...)
			}
		}
	}
	for _, i := range []int{hl, hl + 1, len(good) / 2, len(good) - 17, len(good) - 1} {
		env := bytes.Clone(good)
		env[i] ^= 0x40
		refused(t, b.recv, env, ErrDecrypt)
	}
	refused(t, b.recv, good[:len(good)-1], ErrDecrypt)
	refused(t, b.recv, append(bytes.Clone(good), 0), ErrDecrypt)
	refused(t, b.recv, good[:hl+tagLen-1], ErrMalformed)
	// Untouched, it still opens: none of the above burned its seq.
	if _, err := b.recv.Open(good); err != nil {
		t.Fatal(err)
	}
	// An expired envelope is refused before anything else is looked at.
	late := seal(t, a.sender, a.to(t, b), Message{Body: []byte("x"), TTL: time.Hour}).Envelope
	c.add(time.Hour + time.Second)
	refused(t, b.recv, late, ErrExpired)
	if strings.Contains(b.logs.String(), "secret body") {
		t.Error("a refusal logged the plaintext")
	}
	if n := strings.Count(b.logs.String(), "peer envelope refused"); n < 100 {
		t.Errorf("%d refusals logged", n)
	}
}

func TestABadSignatureIsRefused(t *testing.T) {
	a, b, _ := pair2(t)
	a.sender.tamper = &tamper{sig: func(sig []byte) []byte { sig = bytes.Clone(sig); sig[3] ^= 1; return sig }}
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrBadSignature)

	// Signed by someone else's key, claiming to be a.
	mallory := newDevice(t, "mallory-box", a.clock)
	mallory.sender.device = a.name
	mallory.sender.tamper = &tamper{before: func(_ *Outer, in *inner) { in.fromFP = identity.IdentityHash(a.key.Public()) }}
	refused(t, b.recv, seal(t, mallory.sender, mallory.to(t, b), Message{Body: []byte("x")}).Envelope, ErrBadSignature)

	// A signed message whose inner to names another device.
	a.sender.tamper = &tamper{before: func(_ *Outer, in *inner) { in.to[0] ^= 1 }}
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrMisaddressed)
}

func TestAnEnvelopeForAnotherDeviceIsRefused(t *testing.T) {
	a, b, c := pair2(t)
	other := newDevice(t, "sam-mac", c)
	pin(t, a, other)
	env := seal(t, a.sender, a.to(t, b), Message{Body: []byte("for b")}).Envelope
	refused(t, other.recv, env, ErrNotForMe)
	// Sealing to one device's identity with another's bundle is refused up front.
	if _, err := a.sender.Seal(Recipient{Identity: b.key.Public(), Bundle: other.bundle(t)}, Message{Type: "x"}); !errors.Is(err, ErrBadRecipient) {
		t.Errorf("got %v", err)
	}
}

// b decrypts what a sent it and seals the same signed inner message to c: c can't be
// fooled into thinking a wrote to it.
func TestForwardingADecryptedMessageToSomeoneElseIsRefused(t *testing.T) {
	a, b, c := pair2(t)
	carol := newDevice(t, "carol-mac", c)
	pin(t, a, carol)
	pin(t, b, carol)
	env := seal(t, a.sender, a.to(t, b), Message{Body: []byte("for b only")}).Envelope
	o, ct, _ := ParseOuter(env)
	key, _ := b.envelopes.Lookup(o.ToKeyID)
	priv, _ := key.HPKE()
	ctx, err := hpke.NewRecipient(o.Enc, priv, kdf, aead, o.info())
	if err != nil {
		t.Fatal(err)
	}
	plain, err := ctx.Open(env[:hl], ct)
	if err != nil {
		t.Fatal(err)
	}
	cb := carol.bundle(t)
	pub, _ := kem.NewPublicKey(cb.KEMPub)
	o2 := o
	o2.To, o2.ToKeyID = ToFor(carol.key.Public()), cb.KeyID
	enc, sctx, err := hpke.NewSender(pub, kdf, aead, o2.info())
	if err != nil {
		t.Fatal(err)
	}
	o2.Enc = enc
	header := o2.Append(nil)
	ct2, _ := sctx.Seal(header, plain)
	refused(t, carol.recv, append(header, ct2...), ErrBadSignature)
}

func TestSendersMustBePinnedAndUnrevoked(t *testing.T) {
	a, b, c := pair2(t)
	stranger := newDevice(t, "eve-mac", c)
	stranger.peers.Pin(b.name, b.key.Public())
	refused(t, b.recv, seal(t, stranger.sender, stranger.to(t, b), Message{Body: []byte("x")}).Envelope, ErrUnknownSender)

	// Pinned under another device id.
	a.sender.device = "priya-other"
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrUnknownSender)
	a.sender.device = a.name

	if err := b.peers.Revoke(identity.IdentityHash(a.key.Public())); err != nil {
		t.Fatal(err)
	}
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrRevoked)
}

func TestTheSendTimeMustBeInRange(t *testing.T) {
	a, b, c := pair2(t)
	ahead := &clock{t: c.now().Add(identity.ClockSkew + time.Minute)}
	a.sender.now = ahead.now
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrClock)
	ahead.t = c.now().Add(identity.ClockSkew - time.Second)
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope); err != nil {
		t.Errorf("a clock within the skew: %v", err)
	}
	// An expiry later than the send time and the retention, though signed.
	a.sender.now = c.now
	a.sender.tamper = &tamper{before: func(o *Outer, _ *inner) { o.Expires += 3600 }}
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrMalformed)
}

func TestAReplayIsRefusedAndADuplicateIsDeliveredOnce(t *testing.T) {
	a, b, _ := pair2(t)
	first := seal(t, a.sender, a.to(t, b), Message{Body: []byte("once")})
	if _, err := b.recv.Open(first.Envelope); err != nil {
		t.Fatal(err)
	}
	refused(t, b.recv, first.Envelope, ErrReplay)
	// A retry is sealed again with the same id: a new envelope, a new seq.
	retry := seal(t, a.sender, a.to(t, b), Message{Body: []byte("once"), MsgID: first.MsgID})
	if retry.Seq == first.Seq {
		t.Fatal("the retry reused a seq")
	}
	refused(t, b.recv, retry.Envelope, ErrDuplicate)
	refused(t, b.recv, retry.Envelope, ErrReplay)
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("next")}).Envelope); err != nil {
		t.Errorf("the next message: %v", err)
	}
}

func TestTheWindowTakesReorderingAndRefusesWhatFellBelowIt(t *testing.T) {
	var w window
	id := func(s uint64) MsgID { return MsgID{byte(s), byte(s >> 8)} }
	order := []uint64{5, 3, 4, 1, 2, 2000, 977, 976, 1500}
	want := []windowVerdict{fresh, fresh, fresh, fresh, fresh, fresh, fresh, below, fresh}
	for i, s := range order {
		if got := w.check(s); got != want[i] {
			t.Errorf("seq %d: got %d want %d", s, got, want[i])
		}
		if want[i] == fresh {
			w.mark(s, id(s))
		}
	}
	for _, s := range []uint64{2000, 977, 1500} {
		if w.check(s) != seen {
			t.Errorf("seq %d isn't seen", s)
		}
	}
	// Marks commute: the same set in another order is the same window.
	var v window
	for _, s := range []uint64{1500, 977, 2000, 1, 2, 3, 4, 5} {
		v.mark(s, id(s))
	}
	if v.high != w.high || v.bits != w.bits {
		t.Error("marks don't commute")
	}
}

// Traffic queued for a week, across an envelope key rotation, arriving out of order:
// all of it is delivered once, a replay of any of it is refused after a restart, and
// a new identity key on the sender starts a new stream.
func TestAWeekOfQueuedTrafficSurvivesReorderingRestartsAndRotation(t *testing.T) {
	noSync(t)
	a, b, c := pair2(t)
	fr, err := OpenFileReplay(b.home)
	if err != nil {
		t.Fatal(err)
	}
	b.recv.State = fr
	fc, err := OpenFileCounter(a.home)
	if err != nil {
		t.Fatal(err)
	}
	a.sender = a.newSender(t, fc)

	const perDay, days = 300, 7
	var queued []Sealed
	// b's first key is from four days before, so it rotates mid-week.
	c.t = t0.Add(-4 * 24 * time.Hour)
	bundles := []identity.Bundle{b.bundle(t)}
	c.t = t0
	for day := range days {
		bundles = append(bundles, b.bundle(t)) // b rotates its envelope key weekly
		for range perDay {
			bundle, _ := identity.NewestValid(bundles, c.now())
			queued = append(queued, seal(t, a.sender, Recipient{b.key.Public(), bundle}, Message{Body: fmt.Appendf(nil, "day %d", day)}))
			c.add(24 * time.Hour / perDay)
		}
	}
	// All of it is delivered at the last moment before the oldest expires.
	c.t = t0.Add(days * 24 * time.Hour)
	keys, _ := b.envelopes.All()
	if len(keys) < 2 {
		t.Fatalf("the week saw %d envelope keys", len(keys))
	}
	// Reorder within blocks narrower than the window.
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < len(queued); i += 900 {
		blk := queued[i:min(i+900, len(queued))]
		rng.Shuffle(len(blk), func(x, y int) { blk[x], blk[y] = blk[y], blk[x] })
	}
	delivered := map[MsgID]bool{}
	for _, s := range queued {
		if now := c.now(); now.After(s.Expires) {
			continue
		}
		d, err := b.recv.Open(s.Envelope)
		if err != nil {
			t.Fatalf("seq %d: %v", s.Seq, err)
		}
		delivered[d.MsgID] = true
	}
	if len(delivered) != perDay*days {
		t.Fatalf("delivered %d", len(delivered))
	}
	// A restart: the journal, compacted on the way, still knows all of it.
	fr.Close()
	if fr, err = OpenFileReplay(b.home); err != nil {
		t.Fatal(err)
	}
	b.recv.State = fr
	defer fr.Close()
	for i, s := range queued {
		if i%7 == 0 && !c.now().After(s.Expires) {
			refused(t, b.recv, s.Envelope, ErrReplay)
		}
	}
	// A new identity key on the sender starts at seq 1 again.
	oldKey := a.key
	_, next, err := identity.RotateDeviceKey(a.home, c.now())
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := identity.Rotations(a.home)
	st, ok, err := rs[len(rs)-1].Statement()
	if err != nil || !ok {
		t.Fatalf("no succession statement: %v", err)
	}
	// What the old key sent just before is still taken after the re-pin.
	inFlight := seal(t, a.sender, a.to(t, b), Message{Body: []byte("in flight")})
	if err := b.recv.Repin(st); err != nil {
		t.Fatal(err)
	}
	if _, err := b.recv.Open(inFlight.Envelope); err != nil {
		t.Errorf("in flight from the old key: %v", err)
	}
	c.add(identity.ClockSkew + time.Second)
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("late")}).Envelope, ErrRevoked)
	a.key = next
	a.sender = a.newSender(t, fc)
	first := seal(t, a.sender, a.to(t, b), Message{Body: []byte("new key")})
	if first.Seq != 1 {
		t.Errorf("the new key's stream starts at %d", first.Seq)
	}
	if d, err := b.recv.Open(first.Envelope); err != nil || !d.FromIdentity.Equal(next.Public()) {
		t.Errorf("from the new key: %v", err)
	}
	if oldKey.Public().Equal(next.Public()) {
		t.Fatal("no rotation")
	}
}

func TestEnvelopeKeysAreKeptUntilNothingSealedToThemCanArriveThenDeleted(t *testing.T) {
	a, b, c := pair2(t)
	first := b.bundle(t)
	c.add(identity.EnvelopeKeyRotation)
	second := b.bundle(t)
	if first.KeyID == second.KeyID {
		t.Fatal("no weekly rotation")
	}
	// The last moment a sender may still use the first bundle, with the longest TTL.
	c.t = first.NotAfter.Add(-time.Second)
	if got, _ := identity.NewestValid([]identity.Bundle{first, second}, c.now()); got.KeyID != second.KeyID {
		t.Error("senders don't take the newest valid bundle")
	}
	last := seal(t, a.sender, Recipient{b.key.Public(), first}, Message{Body: []byte("last")})
	c.t = last.Expires
	if gone, err := b.envelopes.Prune(c.now()); err != nil || len(gone) != 0 {
		t.Fatalf("pruned %v %v while an envelope to it could arrive", gone, err)
	}
	if _, err := b.recv.Open(last.Envelope); err != nil {
		t.Fatalf("the last envelope to the old key: %v", err)
	}
	k, _ := b.envelopes.Lookup(first.KeyID)
	c.t = k.Keep().Add(time.Second)
	gone, err := b.envelopes.Prune(c.now())
	if err != nil || len(gone) != 1 || gone[0] != first.KeyID {
		t.Fatalf("pruned %v %v", gone, err)
	}
	if _, err := b.envelopes.Lookup(first.KeyID); !errors.Is(err, identity.ErrUnknownEnvelopeKey) {
		t.Errorf("the old key is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(identity.KeyDir(b.home), "envelope", first.KeyID.String()+".key")); !os.IsNotExist(err) {
		t.Errorf("its file is still there: %v", err)
	}
	// The newest key is never pruned, however old.
	c.add(365 * 24 * time.Hour)
	if gone, _ := b.envelopes.Prune(c.now()); len(gone) != 0 {
		t.Error("pruned the only key")
	}
}

func TestAnUnknownKeyIsAnsweredWithTheCurrentBundle(t *testing.T) {
	a, b, c := pair2(t)
	old := b.bundle(t)
	env := seal(t, a.sender, Recipient{b.key.Public(), old}, Message{Body: []byte("x")})
	c.add(identity.EnvelopeKeyRotation)
	current := b.bundle(t)
	if err := os.Remove(filepath.Join(identity.KeyDir(b.home), "envelope", old.KeyID.String()+".key")); err != nil {
		t.Fatal(err)
	}
	_, err := b.recv.Open(env.Envelope)
	var unknown *UnknownKeyError
	if !errors.As(err, &unknown) || !errors.Is(err, ErrUnknownKeyID) || unknown.RelayID != env.RelayID || unknown.Nack == nil {
		t.Fatalf("got %v", err)
	}
	n, err := ParseNack(unknown.Nack, b.key.Public())
	if err != nil || n.RelayID != env.RelayID || n.Bundle.KeyID != current.KeyID {
		t.Fatalf("nack: %+v %v", n, err)
	}
	if _, err := ParseNack(unknown.Nack, a.key.Public()); !errors.Is(err, ErrBadSignature) {
		t.Errorf("a NACK checks against any key: %v", err)
	}
	bad := bytes.Clone(unknown.Nack)
	bad[20] ^= 1
	if _, err := ParseNack(bad, b.key.Public()); err == nil {
		t.Error("a tampered NACK verifies")
	}
	// Sealed again to the bundle from the NACK, it is delivered.
	if _, err := b.recv.Open(seal(t, a.sender, Recipient{b.key.Public(), n.Bundle}, Message{Body: []byte("x")}).Envelope); err != nil {
		t.Error(err)
	}
}

// copyHome copies an omni home, keeping modes, as restoring a backup would.
func copyHome(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.Walk(from, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		dst := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestARestoredBackupRunningBesideItsOriginalIsDetected(t *testing.T) {
	noSync(t)
	a, b, _ := pair2(t)
	fr, err := OpenFileReplay(b.home)
	if err != nil {
		t.Fatal(err)
	}
	defer fr.Close()
	b.recv.State = fr
	fc, _ := OpenFileCounter(a.home)
	a.sender = a.newSender(t, fc)
	send := func(s *Sender, n int) {
		t.Helper()
		for range n {
			if _, err := b.recv.Open(seal(t, s, a.to(t, b), Message{Body: []byte("x")}).Envelope); err != nil {
				t.Fatal(err)
			}
		}
	}
	send(a.sender, 500)
	backup := filepath.Join(t.TempDir(), "restored")
	copyHome(t, a.home, backup)

	// A restart of the original is no clone, even with its last run's messages
	// arriving late.
	late := seal(t, a.sender, a.to(t, b), Message{Body: []byte("late")})
	fc.Close()
	fc2, err := OpenFileCounter(a.home)
	if err != nil {
		t.Fatal(err)
	}
	a.sender = a.newSender(t, fc2)
	send(a.sender, 10)
	if _, err := b.recv.Open(late.Envelope); err != nil {
		t.Fatalf("a late message from the run before: %v", err)
	}

	// The restored copy has the same key and the counter as it was at the backup.
	clonedCounter, _ := OpenFileCounter(backup)
	clone := a.newSender(t, clonedCounter)
	var err2 error
	for range 2000 {
		if _, err2 = b.recv.Open(seal(t, clone, a.to(t, b), Message{Body: []byte("from the copy")}).Envelope); err2 != nil {
			break
		}
		if _, err2 = b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("from the original")}).Envelope); err2 != nil {
			break
		}
	}
	if !errors.Is(err2, ErrClonedIdentity) {
		t.Fatalf("got %v", err2)
	}
	// From then on, nothing from that key is taken, from either copy, after a
	// restart too, and its succession statements aren't either.
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrClonedIdentity)
	fr.Close()
	fr2, _ := OpenFileReplay(b.home)
	defer fr2.Close()
	b.recv.State = fr2
	refused(t, b.recv, seal(t, clone, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrClonedIdentity)
	next, _ := identity.GenerateKey()
	if err := b.recv.Repin(identity.NewSuccession(a.key, next, a.clock.now())); !errors.Is(err, ErrClonedIdentity) {
		t.Errorf("repin from a cloned key: %v", err)
	}
}

// A copy of a running process, as a VM snapshot makes, shares even its epoch: the
// same seq carrying two messages gives it away.
func TestOneSeqCarryingTwoMessagesIsAClone(t *testing.T) {
	a, b, _ := pair2(t)
	counter := NewMemoryCounter()
	a.sender = a.newSender(t, counter)
	twin := *a.sender
	twinCounter := NewMemoryCounter()
	twinCounter.epoch = counter.epoch
	twin.counter = twinCounter
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("one")}).Envelope); err != nil {
		t.Fatal(err)
	}
	refused(t, b.recv, seal(t, &twin, a.to(t, b), Message{Body: []byte("two")}).Envelope, ErrClonedIdentity)
}

func TestFileStateIsPrivateAndCountersNeverRepeat(t *testing.T) {
	a, b, _ := pair2(t)
	fc, _ := OpenFileCounter(a.home)
	fc.block = 3
	p := Pair{From: [32]byte{1}, To: [32]byte{2}}
	var got []uint64
	for range 4 {
		n, _ := fc.Next(p)
		got = append(got, n)
	}
	// While it is open, no second counter can be: it would repeat numbers.
	if _, err := OpenFileCounter(a.home); !errors.Is(err, identity.ErrInUse) {
		t.Fatalf("a second counter: %v", err)
	}
	// A crash: a new counter on the same files starts past the reserved block.
	fc.Close()
	if _, err := fc.Next(p); err == nil {
		t.Error("a closed counter handed out a number")
	}
	fc2, err := OpenFileCounter(a.home)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := fc2.Next(p)
	if fmt.Sprint(got) != "[1 2 3 4]" || n != 7 {
		t.Errorf("got %v then %d", got, n)
	}
	fc2.Close()
	fr, _ := OpenFileReplay(b.home)
	b.recv.State = fr
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope); err != nil {
		t.Fatal(err)
	}
	fr.Close()
	pp, _ := OpenPinnedPeers(b.home)
	pp.Pin(a.name, a.key.Public())
	for _, home := range []string{a.home, b.home} {
		dir := filepath.Join(identity.KeyDir(home), "peers")
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", dir, info.Mode(), err)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) == 0 {
			t.Errorf("%s is empty", dir)
		}
		for _, e := range entries {
			info, _ := e.Info()
			if info.Mode().Perm() != 0o600 || strings.HasPrefix(e.Name(), "tmp-") {
				t.Errorf("%s is %04o", e.Name(), info.Mode().Perm())
			}
		}
	}
	// Pinned peers last.
	again, err := OpenPinnedPeers(b.home)
	if peer, ok, _ := again.Lookup(identity.IdentityHash(a.key.Public())); err != nil || !ok || peer.Device != a.name {
		t.Errorf("pinned peer didn't last: %v", err)
	}
	// A counter someone loosened is refused, rather than trusted.
	name := filepath.Join(identity.KeyDir(a.home), "peers", counterName(p))
	if err := os.Chmod(name, 0o644); err != nil {
		t.Fatal(err)
	}
	fc3, _ := OpenFileCounter(a.home)
	if _, err := fc3.Next(p); !errors.Is(err, identity.ErrUnsafeKey) {
		t.Errorf("a loose counter: %v", err)
	}
}

func TestATornJournalTailIsDroppedAndDamageIsRefused(t *testing.T) {
	a, b, _ := pair2(t)
	fr, _ := OpenFileReplay(b.home)
	b.recv.State = fr
	var sent []Sealed
	for range 3 {
		s := seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")})
		sent = append(sent, s)
		if _, err := b.recv.Open(s.Envelope); err != nil {
			t.Fatal(err)
		}
	}
	fr.Close()
	p := Pair{From: identity.IdentityHash(a.key.Public()), To: identity.IdentityHash(b.key.Public())}
	path := filepath.Join(identity.KeyDir(b.home), "peers", journalName(p))
	data, _ := os.ReadFile(path)
	os.WriteFile(path, append(data, 1, 2, 3), 0o600)
	fr, _ = OpenFileReplay(b.home)
	b.recv.State = fr
	refused(t, b.recv, sent[1].Envelope, ErrReplay)
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope); err != nil {
		t.Errorf("after a torn tail: %v", err)
	}
	fr.Close()
	data, _ = os.ReadFile(path)
	data[5] ^= 1
	os.WriteFile(path, data, 0o600)
	fr, _ = OpenFileReplay(b.home)
	b.recv.State = fr
	defer fr.Close()
	_, err := b.recv.Open(sent[0].Envelope)
	if err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("got %v", err)
	}
}

// noSync stands a no-op in for the journal's fsync, for tests that push thousands of
// envelopes through: what they check is the state, not the disk.
func noSync(t *testing.T) {
	syncJournal = func(*os.File) error { return nil }
	t.Cleanup(func() { syncJournal = (*os.File).Sync })
}

func TestMsgIDsAreUUIDv7(t *testing.T) {
	id := NewMsgID(t0)
	if id[6]>>4 != 7 || id[8]>>6 != 2 {
		t.Errorf("%s isn't a v7", id)
	}
	if ms := int64(binary.BigEndian.Uint64(append([]byte{0, 0}, id[:6]...))); ms != t0.UnixMilli() {
		t.Errorf("time %d", ms)
	}
}

func TestDiscardLogs(t *testing.T) {
	// A receiver with no logger uses slog's default, and doesn't panic.
	a, b, _ := pair2(t)
	b.recv.Log = nil
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer slog.SetDefault(prev)
	refused(t, b.recv, []byte("short"), ErrMalformed)
	_ = a
}

// Once message ids are past keeping, a journal is rewritten small, and what it is
// rebuilt to after a restart still refuses every replay and every clone.
func TestAJournalIsCompactedAndStillRefusesReplays(t *testing.T) {
	noSync(t)
	compactAt = 64
	t.Cleanup(func() { compactAt = 4 * WindowSize })
	home := filepath.Join(t.TempDir(), "omni")
	fr, err := OpenFileReplay(home)
	if err != nil {
		t.Fatal(err)
	}
	p := Pair{From: [32]byte{1}, To: [32]byte{2}}
	run1, run2 := NewEpoch(), NewEpoch()
	now := t0
	var seq uint64
	accept := func(e Epoch) Arrival {
		t.Helper()
		seq++
		a := Arrival{Epoch: e, Seq: seq, MsgID: NewMsgID(now), SentAt: now}
		if err := fr.Accept(p, a, now); err != nil {
			t.Fatalf("seq %d: %v", seq, err)
		}
		return a
	}
	first := accept(run1)
	for range 2000 {
		accept(run1)
	}
	// A day past keeping, the second run's traffic makes the journal shrink.
	now = now.Add(dedupFor + 24*time.Hour)
	var last Arrival
	for range 1500 {
		last = accept(run2)
	}
	path := filepath.Join(identity.KeyDir(home), "peers", journalName(p))
	info, _ := os.Stat(path)
	if records := info.Size() / recordLen; records > 3*WindowSize {
		t.Errorf("the journal holds %d records", records)
	}
	fr.Close()
	if fr, err = OpenFileReplay(home); err != nil {
		t.Fatal(err)
	}
	defer fr.Close()
	for _, a := range []Arrival{first, last} {
		if err := fr.Accept(p, a, now); !errors.Is(err, ErrReplay) {
			t.Errorf("seq %d after compaction: %v", a.Seq, err)
		}
	}
	// A new run still can't reuse the second run's seqs.
	if err := fr.Accept(p, Arrival{Epoch: NewEpoch(), Seq: last.Seq - 5, MsgID: NewMsgID(now), SentAt: now}, now); !errors.Is(err, ErrClonedIdentity) {
		t.Errorf("got %v", err)
	}
}

func TestSendersSharingACounterAreNoClone(t *testing.T) {
	a, b, _ := pair2(t)
	counter := NewMemoryCounter()
	s1, s2 := a.newSender(t, counter), a.newSender(t, counter)
	for i := range 50 {
		s := []*Sender{s1, s2}[i%2]
		if _, err := b.recv.Open(seal(t, s, a.to(t, b), Message{Body: []byte("x")}).Envelope); err != nil {
			t.Fatal(err)
		}
	}
}

// What was sealed to this device's identity before it rotated still opens while it
// may be in flight, and not after.
func TestEnvelopesToARetiredIdentityOpenWhileInFlight(t *testing.T) {
	a, b, c := pair2(t)
	env := seal(t, a.sender, a.to(t, b), Message{Body: []byte("to the old key")})
	_, next, err := identity.RotateDeviceKey(b.home, c.now())
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := identity.Rotations(b.home)
	past, err := PastIdentities(rs)
	if err != nil {
		t.Fatal(err)
	}
	b.recv.Identity, b.recv.Past = next, past
	if _, err := b.recv.Open(env.Envelope); err != nil {
		t.Fatalf("in flight to the old identity: %v", err)
	}
	b.recv.Past = nil
	refused(t, b.recv, env.Envelope, ErrNotForMe)
	b.recv.Past = past
	c.add(identity.Retention + identity.ClockSkew + time.Second)
	refused(t, b.recv, env.Envelope, ErrExpired, ErrNotForMe)
}

// hl is the outer header's length for the one suite.
var hl, _ = HeaderLen(SuiteXWing)

var kem, kdf, aead, _ = identity.SuiteXWing.HPKE()

// The hybrid suite is the only one: any other is refused as unknown, before anything
// is looked up or decrypted.
func TestOnlyTheHybridSuiteIsTaken(t *testing.T) {
	a, b, _ := pair2(t)
	good := seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope
	for _, suite := range []uint16{0x0000, 0x0001, 0x0003, 0x0020, 0xffff} {
		env := bytes.Clone(good)
		binary.BigEndian.PutUint16(env[1:3], suite)
		if _, _, err := ParseOuter(env); !errors.Is(err, ErrUnknownSuite) {
			t.Errorf("suite %#04x: ParseOuter: %v", suite, err)
		}
		refused(t, b.recv, env, ErrUnknownSuite)
		if _, ok := EncLen(suite); ok {
			t.Errorf("EncLen knows suite %#04x", suite)
		}
	}
	// An X25519-only envelope, as suite 1 laid it out: a 32-byte enc.
	old := append(bytes.Clone(good[:FixedHeaderLen]), make([]byte, 32+200)...)
	binary.BigEndian.PutUint16(old[1:3], 0x0001)
	refused(t, b.recv, old, ErrUnknownSuite)
	// A bundle for another suite, or with a key of the wrong length, can't be sealed to.
	bu := b.bundle(t)
	for _, mut := range []func(*identity.Bundle){
		func(x *identity.Bundle) { x.Suite = 0x0001 },
		func(x *identity.Bundle) { x.KEMPub = x.KEMPub[:32] },
	} {
		x := bu
		mut(&x)
		if _, err := a.sender.Seal(Recipient{b.key.Public(), x}, Message{Type: "x"}); !errors.Is(err, ErrBadRecipient) {
			t.Errorf("got %v", err)
		}
		if _, err := identity.ParseBundle(x.Marshal()); err == nil {
			t.Error("a bundle of the wrong suite or key length parses")
		}
	}
	if _, err := a.sender.Seal(Recipient{b.key.Public(), bu}, Message{Type: "x"}); err != nil {
		t.Errorf("the real bundle: %v", err)
	}
}

func TestAnEncOfTheWrongLengthIsRefused(t *testing.T) {
	a, b, _ := pair2(t)
	good := seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope
	n, _ := EncLen(SuiteXWing)
	// Too short for the suite's enc and a tag.
	for _, cut := range []int{FixedHeaderLen, FixedHeaderLen + 32, FixedHeaderLen + n - 1, FixedHeaderLen + n + tagLen - 1} {
		if _, _, err := ParseOuter(good[:cut]); !errors.Is(err, ErrMalformed) {
			t.Errorf("%d bytes: %v", cut, err)
		}
		refused(t, b.recv, good[:cut], ErrMalformed)
	}
	// An enc a byte short or long shifts the ciphertext: it doesn't open.
	short := append(bytes.Clone(good[:FixedHeaderLen+n-1]), good[FixedHeaderLen+n:]...)
	long := append(append(bytes.Clone(good[:FixedHeaderLen+n]), 0), good[FixedHeaderLen+n:]...)
	refused(t, b.recv, short, ErrDecrypt)
	refused(t, b.recv, long, ErrDecrypt)
	// A sealed envelope's enc is exactly the suite's length.
	o, _, err := ParseOuter(good)
	if err != nil || len(o.Enc) != n || o.Len() != hl {
		t.Errorf("enc of %d bytes: %v", len(o.Enc), err)
	}
}

// b rotates its identity twice while a still pins the first key and seals to its old
// bundle. b no longer has the old private keys, so its NACK is signed by the current
// key and carries both successions: a follows them from the key it pinned.
func TestANackToARetiredIdentityCarriesTheSuccessionsToTheCurrentKey(t *testing.T) {
	a, b, c := pair2(t)
	first := b.key
	oldBundle := b.bundle(t)
	env := seal(t, a.sender, Recipient{first.Public(), oldBundle}, Message{Body: []byte("x")})
	for range 2 {
		c.add(time.Hour)
		if _, _, err := identity.RotateDeviceKey(b.home, c.now()); err != nil {
			t.Fatal(err)
		}
	}
	current, _ := identity.LoadDeviceKey(b.home)
	rs, _ := identity.Rotations(b.home)
	past, err := PastIdentities(rs)
	if err != nil {
		t.Fatal(err)
	}
	b.recv.Identity, b.recv.Past = current, past
	if err := os.Remove(filepath.Join(identity.KeyDir(b.home), "envelope", oldBundle.KeyID.String()+".key")); err != nil {
		t.Fatal(err)
	}
	_, err = b.recv.Open(env.Envelope)
	var unknown *UnknownKeyError
	if !errors.As(err, &unknown) || unknown.Nack == nil {
		t.Fatalf("got %v (nack error %v)", err, unknown)
	}
	n, err := ParseNack(unknown.Nack, first.Public())
	if err != nil {
		t.Fatalf("checked against the key a pinned: %v", err)
	}
	if len(n.Successions) != 2 || !n.Identity.Equal(current.Public()) || n.Bundle.Verify(current.Public()) != nil {
		t.Fatalf("got %d successions, identity %v", len(n.Successions), n.Identity)
	}
	// a re-pins along them, and what it seals to the new bundle is delivered.
	for _, s := range n.Successions {
		if err := a.peers.Succeed(s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.recv.Open(seal(t, a.sender, Recipient{n.Identity, n.Bundle}, Message{Body: []byte("x")}).Envelope); err != nil {
		t.Errorf("sealed to the NACK's bundle: %v", err)
	}
	// Checked against a key the chain doesn't start from, it fails.
	if _, err := ParseNack(unknown.Nack, current.Public()); err == nil {
		t.Error("a NACK with successions verified from the current key")
	}
	if _, err := ParseNack(unknown.Nack, a.key.Public()); err == nil {
		t.Error("a NACK verified against a stranger's key")
	}
	// Tampering with a succession inside breaks it.
	bad := bytes.Clone(unknown.Nack)
	bad[16+1+40] ^= 1
	if _, err := ParseNack(bad, first.Public()); err == nil {
		t.Error("a tampered succession verified")
	}
	// Without a statement for a rotation, there is no chain, and no NACK is made.
	b.recv.Past[0].Succession = nil
	_, err = b.recv.Open(env.Envelope)
	if !errors.As(err, &unknown) || unknown.Nack != nil || unknown.NackErr == nil {
		t.Errorf("a broken chain: %v, %v", err, unknown.NackErr)
	}
}
