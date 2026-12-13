package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/identity"
)

func TestWhoamiBeforeAndAfterTheDeviceIsNamed(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	out, stderr, err := omni(t, env, "whoami")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	key, err := identity.LoadDeviceKey(home)
	if err != nil {
		t.Fatalf("whoami didn't make the key: %v", err)
	}
	want := fmt.Sprintf("device: not named yet, going by %s\nfingerprint: %s\n", identity.DefaultDeviceName(), key.Fingerprint())
	if out != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
	if _, _, err := omni(t, env, "device", "priya-mac"); err != nil {
		t.Fatal(err)
	}
	out, _, err = omni(t, env, "whoami")
	if want := "device: priya-mac\nfingerprint: " + key.Fingerprint() + "\n"; err != nil || out != want {
		t.Errorf("got %q %v, want %q", out, err, want)
	}
	out, _, err = omni(t, env, "whoami", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var w whoami
	if err := json.Unmarshal([]byte(out), &w); err != nil {
		t.Fatal(err)
	}
	if w.SchemaVersion != 1 || w.Device != "priya-mac" || !w.Named || w.Algorithm != "ed25519" || w.Fingerprint != key.Fingerprint() ||
		w.PublicKey == "" || w.Previous == nil || len(w.Previous) != 0 {
		t.Errorf("got %s", out)
	}
	if !strings.Contains(out, `"previous": []`) {
		t.Errorf("previous isn't an empty list: %s", out)
	}
}

func TestRotateKeyAsksAndKeepsTheOldOne(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	if _, stderr, err := omni(t, env, "device", "rotate-key", "--yes"); err == nil || !strings.Contains(stderr, "omni whoami makes one") {
		t.Errorf("rotating no key: %v %s", err, stderr)
	}
	if _, _, err := omni(t, env, "whoami"); err != nil {
		t.Fatal(err)
	}
	first, _ := identity.LoadDeviceKey(home)
	// No terminal, so no yes.
	if _, stderr, err := omni(t, env, "device", "rotate-key"); err == nil || !strings.Contains(stderr, "or --yes") {
		t.Errorf("rotated without a yes: %v %s", err, stderr)
	}
	if k, _ := identity.LoadDeviceKey(home); !k.Public().Equal(first.Public()) {
		t.Fatal("the key changed without a yes")
	}
	out, stderr, err := omni(t, env, "device", "rotate-key", "--yes")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	second, _ := identity.LoadDeviceKey(home)
	if second.Public().Equal(first.Public()) {
		t.Fatal("not rotated")
	}
	if want := "rotated: " + first.Fingerprint() + "\nfingerprint: " + second.Fingerprint() + "\n"; out != want {
		t.Errorf("got %q want %q", out, want)
	}
	out, _, err = omni(t, env, "whoami")
	if err != nil || !strings.Contains(out, "fingerprint: "+second.Fingerprint()+"\nprevious: "+first.Fingerprint()+" retired ") {
		t.Errorf("%v: %s", err, out)
	}
	// The rotation carries a statement both keys signed, for peers to re-pin on.
	out, _, err = omni(t, env, "whoami", "--json")
	var w struct {
		Previous []identity.Rotation `json:"previous"`
	}
	if err != nil || json.Unmarshal([]byte(out), &w) != nil || len(w.Previous) != 1 {
		t.Fatalf("%v: %s", err, out)
	}
	if st, ok, err := w.Previous[0].Statement(); err != nil || !ok || st.Verify(first.Public()) != nil || !st.NewPub.Equal(second.Public()) {
		t.Errorf("succession: %v %v", ok, err)
	}
	if _, stderr, err := omni(t, env, "device", "rotate-key"); err == nil || !strings.Contains(stderr, "or --yes") {
		t.Errorf("%v %s", err, stderr)
	}
	// rotate-key is a verb, never a name.
	if _, _, err := omni(t, env, "device", "rotate-key", "extra"); err == nil {
		t.Error("an extra argument was taken")
	}
	if n, _, _ := identity.DeviceName(home); n != "" {
		t.Errorf("named %q", n)
	}
}

func TestTwoFirstRunsAtOnceMakeOneKey(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	outs := make([]string, 4)
	var wg sync.WaitGroup
	for i := range outs {
		wg.Go(func() {
			out, stderr, err := omni(t, env, "whoami")
			if err != nil {
				t.Errorf("%v: %s", err, stderr)
			}
			outs[i] = out
		})
	}
	wg.Wait()
	for _, out := range outs[1:] {
		if out != outs[0] {
			t.Errorf("%q and %q", out, outs[0])
		}
	}
}

func TestAWhoamiOfALooseKeySaysHowToFixIt(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	if _, _, err := omni(t, env, "whoami"); err != nil {
		t.Fatal(err)
	}
	key, _ := identity.LoadDeviceKey(home)
	path := filepath.Join(identity.KeyDir(home), "device.key")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := omni(t, env, "whoami")
	if err == nil || out != "" || !strings.Contains(stderr, "chmod 0600 "+path) {
		t.Errorf("%v %q %q", err, out, stderr)
	}
	for _, f := range key.SecretForms() {
		if strings.Contains(stderr, f) {
			t.Error("the error holds the key")
		}
	}
}

// A wrapped agent's tools are kept out of the key's directory as they are out of the
// run directory.
func TestWrappedAgentsAreKeptFromTheKey(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	dir, userHome := agentHome(t, home)
	keys := identity.KeyDir(home)
	for _, agent := range []string{"claude", "codex"} {
		out, err := runOmni(t, home, t.TempDir(), dir, userHome, "--dry-run", agent)
		if err != nil || !strings.Contains(out, keys) {
			t.Errorf("%s: %v: %s", agent, err, out)
		}
	}
}
