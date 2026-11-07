package identity

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestTheFirstRunMakesAPrivateKeyAndLaterOnesReuseIt(t *testing.T) {
	home := filepath.Join(t.TempDir(), "omni")
	if _, err := LoadDeviceKey(home); !errors.Is(err, ErrNoKey) {
		t.Fatalf("a new home has a key: %v", err)
	}
	first, err := DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	dir := KeyDir(home)
	if got := mode(t, dir); got != 0o700 {
		t.Errorf("key directory is %04o", got)
	}
	if got := mode(t, filepath.Join(dir, keyFile)); got != 0o600 {
		t.Errorf("key file is %04o", got)
	}
	again, err := DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Public().Equal(first.Public()) {
		t.Error("the second run made another key")
	}
	loaded, err := LoadDeviceKey(home)
	if err != nil || !loaded.Public().Equal(first.Public()) {
		t.Errorf("load: %v", err)
	}
	// The key signs, and what it signs checks against its public half.
	if sig := first.Sign([]byte("hi")); !ed25519.Verify(again.Public(), []byte("hi"), sig) {
		t.Error("signature doesn't verify")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tmpPrefix) {
			t.Errorf("left behind %s", e.Name())
		}
	}
}

func TestConcurrentFirstRunsAgreeOnOneKey(t *testing.T) {
	home := t.TempDir()
	const n = 16
	keys := make([]*Key, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			keys[i], errs[i] = DeviceKey(home)
		})
	}
	close(start)
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if !keys[i].Public().Equal(keys[0].Public()) {
			t.Fatalf("run %d got another key", i)
		}
	}
}

// Without the lock, the create still can't land twice.
func TestCreateIsExclusive(t *testing.T) {
	s := FileStore{Dir: KeyDir(t.TempDir())}
	a, _ := GenerateKey()
	b, _ := GenerateKey()
	if err := s.Create(a); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(b); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second create: %v", err)
	}
	if k, err := s.Load(); err != nil || !k.Public().Equal(a.Public()) {
		t.Errorf("the first key didn't stay: %v", err)
	}
}

func TestALooseKeyIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(home string) string
		mode os.FileMode
		fix  string
	}{
		{"group-readable file", func(h string) string { return filepath.Join(KeyDir(h), keyFile) }, 0o640, "chmod 0600"},
		{"world-readable file", func(h string) string { return filepath.Join(KeyDir(h), keyFile) }, 0o604, "chmod 0600"},
		{"open directory", KeyDir, 0o755, "chmod 0700"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			k, err := DeviceKey(home)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(tc.path(home), tc.mode); err != nil {
				t.Fatal(err)
			}
			for what, f := range map[string]func() error{
				"DeviceKey":     func() error { _, err := DeviceKey(home); return err },
				"LoadDeviceKey": func() error { _, err := LoadDeviceKey(home); return err },
				"Rotate":        func() error { _, _, err := RotateDeviceKey(home, time.Now()); return err },
			} {
				err := f()
				if !errors.Is(err, ErrUnsafeKey) || !strings.Contains(err.Error(), tc.fix+" "+tc.path(home)) {
					t.Errorf("%s: %v", what, err)
				}
				if err != nil && leaks(err.Error(), k) {
					t.Errorf("%s: the error holds the key", what)
				}
			}
		})
	}
}

func TestAKeyThatIsALinkIsRefused(t *testing.T) {
	home := t.TempDir()
	if _, err := DeviceKey(home); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(KeyDir(home), keyFile)
	elsewhere := filepath.Join(t.TempDir(), "k")
	if err := os.Rename(path, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Fatal(err)
	}
	if _, err := DeviceKey(home); !errors.Is(err, ErrUnsafeKey) {
		t.Errorf("got %v", err)
	}
}

