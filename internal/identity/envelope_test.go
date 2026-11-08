package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)

func envLeaks(text string, k *EnvelopeKey) bool {
	for _, f := range append(k.SecretForms(), string(k.seed), fmt.Sprintf("%v", k.seed)) {
		if strings.Contains(text, f) {
			return true
		}
	}
	return false
}

func TestEnvelopeKeysAreKeptLikeTheDeviceKey(t *testing.T) {
	home := filepath.Join(t.TempDir(), "omni")
	e, err := OpenEnvelopes(home)
	if err != nil {
		t.Fatal(err)
	}
	k, err := e.Current(t0)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(KeyDir(home), envelopeDirName)
	file := filepath.Join(dir, k.ID().String()+envelopeSuffix)
	if got := mode(t, KeyDir(home)); got != 0o700 {
		t.Errorf("identity directory is %04o", got)
	}
	if got := mode(t, dir); got != 0o700 {
		t.Errorf("envelope directory is %04o", got)
	}
	if got := mode(t, file); got != 0o600 {
		t.Errorf("envelope key is %04o", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, en := range entries {
		if strings.HasPrefix(en.Name(), tmpPrefix) {
			t.Errorf("left behind %s", en.Name())
		}
	}
	// A fresh store reads back the same key.
	again, _ := OpenEnvelopes(home)
	if got, err := again.Lookup(k.ID()); err != nil || !bytes.Equal(got.Public(), k.Public()) || !got.NotAfter.Equal(k.NotAfter) {
		t.Fatalf("lookup: %v", err)
	}
	if _, err := again.Lookup(KeyID{1}); !errors.Is(err, ErrUnknownEnvelopeKey) {
		t.Errorf("unknown id: %v", err)
	}

	for _, tc := range []struct {
		name string
		path string
		mode os.FileMode
	}{
		{"loose key", file, 0o644},
		{"open envelope directory", dir, 0o755},
		{"open identity directory", KeyDir(home), 0o755},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Chmod(tc.path, tc.mode); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(tc.path, map[bool]os.FileMode{true: 0o700, false: 0o600}[tc.path != file])
			fresh := &Envelopes{dir: PrivateDir{dir: dir}, cache: map[KeyID]*EnvelopeKey{}}
			_, err1 := fresh.Lookup(k.ID())
			_, err2 := fresh.Current(t0)
			_, err3 := OpenEnvelopes(home)
			if tc.path == KeyDir(home) {
				err1, err2 = err3, err3
			}
			for _, err := range []error{err1, err2} {
				if !errors.Is(err, ErrUnsafeKey) {
					t.Errorf("got %v", err)
				}
				if err != nil && envLeaks(err.Error(), k) {
					t.Error("the error holds the key")
				}
			}
		})
	}

	// A link where a key belongs is refused.
	elsewhere := filepath.Join(t.TempDir(), "k")
	os.Rename(file, elsewhere)
	os.Symlink(elsewhere, file)
	fresh, _ := OpenEnvelopes(home)
	if _, err := fresh.Lookup(k.ID()); !errors.Is(err, ErrUnsafeKey) {
		t.Errorf("a link: %v", err)
	}
	// A broken one says nothing of what it holds.
	os.Remove(file)
	os.WriteFile(file, []byte(`{"private_key":"U0VDUkVUU0VDUkVU"}`), 0o600)
	if _, err := fresh.Lookup(k.ID()); err == nil || strings.Contains(err.Error(), "U0VDUkVU") {
		t.Errorf("got %v", err)
	}
}

func TestPrintingAnEnvelopeKeyShowsOnlyItsID(t *testing.T) {
	k, _ := GenerateEnvelopeKey(t0)
	js, _ := json.Marshal(map[string]any{"k": k})
	for _, s := range []string{fmt.Sprint(k), fmt.Sprintf("%v %+v %#v %s %x %q", k, k, k, k, k, k), fmt.Sprintf("%v", *k), string(js)} {
		if envLeaks(s, k) {
			t.Errorf("%q shows the key", s)
		}
		if !strings.Contains(s, k.ID().String()) {
			t.Errorf("%q doesn't say which key", s)
		}
	}
}

