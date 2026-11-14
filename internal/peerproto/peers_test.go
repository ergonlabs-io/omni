package peerproto

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

func mustKey(t *testing.T) *identity.Key {
	t.Helper()
	k, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func openStore(t *testing.T, home string) *PinnedPeers {
	t.Helper()
	s, err := OpenPinnedPeers(home)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPeersStoreReadsTheFirstFormat(t *testing.T) {
	home := t.TempDir()
	k := mustKey(t)
	d, err := identity.OpenPrivateDir(home, peersDirName)
	if err != nil {
		t.Fatal(err)
	}
	old := `[{"device":"sam-laptop","identity":"` + base64.StdEncoding.EncodeToString(k.Public()) + `"}]`
	if err := d.WriteFile(peersFile, []byte(old)); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, home)
	peer, ok, err := s.Lookup(identity.IdentityHash(k.Public()))
	if err != nil || !ok || peer.Device != "sam-laptop" || !peer.GrantUntil.IsZero() {
		t.Fatalf("%+v %v %v", peer, ok, err)
	}
	if !peer.Live(time.Now().Add(1000 * time.Hour)) {
		t.Error("a pin from before grants expired")
	}
}

func TestLookupSeesAnotherProcesssChangeAtOnce(t *testing.T) {
	home := t.TempDir()
	daemon, cli := openStore(t, home), openStore(t, home)
	k := mustKey(t)
	fp := identity.IdentityHash(k.Public())
	if _, ok, _ := daemon.Lookup(fp); ok {
		t.Fatal("pinned before pairing")
	}
	if _, err := cli.PinPaired(NewPin{Name: "sam", Device: "sam-laptop", Identity: k.Public(), GrantUntil: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if peer, ok, err := daemon.Lookup(fp); err != nil || !ok || peer.Name != "sam" {
		t.Fatalf("after pairing: %+v %v %v", peer, ok, err)
	}
	if _, err := cli.RevokeName("sam"); err != nil {
		t.Fatal(err)
	}
	if peer, _, _ := daemon.Lookup(fp); !peer.Revoked {
		t.Fatal("the daemon's store didn't see the revoke")
	}
	// A write from the daemon's copy keeps the revoke it didn't make.
	if err := daemon.NoteKeyChange("sam-laptop", [32]byte{1}); err != nil {
		t.Fatal(err)
	}
	if peer, _, _ := cli.ByName("sam"); !peer.Revoked {
		t.Fatal("a write from a stale copy undid the revoke")
	}
}

func TestPinPairedNamesAndChecks(t *testing.T) {
	s := openStore(t, t.TempDir())
	k1, k2, k3 := mustKey(t), mustKey(t), mustKey(t)
	if _, err := s.PinPaired(NewPin{Name: "Bad Name", Device: "x-y", Identity: k1.Public()}); err == nil {
		t.Error("a bad name was taken")
	}
	if _, err := s.PinPaired(NewPin{Name: "sam", Device: "sam-laptop", Identity: k1.Public()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PinPaired(NewPin{Name: "sam", Device: "ana-phone", Identity: k2.Public()}); err == nil || !strings.Contains(err.Error(), "taken") {
		t.Errorf("a taken name: %v", err)
	}
	// CheckPin refuses what PinPaired would, and writes nothing else.
	if err := s.CheckPin(NewPin{Name: "ana", Device: "ana-phone", Identity: k2.Public()}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ByName("ana"); ok {
		t.Fatal("CheckPin pinned")
	}
	var kc *KeyChangeError
	if err := s.CheckPin(NewPin{Name: "sam", Device: "sam-laptop", Identity: k3.Public()}); !errors.As(err, &kc) {
		t.Fatalf("a new key without succession: %v", err)
	}
	peer, _, _ := s.ByName("sam")
	if !peer.Identity.Equal(k1.Public()) || len(peer.Events) != 1 || peer.Events[0].Kind != EventKeyRefused {
		t.Fatalf("after a refused change: %+v", peer)
	}
	// After a revoke, the device may pair again with a new key.
	if _, err := s.RevokeName("sam"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PinPaired(NewPin{Name: "sam", Device: "sam-laptop", Identity: k3.Public()}); err != nil {
		t.Fatalf("pairing again after a revoke: %v", err)
	}
	if peer, _, _ := s.ByName("sam"); !peer.Identity.Equal(k3.Public()) || peer.Revoked {
		t.Fatalf("%+v", peer)
	}
	if all, _ := s.List(); len(all) != 1 || !all[0].Identity.Equal(k3.Public()) {
		t.Fatalf("list: %+v", all)
	}
}

func TestVouchStatement(t *testing.T) {
	voucher, me, subject, stranger := mustKey(t), mustKey(t), mustKey(t), mustKey(t)
	now := time.Now()
	v, err := NewVouch(voucher, me.Public(), subject.Public(), "priya-phone", []byte("bundle"), now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseVouch(v.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if got.ID() != v.ID() || got.Device != "priya-phone" || !got.Subject.Equal(subject.Public()) {
		t.Fatalf("round trip: %+v", got)
	}
	if err := got.Verify(voucher.Public(), me.Public(), now); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"another voucher":  got.Verify(stranger.Public(), me.Public(), now),
		"another audience": got.Verify(voucher.Public(), stranger.Public(), now),
		"expired":          got.Verify(voucher.Public(), me.Public(), now.Add(VouchLifetime+time.Minute)),
	} {
		if !errors.Is(err, ErrBadVouch) {
			t.Errorf("%s: %v", name, err)
		}
	}
	tampered := v.Marshal()
	tampered[70] ^= 1
	if bad, err := ParseVouch(tampered); err == nil {
		if err := bad.Verify(voucher.Public(), me.Public(), now); !errors.Is(err, ErrBadVouch) {
			t.Errorf("tampered: %v", err)
		}
	}
	for _, n := range []int{0, 10, len(v.Marshal()) - 1} {
		if _, err := ParseVouch(v.Marshal()[:n]); !errors.Is(err, ErrBadVouch) {
			t.Errorf("truncated to %d: %v", n, err)
		}
	}
}

func TestOpenRefusesAnExpiredGrantAndAChangedKey(t *testing.T) {
	c := &clock{t: t0}
	a, b := newDevice(t, "priya-mac", c), newDevice(t, "sam-laptop", c)
	if _, err := b.peers.PinPaired(NewPin{Name: "priya", Device: a.name, Identity: a.key.Public(), GrantUntil: c.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("hello")}).Envelope); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Hour)
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("late")}).Envelope); !errors.Is(err, ErrGrantExpired) {
		t.Fatalf("after the grant: %v", err)
	}
	impostor := newDevice(t, "priya-mac", c)
	_, err := b.recv.Open(seal(t, impostor.sender, impostor.to(t, b), Message{Body: []byte("me too")}).Envelope)
	var kc *KeyChangedError
	if !errors.As(err, &kc) || !errors.Is(err, ErrKeyChanged) || kc.Device != "priya-mac" {
		t.Fatalf("a changed key: %v", err)
	}
}