func TestABrokenKeyFileSaysNothingOfWhatItHolds(t *testing.T) {
	home := t.TempDir()
	if _, err := DeviceKey(home); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(KeyDir(home), keyFile)
	secret := "-----BEGIN PRIVATE KEY-----\nTUZPU0VDUkVUVkFMVUU=\n-----END PRIVATE KEY-----\n"
	if err := os.WriteFile(path, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := DeviceKey(home)
	if err == nil || strings.Contains(err.Error(), "TUZPU0VDUkVUVkFMVUU") {
		t.Errorf("got %v", err)
	}
}

func TestRotationKeepsARecordOfTheOldKey(t *testing.T) {
	home := t.TempDir()
	first, err := DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	old, second, err := RotateDeviceKey(home, at)
	if err != nil {
		t.Fatal(err)
	}
	if !old.Public().Equal(first.Public()) || second.Public().Equal(first.Public()) {
		t.Fatal("rotation didn't replace the key")
	}
	if now, err := DeviceKey(home); err != nil || !now.Public().Equal(second.Public()) {
		t.Fatalf("the new key isn't the one in use: %v", err)
	}
	if got := mode(t, filepath.Join(KeyDir(home), keyFile)); got != 0o600 {
		t.Errorf("rotated key is %04o", got)
	}
	_, third, err := RotateDeviceKey(home, at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := Rotations(home)
	if err != nil {
		t.Fatal(err)
	}
	// Each rotation has a statement, signed by both keys, that the next replaced it.
	for i, pair := range [][2]*Key{{first, second}, {second, third}} {
		st, ok, err := rs[i].Statement()
		if err != nil || !ok || st.Verify(pair[0].Public()) != nil || !st.NewPub.Equal(pair[1].Public()) || !st.TS.Equal(rs[i].RetiredAt) {
			t.Errorf("rotation %d: statement %v %v", i, ok, err)
		}
		rs[i].Succession = ""
	}
	want := []Rotation{
		{RetiredAt: at, PublicKey: base64.StdEncoding.EncodeToString(first.Public()), Fingerprint: first.Fingerprint(), ReplacedBy: second.Fingerprint()},
		{RetiredAt: at.Add(time.Hour), PublicKey: base64.StdEncoding.EncodeToString(second.Public()), Fingerprint: second.Fingerprint(), ReplacedBy: third.Fingerprint()},
	}
	if fmt.Sprint(rs) != fmt.Sprint(want) {
		t.Errorf("got %+v\nwant %+v", rs, want)
	}
	record, _ := os.ReadFile(filepath.Join(KeyDir(home), rotationsFile))
	for _, k := range []*Key{first, second, third} {
		if leaks(string(record), k) {
			t.Error("the record holds a private key")
		}
	}
}

func TestARotationThatFailsMidwayLeavesTheOldKey(t *testing.T) {
	home := t.TempDir()
	first, err := DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	swapKey = func(string, string) error { return errors.New("disk full") }
	t.Cleanup(func() { swapKey = os.Rename })
	if _, _, err := RotateDeviceKey(home, time.Now()); err == nil || !strings.Contains(err.Error(), first.Fingerprint()) {
		t.Fatalf("got %v", err)
	}
	swapKey = os.Rename
	if k, err := DeviceKey(home); err != nil || !k.Public().Equal(first.Public()) {
		t.Fatalf("the old key isn't usable: %v", err)
	}
	if rs, err := Rotations(home); err != nil || len(rs) != 0 {
		t.Errorf("a rotation that failed is on record: %v %v", rs, err)
	}
	entries, _ := os.ReadDir(KeyDir(home))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tmpPrefix) {
			t.Errorf("left behind %s", e.Name())
		}
	}
}