func TestEnvelopeKeysRotateWeeklyAndArePrunedAfterTheirGrace(t *testing.T) {
	e, _ := OpenEnvelopes(t.TempDir())
	first, _ := e.Current(t0)
	if same, _ := e.Current(t0.Add(EnvelopeKeyRotation - time.Second)); same.ID() != first.ID() {
		t.Error("rotated early")
	}
	second, _ := e.Current(t0.Add(EnvelopeKeyRotation))
	if second.ID() == first.ID() {
		t.Fatal("no rotation after a week")
	}
	if want := first.NotAfter.Add(Retention + ClockSkew); !first.Keep().Equal(want) || !first.NotAfter.Equal(t0.Add(EnvelopeKeyLifetime)) {
		t.Errorf("keep %s, not after %s", first.Keep(), first.NotAfter)
	}
	if gone, _ := e.Prune(first.Keep()); len(gone) != 0 {
		t.Error("pruned at its keep, not after")
	}
	gone, err := e.Prune(first.Keep().Add(time.Second))
	if err != nil || len(gone) != 1 || gone[0] != first.ID() {
		t.Fatalf("pruned %v %v", gone, err)
	}
	if _, err := e.Lookup(first.ID()); !errors.Is(err, ErrUnknownEnvelopeKey) {
		t.Errorf("still there: %v", err)
	}
	if all, _ := e.All(); len(all) != 1 || all[0].ID() != second.ID() {
		t.Errorf("left %v", all)
	}
}

