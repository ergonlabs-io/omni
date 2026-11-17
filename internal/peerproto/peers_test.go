package peerproto

import (
	"encoding/base64"
	"errors"
	"slices"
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
	if _, _, err := cli.RevokeName("sam", false); err != nil {
		t.Fatal(err)
	}
	if peer, _, _ := daemon.Lookup(fp); !peer.Revoked {
		t.Fatal("the daemon's store didn't see the revoke")
	}
	// A write from the daemon's copy keeps the revoke it didn't make.
	if err := daemon.CountKeyRefusals("sam-laptop", 1); err != nil {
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
	if !peer.Identity.Equal(k1.Public()) || len(peer.Events) != 2 || peer.Events[0].Kind != EventPaired || peer.Events[1].Kind != EventKeyRefused {
		t.Fatalf("after a refused change: %+v", peer)
	}
	// After a revoke, the device may pair again with a new key.
	if _, _, err := s.RevokeName("sam", false); err != nil {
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

func fpOf(k *identity.Key) string { return identity.Fingerprint(k.Public()) }

func pinAs(t *testing.T, s *PinnedPeers, name, device string, k *identity.Key, vouchedBy string, voucher *identity.Key) {
	t.Helper()
	in := NewPin{Name: name, Device: identity.DeviceID(device), Identity: k.Public()}
	if voucher != nil {
		in.VouchedBy, in.VouchedByKey = vouchedBy, fpOf(voucher)
	}
	if _, err := s.PinPaired(in); err != nil {
		t.Fatal(err)
	}
}

func eventKinds(events []PeerEvent) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

func TestParentAndChildAreNotPeerNames(t *testing.T) {
	for _, name := range []string{"parent", "child", "person"} {
		if err := CheckPeerName(name); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("%q: %v", name, err)
		}
		if _, err := NewPinnedPeers().PinPaired(NewPin{Name: name, Device: "x-y", Identity: mustKey(t).Public()}); err == nil {
			t.Errorf("pinned as %q", name)
		}
	}
	if err := CheckPeerName("parent-2"); err != nil {
		t.Error(err)
	}
}

func TestPauseIsSeenByAnotherOpenStoreAtOnce(t *testing.T) {
	home := t.TempDir()
	daemon, cli := openStore(t, home), openStore(t, home)
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	cli.SetClock(func() time.Time { return at })
	if _, paused, err := daemon.Paused(); err != nil || paused {
		t.Fatalf("paused at the start: %v %v", paused, err)
	}
	since, already, err := cli.Pause()
	if err != nil || already || !since.Equal(at) {
		t.Fatalf("pause: %v %v %v", since, already, err)
	}
	if since, paused, err := daemon.Paused(); err != nil || !paused || !since.Equal(at) {
		t.Fatalf("the daemon's store: %v %v %v", since, paused, err)
	}
	cli.SetClock(func() time.Time { return at.Add(time.Hour) })
	if since, already, err := cli.Pause(); err != nil || !already || !since.Equal(at) {
		t.Fatalf("pause twice: %v %v %v", since, already, err)
	}
	since, was, err := cli.Resume()
	if err != nil || !was || !since.Equal(at) {
		t.Fatalf("resume: %v %v %v", since, was, err)
	}
	if _, paused, _ := daemon.Paused(); paused {
		t.Fatal("the daemon's store still paused")
	}
	if _, was, err := cli.Resume(); err != nil || was {
		t.Fatalf("resume when not paused: %v %v", was, err)
	}
	log, err := daemon.PauseLog()
	if err != nil || len(log) != 2 || log[0].Kind != EventPaused || log[1].Kind != EventResumed {
		t.Fatalf("log: %+v %v", log, err)
	}
	// A write from the other store keeps the pause log.
	k := mustKey(t)
	pinAs(t, daemon, "sam", "sam-laptop", k, "", nil)
	if log, _ := cli.PauseLog(); len(log) != 2 {
		t.Fatalf("log after a pin: %+v", log)
	}
	// And pausing doesn't touch the pins.
	if _, _, err := daemon.Pause(); err != nil {
		t.Fatal(err)
	}
	if peer, ok, _ := cli.Lookup(identity.IdentityHash(k.Public())); !ok || !peer.Live(time.Now()) {
		t.Fatalf("a pause changed the pin: %+v", peer)
	}
}

func TestPauseInMemory(t *testing.T) {
	s := NewPinnedPeers()
	if _, already, err := s.Pause(); err != nil || already {
		t.Fatal(already, err)
	}
	if _, already, _ := s.Pause(); !already {
		t.Error("second pause")
	}
	if _, paused, _ := s.Paused(); !paused {
		t.Error("not paused")
	}
	if _, was, _ := s.Resume(); !was {
		t.Error("resume")
	}
}

func TestFilesWithoutPauseLoadAsNotPaused(t *testing.T) {
	home := t.TempDir()
	k := mustKey(t)
	d, err := identity.OpenPrivateDir(home, peersDirName)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"peers":[{"device":"sam-laptop","identity":"` + base64.StdEncoding.EncodeToString(k.Public()) + `"}]}`,
		`[{"device":"sam-laptop","identity":"` + base64.StdEncoding.EncodeToString(k.Public()) + `"}]`,
	} {
		if err := d.WriteFile(peersFile, []byte(body)); err != nil {
			t.Fatal(err)
		}
		s := openStore(t, home)
		if _, paused, err := s.Paused(); err != nil || paused {
			t.Fatalf("%s: paused %v %v", body[:10], paused, err)
		}
		if _, ok, _ := s.Lookup(identity.IdentityHash(k.Public())); !ok {
			t.Fatal("pin lost")
		}
		if _, _, err := s.Pause(); err != nil {
			t.Fatal(err)
		}
		if _, paused, _ := openStore(t, home).Paused(); !paused {
			t.Fatal("pause not saved")
		}
	}
}

func TestANameBelongsToAKeyNotToADeviceId(t *testing.T) {
	s := openStore(t, t.TempDir())
	k1, k2 := mustKey(t), mustKey(t)
	pinAs(t, s, "sam", "sam-laptop", k1, "", nil)
	// The same key again, its device having renamed itself: it keeps the name.
	res, err := s.PinPaired(NewPin{Name: "sam", Device: "sam-mac", Identity: k1.Public()})
	if err != nil || res.Peer.Name != "sam" || res.Peer.Device != "sam-mac" || !res.Again {
		t.Fatalf("%+v %v", res, err)
	}
	if peer, _, _ := s.ByName("sam"); !strings.Contains(strings.Join(eventKinds(peer.Events), ","), "paired,paired") {
		t.Errorf("events: %+v", peer.Events)
	}
	// Another key can't take the live name, whatever device id it claims.
	for _, device := range []string{"sam-mac", "sam-laptop", "other-phone"} {
		if _, err := s.PinPaired(NewPin{Name: "sam", Device: identity.DeviceID(device), Identity: k2.Public()}); err == nil {
			t.Errorf("a different key took the name with device %q", device)
		}
	}
	if peer, _, _ := s.ByName("sam"); !peer.Identity.Equal(k1.Public()) {
		t.Fatalf("%+v", peer)
	}
}

func TestRename(t *testing.T) {
	s := openStore(t, t.TempDir())
	l, p, other := mustKey(t), mustKey(t), mustKey(t)
	pinAs(t, s, "laptop", "priya-laptop", l, "", nil)
	pinAs(t, s, "phone", "priya-phone", p, "laptop", l)
	pinAs(t, s, "tablet", "priya-tablet", other, "", nil)
	if _, err := s.Rename("laptop", "tablet"); err == nil || !strings.Contains(err.Error(), "taken") {
		t.Errorf("a taken name: %v", err)
	}
	if _, err := s.Rename("laptop", "parent"); err == nil {
		t.Error("renamed to a reserved name")
	}
	if _, err := s.Rename("nobody", "x"); !errors.Is(err, ErrNoSuchPeer) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := s.Rename("laptop", "laptop"); err != nil {
		t.Errorf("same name: %v", err)
	}
	if peer, _, _ := s.ByName("laptop"); len(peer.Events) != 1 {
		t.Errorf("a no-op rename recorded: %+v", peer.Events)
	}
	got, err := s.Rename("laptop", "desk")
	if err != nil || got.Name != "desk" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, ok, _ := s.ByName("laptop"); ok {
		t.Error("the old name still answers")
	}
	desk, ok, _ := s.ByName("desk")
	if !ok || !desk.Identity.Equal(l.Public()) {
		t.Fatalf("%+v", desk)
	}
	if last := desk.Events[len(desk.Events)-1]; last.Kind != EventRenamed || last.Detail != "laptop -> desk" {
		t.Errorf("events: %+v", desk.Events)
	}
	if phone, _, _ := s.ByName("phone"); phone.VouchedBy != "desk" {
		t.Errorf("the vouchee's voucher is %q", phone.VouchedBy)
	}
}

func TestRenameKeepsOldKeysTogether(t *testing.T) {
	s := openStore(t, t.TempDir())
	old, next := mustKey(t), mustKey(t)
	pinAs(t, s, "sam", "sam-laptop", old, "", nil)
	if err := s.Succeed(identity.NewSuccession(old, next, time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Rename("sam", "samuel"); err != nil {
		t.Fatal(err)
	}
	oldPin, ok, _ := s.Lookup(identity.IdentityHash(old.Public()))
	if !ok || oldPin.Name != "samuel" {
		t.Fatalf("%+v", oldPin)
	}
	// Another peer can't now take the name the old key held.
	if _, err := s.PinPaired(NewPin{Name: "samuel", Device: "x-y", Identity: mustKey(t).Public()}); err == nil {
		t.Error("took a live name")
	}
}

func TestRevokeWithStandingForVouchers(t *testing.T) {
	s := openStore(t, t.TempDir())
	l, p, q, solo := mustKey(t), mustKey(t), mustKey(t), mustKey(t)
	pinAs(t, s, "l", "dev-l", l, "", nil)
	pinAs(t, s, "p", "dev-p", p, "l", l)
	pinAs(t, s, "q", "dev-q", q, "p", p) // vouched for by one L vouched for
	pinAs(t, s, "solo", "dev-solo", solo, "", nil)

	rev, vouched, err := s.RevokeName("l", false)
	if err != nil || !rev.Revoked || len(vouched) != 2 || vouched[0].Name != "p" || vouched[1].Name != "q" {
		t.Fatalf("%+v %+v %v", rev, vouched, err)
	}
	for _, name := range []string{"p", "q", "solo"} {
		if peer, _, _ := s.ByName(name); peer.Revoked {
			t.Errorf("%s revoked without being asked", name)
		}
	}
	// Again: still reports who stood on it, and records the revoke once.
	if _, vouched, err := s.RevokeName("l", false); err != nil || len(vouched) != 2 {
		t.Fatalf("again: %+v %v", vouched, err)
	}
	if peer, _, _ := s.ByName("l"); len(peer.Events) != 2 || peer.Events[1].Kind != EventRevoked {
		t.Fatalf("events: %+v", peer.Events)
	}
	_, vouched, err = s.RevokeName("l", true)
	if err != nil || len(vouched) != 2 {
		t.Fatalf("with vouched: %+v %v", vouched, err)
	}
	for _, name := range []string{"p", "q"} {
		peer, _, _ := s.ByName(name)
		if !peer.Revoked || !peer.RevokedAt.After(time.Time{}) {
			t.Errorf("%s not revoked", name)
		}
		if last := peer.Events[len(peer.Events)-1]; last.Kind != EventRevoked || !strings.Contains(last.Detail, "l was revoked") {
			t.Errorf("%s events: %+v", name, peer.Events)
		}
	}
	if peer, _, _ := s.ByName("solo"); peer.Revoked {
		t.Error("an unrelated peer was revoked")
	}
	// Nothing live is left to report.
	if _, vouched, _ := s.RevokeName("l", true); len(vouched) != 0 {
		t.Errorf("%+v", vouched)
	}
}

func TestVouchLinkFollowsTheVouchersRotation(t *testing.T) {
	s := openStore(t, t.TempDir())
	l, next, p := mustKey(t), mustKey(t), mustKey(t)
	pinAs(t, s, "l", "dev-l", l, "l", l)
	pinAs(t, s, "p", "dev-p", p, "l", l)
	peer, _, _ := s.ByName("p")
	if v, ok, err := s.Voucher(peer); err != nil || !ok || v.Name != "l" {
		t.Fatalf("%+v %v %v", v, ok, err)
	}
	if err := s.Succeed(identity.NewSuccession(l, next, time.Now())); err != nil {
		t.Fatal(err)
	}
	peer, _, _ = s.ByName("p")
	if peer.VouchedByKey != fpOf(next) {
		t.Fatalf("vouched by key %q, want the new one", peer.VouchedByKey)
	}
	if v, ok, _ := s.Voucher(peer); !ok || !v.Identity.Equal(next.Public()) {
		t.Fatalf("voucher: %+v %v", v, ok)
	}
	// The rotated voucher's revoke still reaches P.
	if _, vouched, err := s.RevokeName("l", false); err != nil || len(vouched) != 1 || vouched[0].Name != "p" {
		t.Fatalf("%+v %v", vouched, err)
	}
	// A revoked voucher is still found.
	if _, _, err := s.RevokeName("l", true); err != nil {
		t.Fatal(err)
	}
	peer, _, _ = s.ByName("p")
	if v, ok, _ := s.Voucher(peer); !ok || !v.Revoked {
		t.Fatalf("revoked voucher: %+v %v", v, ok)
	}
	if _, ok, _ := s.Voucher(Peer{}); ok {
		t.Error("a peer nobody vouched for has a voucher")
	}
}

func TestHistoryEvents(t *testing.T) {
	s := openStore(t, t.TempDir())
	l, p := mustKey(t), mustKey(t)
	pinAs(t, s, "l", "dev-l", l, "", nil)
	pinAs(t, s, "p", "dev-p", p, "l", l)
	peer, _, _ := s.ByName("p")
	if len(peer.Events) != 1 || peer.Events[0].Kind != EventPaired ||
		peer.Events[0].Detail != identity.Fingerprint(p.Public())+" on l's vouch" {
		t.Fatalf("%+v", peer.Events)
	}
	if lp, _, _ := s.ByName("l"); lp.Events[0].Detail != fpOf(l) {
		t.Errorf("%+v", lp.Events)
	}
	if _, err := s.Rename("p", "pp"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RevokeName("pp", false); err != nil {
		t.Fatal(err)
	}
	peer, _, _ = s.ByName("pp")
	if got := strings.Join(eventKinds(peer.Events), ","); got != "paired,renamed,revoked" {
		t.Fatalf("events: %s", got)
	}
	// A dry check records nothing.
	if err := s.CheckPin(NewPin{Name: "zed", Device: "dev-z", Identity: mustKey(t).Public()}); err != nil {
		t.Fatal(err)
	}
	// The history is capped.
	for i := 0; i < maxPeerEvents+4; i++ {
		pinAs(t, s, "pp", "dev-p", p, "", nil)
	}
	if peer, _, _ := s.ByName("pp"); len(peer.Events) != maxPeerEvents {
		t.Fatalf("%d events", len(peer.Events))
	}
}

// C3-18 M2: refused key changes never push out what was decided. Each refused
// pairing is recorded, and the history keeps its pairing, its rotation and its revoke.
func TestRefusedKeyChangesDontPushOutHistory(t *testing.T) {
	s := openStore(t, t.TempDir())
	old, cur := mustKey(t), mustKey(t)
	if _, err := s.PinPaired(NewPin{Name: "sam", Device: "sam-laptop", Identity: old.Public()}); err != nil {
		t.Fatal(err)
	}
	if err := s.Succeed(identity.NewSuccession(old, cur, time.Now())); err != nil {
		t.Fatal(err)
	}
	for range 2 * maxPeerEvents {
		var kc *KeyChangeError
		if _, err := s.PinPaired(NewPin{Name: "sam", Device: "sam-laptop", Identity: mustKey(t).Public()}); !errors.As(err, &kc) {
			t.Fatalf("got %v", err)
		}
	}
	if _, _, err := s.RevokeName("sam", false); err != nil {
		t.Fatal(err)
	}
	peer, _, _ := s.ByName("sam")
	got := eventKinds(peer.Events)
	if len(got) != maxPeerEvents || got[0] != EventPaired || got[1] != EventRotated || got[len(got)-1] != EventRevoked {
		t.Fatalf("events: %v", got)
	}
	// An envelope's refusal is only counted.
	if err := s.CountKeyRefusals("sam-laptop", 5); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := s.ByName("sam"); len(after.Events) != len(peer.Events) {
		t.Errorf("a count added events: %v", eventKinds(after.Events))
	}
}

// Only SetOwn marks a peer as the person's own. A verified rotation keeps the mark
// and remembers the key it succeeded; pairing again clears both, and the mark
// survives the file.
func TestOwnIsMarkedOnlyOnPurposeAndFollowsARotation(t *testing.T) {
	home := t.TempDir()
	s := openStore(t, home)
	old, next := mustKey(t), mustKey(t)
	pinAs(t, s, "sam", "sam-laptop", old, "", nil)
	if _, err := s.SetRemote("sam", []string{"session.observe"}); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := s.ByName("sam"); p.Own {
		t.Fatal("a remote grant marked the peer as the person's own")
	}
	if _, err := s.SetOwn("sam", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Succeed(identity.NewSuccession(old, next, time.Now())); err != nil {
		t.Fatal(err)
	}
	p, _, _ := openStore(t, home).ByName("sam")
	if !p.Own || !slices.Equal(p.PriorKeys, []string{identity.Fingerprint(old.Public())}) {
		t.Fatalf("after a rotation: own=%v prior=%v", p.Own, p.PriorKeys)
	}
	// Pairing again, with the key it has now.
	if _, err := s.PinPaired(NewPin{Name: "sam", Device: "sam-laptop", Identity: next.Public()}); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := s.ByName("sam"); p.Own || len(p.PriorKeys) != 0 {
		t.Fatalf("pairing again kept own=%v prior=%v", p.Own, p.PriorKeys)
	}
	if _, err := s.SetOwn("nobody", true); err == nil {
		t.Fatal("marked an unknown peer")
	}
}