// A crash after the record was written and before the key was swapped leaves a record
// naming the key still in use. It doesn't count, and the next rotation drops it.
func TestARecordOfARotationThatDidntHappenIsLeftOut(t *testing.T) {
	home := t.TempDir()
	first, err := DeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	ghost, _ := GenerateKey()
	stale := []Rotation{{RetiredAt: time.Now().UTC().Truncate(time.Second), PublicKey: "x", Fingerprint: first.Fingerprint(), ReplacedBy: ghost.Fingerprint()}}
	if err := writeRotations(KeyDir(home), stale); err != nil {
		t.Fatal(err)
	}
	// And a temporary file of a key being written when it crashed.
	if err := os.WriteFile(filepath.Join(KeyDir(home), tmpPrefix+"123"), []byte("-----BEGIN PRIV"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rs, err := Rotations(home); err != nil || len(rs) != 0 {
		t.Fatalf("got %v %v", rs, err)
	}
	if _, _, err := RotateDeviceKey(home, time.Now()); err != nil {
		t.Fatal(err)
	}
	rs, err := Rotations(home)
	if err != nil || len(rs) != 1 || rs[0].ReplacedBy == ghost.Fingerprint() {
		t.Errorf("got %+v %v", rs, err)
	}
	if _, err := os.Stat(filepath.Join(KeyDir(home), tmpPrefix+"123")); !os.IsNotExist(err) {
		t.Errorf("a crashed write's file stayed: %v", err)
	}
}

func TestConcurrentRotationsEachRetireOneKey(t *testing.T) {
	home := t.TempDir()
	if _, err := DeviceKey(home); err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if _, _, err := RotateDeviceKey(home, time.Now()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	rs, err := Rotations(home)
	if err != nil || len(rs) != n {
		t.Fatalf("%d rotations on record: %v", len(rs), err)
	}
	current, _ := LoadDeviceKey(home)
	for i := 1; i < n; i++ {
		if rs[i].Fingerprint != rs[i-1].ReplacedBy {
			t.Errorf("the record breaks at %d", i)
		}
	}
	if rs[n-1].ReplacedBy != current.Fingerprint() {
		t.Error("the record doesn't end at the key in use")
	}
}

func TestTheFingerprintIsDocumentedSHA256(t *testing.T) {
	k, _ := GenerateKey()
	sum := sha256.Sum256(k.Public())
	want := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
	if k.Fingerprint() != want || len(want) != len("SHA256:")+43 {
		t.Errorf("got %s want %s", k.Fingerprint(), want)
	}
}

func TestPrintingAKeyShowsOnlyItsFingerprint(t *testing.T) {
	k, _ := GenerateKey()
	js, _ := json.Marshal(map[string]any{"k": k})
	for _, s := range []string{
		fmt.Sprint(k), fmt.Sprintf("%v %+v %#v %s %x %q", k, k, k, k, k, k), fmt.Sprintf("%v", *k), string(js),
	} {
		if leaks(s, k) {
			t.Errorf("%q shows the key", s)
		}
	}
	if !strings.Contains(fmt.Sprint(k), k.Fingerprint()) {
		t.Error("printing it doesn't say which key")
	}
}

// leaks says whether text holds the private key in any of the ways it is spelled.
func leaks(text string, k *Key) bool {
	seed := k.priv.Seed()
	forms := append(k.SecretForms(), string(seed), fmt.Sprintf("%v", []byte(seed)), fmt.Sprintf("%X", []byte(seed)))
	for _, f := range forms {
		if strings.Contains(text, f) {
			return true
		}
	}
	return false
}

type someoneElses struct{ os.FileInfo }

func (someoneElses) Sys() any { return &syscall.Stat_t{Uid: uint32(os.Getuid() + 1)} }

func TestAKeySomeoneElseOwnsIsRefused(t *testing.T) {
	home := t.TempDir()
	if _, err := DeviceKey(home); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(KeyDir(home), keyFile)
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	err = checkPrivate(path, someoneElses{info}, false)
	if !errors.Is(err, ErrUnsafeKey) || !strings.Contains(err.Error(), fmt.Sprintf("chown %d %s", os.Getuid(), path)) {
		t.Errorf("got %v", err)
	}
}