func TestBundlesVerifyOnlyAsSigned(t *testing.T) {
	id, _ := GenerateKey()
	other, _ := GenerateKey()
	k, _ := GenerateEnvelopeKey(t0)
	b, err := NewBundle(id, "priya-mac", k)
	if err != nil {
		t.Fatal(err)
	}
	wire := b.Marshal()
	parsed, err := ParseBundle(wire)
	if err != nil || parsed.Verify(id.Public()) != nil {
		t.Fatalf("round trip: %v", err)
	}
	if parsed.Device != "priya-mac" || parsed.KeyID != k.ID() || !parsed.NotBefore.Equal(k.NotBefore) || !parsed.NotAfter.Equal(k.NotAfter) {
		t.Errorf("got %+v", parsed)
	}
	if err := parsed.Verify(other.Public()); !errors.Is(err, ErrBadBundle) {
		t.Errorf("another key: %v", err)
	}
	for i := range wire {
		bad := bytes.Clone(wire)
		bad[i] ^= 1
		if p, err := ParseBundle(bad); err == nil && p.Verify(id.Public()) == nil {
			t.Errorf("flipping byte %d still verifies", i)
		}
	}
	for _, n := range []int{0, 1, len(wire) - 1} {
		if _, err := ParseBundle(wire[:n]); !errors.Is(err, ErrBadBundle) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	if !b.ValidAt(t0) || !b.ValidAt(t0.Add(-ClockSkew)) || b.ValidAt(t0.Add(-ClockSkew-time.Second)) || b.ValidAt(b.NotAfter) {
		t.Error("validity")
	}
	k2, _ := GenerateEnvelopeKey(t0.Add(EnvelopeKeyRotation))
	b2, _ := NewBundle(id, "priya-mac", k2)
	if got, ok := NewestValid([]Bundle{b2, b}, t0.Add(time.Hour)); !ok || got.KeyID != b.KeyID {
		t.Error("a bundle not yet valid was chosen")
	}
	if got, ok := NewestValid([]Bundle{b, b2}, t0.Add(EnvelopeKeyRotation+time.Hour)); !ok || got.KeyID != b2.KeyID {
		t.Error("the newest valid wasn't chosen")
	}
	if _, ok := NewestValid([]Bundle{b, b2}, b2.NotAfter); ok {
		t.Error("an expired bundle was chosen")
	}
}

func TestASuccessionNeedsBothKeys(t *testing.T) {
	old, _ := GenerateKey()
	next, _ := GenerateKey()
	other, _ := GenerateKey()
	s := NewSuccession(old, next, t0)
	wire := s.Marshal()
	parsed, err := ParseSuccession(wire)
	if err != nil || parsed.Verify(old.Public()) != nil || !parsed.TS.Equal(t0) {
		t.Fatalf("round trip: %v", err)
	}
	if err := parsed.Verify(other.Public()); !errors.Is(err, ErrBadSuccession) {
		t.Errorf("against another key: %v", err)
	}
	for i := range wire {
		bad := bytes.Clone(wire)
		bad[i] ^= 1
		if p, err := ParseSuccession(bad); err == nil && p.Verify(old.Public()) == nil {
			t.Errorf("flipping byte %d still verifies", i)
		}
	}
	// Signed by the old key alone: naming a key one doesn't hold.
	forged := NewSuccession(old, other, t0)
	forged.NewPub = next.Public()
	if err := forged.Verify(old.Public()); !errors.Is(err, ErrBadSuccession) {
		t.Errorf("forged: %v", err)
	}
}

func TestRotationMakesANewEnvelopeKey(t *testing.T) {
	home := t.TempDir()
	if _, err := DeviceKey(home); err != nil {
		t.Fatal(err)
	}
	before, err := CurrentBundle(home, "priya-mac", t0)
	if err != nil {
		t.Fatal(err)
	}
	_, next, err := RotateDeviceKey(home, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	after, err := CurrentBundle(home, "priya-mac", t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if after.KeyID == before.KeyID || after.Verify(next.Public()) != nil {
		t.Error("the bundle after a rotation isn't a new key signed by the new identity")
	}
	// The old envelope key stays for what is in flight to it.
	e, _ := OpenEnvelopes(home)
	if _, err := e.Lookup(before.KeyID); err != nil {
		t.Errorf("the old envelope key went: %v", err)
	}
}

func TestPrivateDirRefusesNamesOutsideIt(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"", ".", "..", "a/b"} {
		if _, err := OpenPrivateDir(home, name); err == nil {
			t.Errorf("opened %q", name)
		}
	}
	d, err := OpenPrivateDir(home, "peers")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../device.key", "lock", "tmp-x", ".."} {
		if err := d.WriteFile(name, []byte("x")); err == nil {
			t.Errorf("wrote %q", name)
		}
	}
	if err := d.CreateFile("a", []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateFile("a", []byte("2")); !errors.Is(err, os.ErrExist) {
		t.Errorf("second create: %v", err)
	}
	if data, _ := d.ReadFile("a", 10); string(data) != "1" {
		t.Errorf("got %q", data)
	}
	if _, err := d.ReadFile("a", 0); err == nil {
		t.Error("read past its limit")
	}
}

// Lookups racing a prune never leave a deleted key in memory.
func TestALookupRacingAPruneDoesntKeepTheKey(t *testing.T) {
	e, _ := OpenEnvelopes(t.TempDir())
	old, _ := e.Current(t0)
	e.Current(t0.Add(EnvelopeKeyRotation))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			e.Lookup(old.ID())
		}
	}()
	if _, err := e.Prune(old.Keep().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	<-done
	if _, err := e.Lookup(old.ID()); !errors.Is(err, ErrUnknownEnvelopeKey) {
		t.Errorf("after the prune: %v", err)
	}
}

func TestHoldLockIsExclusiveUntilReleased(t *testing.T) {
	d, _ := OpenPrivateDir(t.TempDir(), "peers")
	release, err := d.HoldLock("x.lock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.HoldLock("x.lock"); !errors.Is(err, ErrInUse) {
		t.Errorf("second hold: %v", err)
	}
	release()
	again, err := d.HoldLock("x.lock")
	if err != nil {
		t.Errorf("after release: %v", err)
	}
	again()
}

func TestAKeyAnotherStorePrunedIsGoneFromMemoryToo(t *testing.T) {
	home := filepath.Join(t.TempDir(), "omni")
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	running, err := OpenEnvelopes(home)
	if err != nil {
		t.Fatal(err)
	}
	old, err := running.Current(now.Add(-30 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := running.Current(now); err != nil {
		t.Fatal(err)
	}
	// The running store has the old key in memory.
	if _, err := running.Lookup(old.ID()); err != nil {
		t.Fatal(err)
	}
	other, err := OpenEnvelopes(home)
	if err != nil {
		t.Fatal(err)
	}
	if gone, err := other.Prune(now); err != nil || len(gone) != 1 || gone[0] != old.ID() {
		t.Fatalf("pruned %v, %v", gone, err)
	}
	if _, err := running.Lookup(old.ID()); !errors.Is(err, ErrUnknownEnvelopeKey) {
		t.Fatalf("the running store still opens with a pruned key: %v", err)
	}
}
