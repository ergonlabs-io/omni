package pairing

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// These tests pair devices in temporary homes, with keys made for them, through a
// relay on loopback in this process.

func runRelay(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := relay.DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "ws://" + ln.Addr().String()
	cfg.InsecureWS = true
	cfg.DataDir = filepath.Join(t.TempDir(), "relay")
	cfg.SweepInterval = relay.Duration(time.Hour)
	srv, err := relay.New(cfg, relay.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cfg.Origin
}

type machine struct {
	home   string
	device identity.DeviceID
}

func newMachine(t *testing.T, device string) machine {
	t.Helper()
	home := t.TempDir()
	if _, err := identity.DeviceKey(home); err != nil {
		t.Fatal(err)
	}
	return machine{home: home, device: identity.DeviceID(device)}
}

func (m machine) opts(origin string) Options {
	return Options{Home: m.home, Device: m.device, Origin: origin, Dial: relay.DialOptions{AllowInsecure: true, Timeout: 5 * time.Second}}
}

func (m machine) store(t *testing.T) *peerproto.PinnedPeers {
	t.Helper()
	s, err := peerproto.OpenPinnedPeers(m.home)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type outcome struct {
	res Result
	err error
}

// pair runs a pairing between a (showing the code) and b, with b typing what
// typed returns for the code shown. It returns both sides' outcomes.
func pair(t *testing.T, origin string, a, b machine, typed func(Code) string, edit func(*Options, *Options)) (outcome, outcome) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	codes := make(chan Code, 1)
	ao, bo := a.opts(origin), b.opts(origin)
	ao.Name, bo.Name = string(b.device), string(a.device)
	ao.OnCode = func(c Code) { codes <- c }
	if edit != nil {
		edit(&ao, &bo)
	}
	var wg sync.WaitGroup
	var ra, rb outcome
	wg.Add(1)
	go func() {
		defer wg.Done()
		ra.res, ra.err = Pair(ctx, ao)
	}()
	var shown Code
	select {
	case shown = <-codes:
	case <-ctx.Done():
		t.Fatal("no code shown")
	}
	c, err := ParseCode(typed(shown))
	if err != nil {
		t.Fatal(err)
	}
	bo.Code = &c
	rb.res, rb.err = Pair(ctx, bo)
	if rb.err != nil {
		// A waits for a reply that may never come; B's failure ends the test's wait.
		go func() {
			time.Sleep(2 * time.Second) // sleep: bounds how long side A waits for a reply that never comes
			cancel()
		}()
	}
	wg.Wait()
	return ra, rb
}

func same(c Code) string { return c.String() }

func TestPairPinsBothSidesWithTheSameSafetyNumber(t *testing.T) {
	origin := runRelay(t)
	a, b := newMachine(t, "priya-mac"), newMachine(t, "sam-laptop")
	ra, rb := pair(t, origin, a, b, func(c Code) string { return strings.ToLower(c.String()) }, nil)
	if ra.err != nil || rb.err != nil {
		t.Fatalf("pairing: A %v, B %v", ra.err, rb.err)
	}
	if ra.res.SafetyNumber == "" || ra.res.SafetyNumber != rb.res.SafetyNumber {
		t.Fatalf("safety numbers differ: %q vs %q", ra.res.SafetyNumber, rb.res.SafetyNumber)
	}
	aKey, _ := identity.LoadDeviceKey(a.home)
	bKey, _ := identity.LoadDeviceKey(b.home)
	if got := SafetyNumber(aKey.Public(), bKey.Public()); got != ra.res.SafetyNumber {
		t.Errorf("safety number %q, want %q", ra.res.SafetyNumber, got)
	}
	peer, ok, err := a.store(t).ByName("sam-laptop")
	if err != nil || !ok || !peer.Identity.Equal(bKey.Public()) {
		t.Fatalf("A's pin of B: %+v %v %v", peer, ok, err)
	}
	if d := time.Until(peer.GrantUntil); d < DefaultGrant-time.Minute || d > DefaultGrant {
		t.Errorf("grant runs %s, want %s", d, DefaultGrant)
	}
	if _, err := identity.ParseBundle(peer.Bundle); err != nil {
		t.Errorf("bundle kept: %v", err)
	}
	if peer, ok, _ := b.store(t).ByName("priya-mac"); !ok || !peer.Identity.Equal(aKey.Public()) {
		t.Fatalf("B's pin of A: %+v %v", peer, ok)
	}
}

func TestWrongCodeBurnsItAndPinsNothing(t *testing.T) {
	origin := runRelay(t)
	a, b := newMachine(t, "priya-mac"), newMachine(t, "sam-laptop")
	var shown Code
	wrong := func(c Code) string {
		shown = c
		s := []byte(c.String())
		// Change one character of the password.
		if s[len(s)-1] == '0' {
			s[len(s)-1] = '1'
		} else {
			s[len(s)-1] = '0'
		}
		return string(s)
	}
	ra, rb := pair(t, origin, a, b, wrong, nil)
	if !errors.Is(ra.err, ErrWrongCode) || !errors.Is(rb.err, ErrWrongCode) {
		t.Fatalf("want wrong code on both sides, got A %v, B %v", ra.err, rb.err)
	}
	for _, m := range []machine{a, b} {
		if peers, _ := m.store(t).List(); len(peers) != 0 {
			t.Errorf("%s pinned %+v", m.device, peers)
		}
	}

	// The right code, a second time, finds it burned.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	o := b.opts(origin)
	o.Code = &shown
	o.Name = "priya-mac"
	if _, err := Pair(ctx, o); !errors.Is(err, ErrBurned) {
		t.Fatalf("second attempt: %v, want burned", err)
	}
}

func TestAKeyChangeWithoutSuccessionIsRefusedLoudly(t *testing.T) {
	origin := runRelay(t)
	a, b := newMachine(t, "priya-mac"), newMachine(t, "sam-laptop")
	if ra, rb := pair(t, origin, a, b, same, nil); ra.err != nil || rb.err != nil {
		t.Fatalf("first pairing: %v / %v", ra.err, rb.err)
	}
	before, _, _ := a.store(t).ByName("sam-laptop")

	// The same device id, from a new home with a key that has nothing to do with the
	// one A pinned.
	impostor := newMachine(t, "sam-laptop")
	ra, rb := pair(t, origin, a, impostor, same, func(ao, _ *Options) { ao.Name = "sam-laptop" })
	var kc *peerproto.KeyChangeError
	if !errors.As(ra.err, &kc) || !strings.Contains(ra.err.Error(), "WARNING") {
		t.Fatalf("A: %v, want a loud key change refusal", ra.err)
	}
	if !errors.Is(rb.err, ErrRefused) {
		t.Errorf("impostor: %v, want refused", rb.err)
	}
	after, _, _ := a.store(t).ByName("sam-laptop")
	if !after.Identity.Equal(before.Identity) {
		t.Fatal("the pin changed")
	}
	if len(after.Events) != 2 || after.Events[1].Kind != peerproto.EventKeyRefused {
		t.Errorf("events: %+v", after.Events)
	}
	if peers, _ := impostor.store(t).List(); len(peers) != 0 {
		t.Errorf("the impostor pinned %+v", peers)
	}
}

func TestAKeyChangeWithSuccessionIsAcceptedAndShown(t *testing.T) {
	origin := runRelay(t)
	a, b := newMachine(t, "priya-mac"), newMachine(t, "sam-laptop")
	if ra, rb := pair(t, origin, a, b, same, nil); ra.err != nil || rb.err != nil {
		t.Fatalf("first pairing: %v / %v", ra.err, rb.err)
	}
	old, next, err := identity.RotateDeviceKey(b.home, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ra, rb := pair(t, origin, a, b, same, nil)
	if ra.err != nil || rb.err != nil {
		t.Fatalf("pairing after rotation: %v / %v", ra.err, rb.err)
	}
	if ra.res.Rotated != old.Fingerprint() {
		t.Errorf("rotated = %q, want %q", ra.res.Rotated, old.Fingerprint())
	}
	peer, _, _ := a.store(t).ByName("sam-laptop")
	if !peer.Identity.Equal(next.Public()) {
		t.Fatal("not re-pinned to the new key")
	}
	if !slices.ContainsFunc(peer.Events, func(e peerproto.PeerEvent) bool { return e.Kind == peerproto.EventRotated }) {
		t.Errorf("events: %+v", peer.Events)
	}
}

func TestCodes(t *testing.T) {
	c, err := NewCode()
	if err != nil {
		t.Fatal(err)
	}
	s := c.String()
	if len(s) != 14 || s[4] != '-' || s[9] != '-' {
		t.Fatalf("code %q", s)
	}
	for _, typed := range []string{s, strings.ToLower(s), strings.ReplaceAll(s, "-", " "), strings.ReplaceAll(s, "-", "")} {
		got, err := ParseCode(typed)
		if err != nil || got != c {
			t.Errorf("ParseCode(%q) = %v, %v", typed, got, err)
		}
	}
	if got, err := ParseCode("OIL0-0000-0000"); err != nil || got.String() != "0110-0000-0000" {
		t.Errorf("look-alikes: %v %v", got, err)
	}
	for _, bad := range []string{"", "ABC-DEFG-HJKM", "ABCD-EFGH-JKMU", "ABCD-EFGH-JKMN-P"} {
		if _, err := ParseCode(bad); !errors.Is(err, ErrBadCode) {
			t.Errorf("ParseCode(%q) = %v", bad, err)
		}
	}
	if PasswordBits != 40 {
		t.Errorf("password is %d bits", PasswordBits)
	}
}

func TestPairNeedsAName(t *testing.T) {
	// The relay origin is one nothing listens on: the error must come first.
	m := newMachine(t, "priya-mac")
	o := m.opts("ws://127.0.0.1:1")
	if _, err := Pair(context.Background(), o); err == nil || !strings.Contains(err.Error(), "name the other device") {
		t.Fatalf("no name: %v", err)
	}
	o.Name = "parent"
	if _, err := Pair(context.Background(), o); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("a reserved name: %v", err)
	}
}

func TestAcceptVouchNeedsAName(t *testing.T) {
	m := newMachine(t, "sam-mac")
	if _, err := AcceptVouch(m.home, "any", "", 0, time.Now()); err == nil || !strings.Contains(err.Error(), "name the other device") {
		t.Fatalf("no name: %v", err)
	}
}

func TestAcceptedVouchRecordsTheVouchersKey(t *testing.T) {
	voucherKey, me := mustKey(t), newMachine(t, "sam-mac")
	meKey, err := identity.LoadDeviceKey(me.home)
	if err != nil {
		t.Fatal(err)
	}
	store := me.store(t)
	if _, err := store.PinPaired(peerproto.NewPin{Name: "priya-laptop", Device: "priya-laptop", Identity: voucherKey.Public(),
		GrantUntil: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	phone := newMachine(t, "priya-phone")
	subject, err := identity.LoadDeviceKey(phone.home)
	if err != nil {
		t.Fatal(err)
	}
	subjectBundle, err := identity.CurrentBundle(phone.home, "priya-phone", now)
	if err != nil {
		t.Fatal(err)
	}
	v, err := peerproto.NewVouch(voucherKey, meKey.Public(), subject.Public(), "priya-phone", subjectBundle.Marshal(), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AddVouch(peerproto.PendingVouch{ID: v.ID(), Statement: v.Marshal(), Received: now}); err != nil {
		t.Fatal(err)
	}
	// The phone calls itself something else; the name here is the person's.
	res, err := AcceptVouch(me.home, v.ID(), "phone", 0, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Peer.Name != "phone" || res.Peer.VouchedBy != "priya-laptop" || res.Peer.VouchedByKey != identity.Fingerprint(voucherKey.Public()) {
		t.Fatalf("%+v", res.Peer)
	}
	if got, ok, _ := store.Voucher(res.Peer); !ok || got.Name != "priya-laptop" {
		t.Fatalf("voucher: %+v %v", got, ok)
	}
}

func mustKey(t *testing.T) *identity.Key {
	t.Helper()
	k, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// A vouch's bundle is the voucher's word for the subject's envelope key, and the
// voucher can't sign one: a bundle that isn't the subject's own, or that names
// another device, is refused at accept, as pairing refuses one, and nothing is pinned.
func TestAcceptVouchRefusesABundleTheSubjectDidntSign(t *testing.T) {
	voucherKey, me := mustKey(t), newMachine(t, "sam-mac")
	meKey, err := identity.LoadDeviceKey(me.home)
	if err != nil {
		t.Fatal(err)
	}
	store := me.store(t)
	if _, err := store.PinPaired(peerproto.NewPin{Name: "priya-laptop", Device: "priya-laptop", Identity: voucherKey.Public(),
		GrantUntil: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	phone, other := newMachine(t, "priya-phone"), newMachine(t, "mallory-box")
	subject, err := identity.LoadDeviceKey(phone.home)
	if err != nil {
		t.Fatal(err)
	}
	notTheSubjects, err := identity.CurrentBundle(other.home, "priya-phone", now)
	if err != nil {
		t.Fatal(err)
	}
	anotherDevice, err := identity.CurrentBundle(phone.home, "priya-tablet", now)
	if err != nil {
		t.Fatal(err)
	}
	for name, bundle := range map[string][]byte{
		"signed by another key": notTheSubjects.Marshal(),
		"for another device":    anotherDevice.Marshal(),
		"not a bundle":          []byte("not a bundle"),
	} {
		v, err := peerproto.NewVouch(voucherKey, meKey.Public(), subject.Public(), "priya-phone", bundle, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AddVouch(peerproto.PendingVouch{ID: v.ID(), Statement: v.Marshal(), Received: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := AcceptVouch(me.home, v.ID(), "phone", 0, now); !errors.Is(err, peerproto.ErrBadVouch) {
			t.Errorf("%s: accepted (%v)", name, err)
		}
		list, err := ListVouches(me.home, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, pv := range list {
			if pv.ID == v.ID() && pv.Problem == "" {
				t.Errorf("%s: listed with no problem", name)
			}
		}
	}
	if _, ok, _ := store.Lookup(identity.IdentityHash(subject.Public())); ok {
		t.Fatal("the subject was pinned")
	}
}

// C3-18 L2: a vouch for a device already paired, and still trusted, adds nothing, and
// accepting it must not rewrite the pin: a vouch naming another device id would leave
// the device's envelopes refused, and one with no bundle would leave nothing to seal to.
func TestAVouchForADevicePairedAlreadyChangesNothing(t *testing.T) {
	voucherKey, me := mustKey(t), newMachine(t, "sam-mac")
	meKey, err := identity.LoadDeviceKey(me.home)
	if err != nil {
		t.Fatal(err)
	}
	store := me.store(t)
	now := time.Now()
	if _, err := store.PinPaired(peerproto.NewPin{Name: "priya-laptop", Device: "priya-laptop", Identity: voucherKey.Public(),
		GrantUntil: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	phone := newMachine(t, "priya-phone")
	subject, err := identity.LoadDeviceKey(phone.home)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := identity.CurrentBundle(phone.home, "priya-phone", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PinPaired(peerproto.NewPin{Name: "phone", Device: "priya-phone", Identity: subject.Public(),
		Bundle: bundle.Marshal(), GrantUntil: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	before, _, _ := store.ByName("phone")
	for name, device := range map[string]identity.DeviceID{"phone": "priya-phone-2", "phone-again": "priya-phone"} {
		v, err := peerproto.NewVouch(voucherKey, meKey.Public(), subject.Public(), device, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AddVouch(peerproto.PendingVouch{ID: v.ID(), Statement: v.Marshal(), Received: now}); err != nil {
			t.Fatal(err)
		}
		list, err := ListVouches(me.home, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, pv := range list {
			if pv.ID == v.ID() && !strings.Contains(pv.Problem, "already paired") {
				t.Errorf("%s: listed with problem %q", name, pv.Problem)
			}
		}
		if _, err := AcceptVouch(me.home, v.ID(), name, 0, now); err == nil || !strings.Contains(err.Error(), "already paired") {
			t.Errorf("%s: accept: %v", name, err)
		}
	}
	after, _, _ := store.ByName("phone")
	if after.Device != before.Device || !bytes.Equal(after.Bundle, before.Bundle) || after.VouchedByKey != "" || !after.GrantUntil.Equal(before.GrantUntil) {
		t.Fatalf("the pin changed: device %q -> %q, bundle %d -> %d bytes, vouched by %q", before.Device, after.Device,
			len(before.Bundle), len(after.Bundle), after.VouchedByKey)
	}
}
