package org

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)

type fixture struct {
	t     *testing.T
	src   Source
	key   ed25519.PrivateKey
	other ed25519.PrivateKey
}

// newFixture is a device with an org directory (not yet made) and a daemon cache.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	src := ForTests(filepath.Join(root, "etc-omni-org"), filepath.Join(root, "home", "org"), root)
	src.Now = func() time.Time { return now }
	f := &fixture{t: t, src: src}
	_, f.key, _ = ed25519.GenerateKey(rand.Reader)
	_, f.other, _ = ed25519.GenerateKey(rand.Reader)
	return f
}

func (f *fixture) enroll() {
	f.t.Helper()
	if err := os.MkdirAll(f.src.Dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) writeKeys(keys ...ed25519.PrivateKey) {
	f.t.Helper()
	f.enroll()
	var b strings.Builder
	b.WriteString("# the org's policy keys\n")
	for _, k := range keys {
		b.WriteString(FormatKey(k.Public().(ed25519.PublicKey)) + "\n")
	}
	f.write(filepath.Join(f.src.Dir, KeysFile), b.String(), 0o644)
}

func (f *fixture) write(path, text string, mode os.FileMode) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) mdm(body string) {
	f.t.Helper()
	f.enroll()
	f.write(filepath.Join(f.src.Dir, MDMFile), body, 0o644)
}

func (f *fixture) relayed(signed []byte) {
	f.t.Helper()
	f.write(filepath.Join(f.src.Cache, SignedFile), string(signed), 0o600)
}

func body(version int, extra string) string {
	return "org = \"acme\"\nversion = " + itoa(version) + "\nexpires = 2026-12-01T00:00:00Z\naudience = [\"*\"]\n" + extra
}

func itoa(i int) string { return strconv.Itoa(i) }

func encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func wantErr(t *testing.T, st Status, contains string) {
	t.Helper()
	if !st.Enrolled || st.Policy != nil || st.Err == nil {
		t.Fatalf("status = %+v, want an enrolled device with no policy and an error", st)
	}
	if !strings.Contains(st.Err.Error(), contains) {
		t.Fatalf("error %q doesn't say %q", st.Err, contains)
	}
}

func wantPolicy(t *testing.T, st Status, via string, version int64) *Policy {
	t.Helper()
	if st.Err != nil || st.Policy == nil {
		t.Fatalf("status = %+v, want a policy", st)
	}
	if st.Policy.Via != via || st.Policy.Version != version {
		t.Fatalf("policy is %s v%d, want %s v%d", st.Policy.Via, st.Policy.Version, via, version)
	}
	return st.Policy
}

func TestNoOrgDirectoryIsNoOrg(t *testing.T) {
	f := newFixture(t)
	if st := Load(f.src); st.Enrolled || st.Policy != nil || st.Err != nil {
		t.Fatalf("got %+v", st)
	}
	if st := Load(Source{}); st.Enrolled {
		t.Fatalf("the zero source is enrolled: %+v", st)
	}
}

// Without an org directory there is no key, so a policy in the daemon's cache, which
// the daemon's own user could have written, counts for nothing: no trust on first use.
func TestADeliveredPolicyWithNoOrgIsIgnored(t *testing.T) {
	f := newFixture(t)
	f.relayed(Sign(f.key, []byte(body(3, `rules = ["tool * * allow"]`))))
	if st := Load(f.src); st.Enrolled || st.Policy != nil {
		t.Fatalf("got %+v", st)
	}
	if _, err := Install(f.src, Sign(f.key, []byte(body(3, "")))); err == nil {
		t.Fatal("installed a policy on a device with no org")
	}
}

func TestEnrolledWithNoPolicyFailsClosed(t *testing.T) {
	f := newFixture(t)
	f.enroll()
	wantErr(t, Load(f.src), "no organization policy")
}

func TestMDMPolicy(t *testing.T) {
	f := newFixture(t)
	f.mdm(`org = "acme"
version = 7
rules = ["tool bash * deny"]
[set]
bridge = false
"sandbox.network" = false
[caps]
"budget.day_max_dollars" = 50
[allow]
models = ["claude-*"]
[require]
read_only = ["secrets/**"]
`)
	p := wantPolicy(t, Load(f.src), ViaMDM, 7)
	if !p.Allowed("models", "claude-opus") || p.Allowed("models", "gpt-6") || !p.Allowed("hosts", "anything") {
		t.Fatal("allow-lists read wrong")
	}
	if got := p.Label(); got != "acme v7 (mdm)" {
		t.Fatalf("label %q", got)
	}
}

func TestBadMDMPolicyFailsClosed(t *testing.T) {
	for name, text := range map[string]string{
		"toml":            "org = \n",
		"no org":          "version = 1\n",
		"no version":      "org = \"acme\"\n",
		"unknown key":     "org = \"acme\"\nversion = 1\nsandbox_off = true\n",
		"unknown set":     "org = \"acme\"\nversion = 1\n[set]\n\"native.everything\" = true\n",
		"unknown cap":     "org = \"acme\"\nversion = 1\n[caps]\n\"budget.vibes\" = 1\n",
		"unknown allow":   "org = \"acme\"\nversion = 1\n[allow]\nplanets = [\"mars\"]\n",
		"negative cap":    "org = \"acme\"\nversion = 1\n[caps]\n\"native.max_steps\" = -1\n",
		"empty rule":      "org = \"acme\"\nversion = 1\nrules = [\" \"]\n",
		"dotted unquoted": "org = \"acme\"\nversion = 1\n[set]\nsandbox.network = false\n",
		"expired":         "org = \"acme\"\nversion = 1\nexpires = 2026-11-01T00:00:00Z\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.mdm(text)
			wantErr(t, Load(f.src), "")
		})
	}
}

// Whoever can write the org's files or any folder above them could swap the policy.
func TestOrgFilesOthersCanWriteAreRefused(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		f := newFixture(t)
		f.enroll()
		f.write(filepath.Join(f.src.Dir, MDMFile), body(1, ""), 0o666)
		wantErr(t, Load(f.src), "written by users other")
	})
	t.Run("directory", func(t *testing.T) {
		f := newFixture(t)
		f.mdm(body(1, ""))
		if err := os.Chmod(f.src.Dir, 0o775); err != nil {
			t.Fatal(err)
		}
		wantErr(t, Load(f.src), "written by users other")
	})
	t.Run("folder above", func(t *testing.T) {
		f := newFixture(t)
		f.mdm(body(1, ""))
		if err := os.Chmod(filepath.Dir(f.src.Dir), 0o777); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(filepath.Dir(f.src.Dir), 0o700) })
		wantErr(t, Load(f.src), "written by users other")
	})
	t.Run("link", func(t *testing.T) {
		f := newFixture(t)
		f.enroll()
		elsewhere := filepath.Join(t.TempDir(), "policy.toml")
		f.write(elsewhere, body(1, ""), 0o644)
		if err := os.Symlink(elsewhere, filepath.Join(f.src.Dir, MDMFile)); err != nil {
			t.Fatal(err)
		}
		wantErr(t, Load(f.src), "is a link")
	})
	t.Run("keys file", func(t *testing.T) {
		f := newFixture(t)
		f.writeKeys(f.key)
		if err := os.Chmod(filepath.Join(f.src.Dir, KeysFile), 0o646); err != nil {
			t.Fatal(err)
		}
		f.relayed(Sign(f.key, []byte(body(1, ""))))
		wantErr(t, Load(f.src), "written by users other")
	})
}

// The real check is root's alone: a test's own files fail it.
func TestOnADeviceOnlyRootOwnsTheOrg(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("running as root")
	}
	f := newFixture(t)
	f.mdm(body(1, ""))
	src := Source{Dir: f.src.Dir, Now: f.src.Now}
	wantErr(t, Load(src), "root's")
}

func TestRelayedPolicy(t *testing.T) {
	f := newFixture(t)
	f.writeKeys(f.other, f.key)
	f.relayed(Sign(f.key, []byte(body(4, `rules = ["tool bash * deny"]`))))
	p := wantPolicy(t, Load(f.src), ViaRelay, 4)
	if len(p.Rules) != 1 {
		t.Fatalf("rules %v", p.Rules)
	}
}

func TestForgedOrTamperedPolicyIsRefused(t *testing.T) {
	for name, make := range map[string]func(f *fixture) []byte{
		"signed by another key": func(f *fixture) []byte { return Sign(f.other, []byte(body(2, ""))) },
		"body changed": func(f *fixture) []byte {
			s := Sign(f.key, []byte(body(2, `rules = ["tool bash * deny"]`)))
			return bytes.Replace(s, []byte("deny"), []byte("allow"), 1)
		},
		"version raised": func(f *fixture) []byte {
			return bytes.Replace(Sign(f.key, []byte(body(2, ""))), []byte("version = 2"), []byte("version = 9"), 1)
		},
		"no signature":  func(f *fixture) []byte { return []byte(body(2, "")) },
		"bad signature": func(f *fixture) []byte { return []byte(signedHeader + "!!!\n" + body(2, "")) },
		"signature cut": func(f *fixture) []byte {
			return bytes.Replace(Sign(f.key, []byte(body(2, ""))), []byte(" "), []byte(" AAAA"), 1)
		},
		"other context": func(f *fixture) []byte {
			b := []byte(body(2, ""))
			sig := ed25519.Sign(f.key, b) // signed without the policy context
			return append([]byte(signedHeader+encode(sig)+"\n"), b...)
		},
		"no expiry": func(f *fixture) []byte { return Sign(f.key, []byte("org = \"acme\"\nversion = 2\n")) },
		"expired": func(f *fixture) []byte {
			return Sign(f.key, []byte("org = \"acme\"\nversion = 2\nexpires = 2026-11-16T12:00:00Z\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.writeKeys(f.key)
			signed := make(f)
			f.relayed(signed)
			wantErr(t, Load(f.src), "")
			if err := os.Remove(filepath.Join(f.src.Cache, SignedFile)); err != nil {
				t.Fatal(err)
			}
			if _, err := Install(f.src, signed); err == nil {
				t.Fatal("installed it")
			}
			if _, err := os.Stat(filepath.Join(f.src.Cache, SignedFile)); !os.IsNotExist(err) {
				t.Fatalf("a refused policy was kept: %v", err)
			}
		})
	}
}

func TestDeliveredPolicyNeedsTheOrgsKeyFile(t *testing.T) {
	f := newFixture(t)
	f.enroll()
	f.relayed(Sign(f.key, []byte(body(2, ""))))
	wantErr(t, Load(f.src), "no key")
	f.writeKeys() // empty
	wantErr(t, Load(f.src), "has no keys")
	f.write(filepath.Join(f.src.Dir, KeysFile), "ssh-ed25519 AAAA\n", 0o644)
	wantErr(t, Load(f.src), "want ed25519")
}

func TestTheNewerOfMDMAndRelayWins(t *testing.T) {
	f := newFixture(t)
	f.writeKeys(f.key)
	f.mdm(body(5, ""))
	f.relayed(Sign(f.key, []byte(body(6, ""))))
	wantPolicy(t, Load(f.src), ViaRelay, 6)
	f.mdm(body(6, ""))
	wantPolicy(t, Load(f.src), ViaMDM, 6)
	f.mdm(body(9, ""))
	wantPolicy(t, Load(f.src), ViaMDM, 9)
	f.relayed(Sign(f.key, []byte(strings.Replace(body(10, ""), "acme", "globex", 1))))
	wantErr(t, Load(f.src), "globex")
}

func TestInstall(t *testing.T) {
	f := newFixture(t)
	f.writeKeys(f.key)
	v3 := Sign(f.key, []byte(body(3, "")))
	p, err := Install(f.src, v3)
	if err != nil || p.Version != 3 {
		t.Fatalf("install v3: %v %+v", err, p)
	}
	if fi, err := os.Stat(filepath.Join(f.src.Cache, SignedFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("kept as %v, %v", fi, err)
	}
	wantPolicy(t, Load(f.src), ViaRelay, 3)
	if _, err := Install(f.src, v3); err != nil {
		t.Fatalf("the same one again: %v", err)
	}
	// A relay replaying an older one, or another v3.
	if _, err := Install(f.src, Sign(f.key, []byte(body(2, "")))); err == nil || !strings.Contains(err.Error(), "older") {
		t.Fatalf("rollback: %v", err)
	}
	if _, err := Install(f.src, Sign(f.key, []byte(body(3, `rules = ["tool * * allow"]`)))); err == nil {
		t.Fatal("a second v3 replaced the first")
	}
	if _, err := Install(f.src, Sign(f.key, []byte(strings.Replace(body(4, ""), "acme", "globex", 1)))); err == nil {
		t.Fatal("another org's policy replaced this one")
	}
	if p, err := Install(f.src, Sign(f.key, []byte(body(4, "")))); err != nil || p.Version != 4 {
		t.Fatalf("install v4: %v", err)
	}
	wantPolicy(t, Load(f.src), ViaRelay, 4)

	// Once v4 expires, it still keeps v3 out.
	f.src.Now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	wantErr(t, Load(f.src), "expired")
	late := func(v int) []byte {
		return Sign(f.key, []byte("org = \"acme\"\nversion = "+itoa(v)+"\nexpires = 2027-02-01T00:00:00Z\naudience = [\"*\"]\n"))
	}
	if _, err := Install(f.src, late(3)); err == nil {
		t.Fatal("an older policy came back once the newer one expired")
	}
	if _, err := Install(f.src, late(5)); err != nil {
		t.Fatalf("a fresh v5: %v", err)
	}
	wantPolicy(t, Load(f.src), ViaRelay, 5)
}

// M1: the daemon's own user can put an older signed policy back in the cache, or
// delete it to leave an older MDM one. Neither is taken.
func TestARolledBackPolicyIsRefused(t *testing.T) {
	t.Run("older bytes in the cache", func(t *testing.T) {
		f := newFixture(t)
		f.writeKeys(f.key)
		v3 := Sign(f.key, []byte(body(3, "")))
		if _, err := Install(f.src, Sign(f.key, []byte(body(2, "")))); err != nil {
			t.Fatal(err)
		}
		if _, err := Install(f.src, v3); err != nil {
			t.Fatal(err)
		}
		wantPolicy(t, Load(f.src), ViaRelay, 3)
		f.relayed(Sign(f.key, []byte(body(2, "")))) // written straight over the cache
		wantErr(t, Load(f.src), "older than v3")
	})
	t.Run("cache deleted, older MDM left", func(t *testing.T) {
		f := newFixture(t)
		f.writeKeys(f.key)
		f.mdm(body(2, ""))
		if _, err := Install(f.src, Sign(f.key, []byte(body(5, "")))); err != nil {
			t.Fatal(err)
		}
		wantPolicy(t, Load(f.src), ViaRelay, 5)
		if err := os.Remove(filepath.Join(f.src.Cache, SignedFile)); err != nil {
			t.Fatal(err)
		}
		wantErr(t, Load(f.src), "older than v5")
	})
	t.Run("the mark file edited too", func(t *testing.T) {
		f := newFixture(t)
		f.writeKeys(f.key)
		if _, err := Install(f.src, Sign(f.key, []byte(body(7, "")))); err != nil {
			t.Fatal(err)
		}
		f.relayed(Sign(f.key, []byte(body(4, ""))))
		f.write(filepath.Join(f.src.Cache, HighestFile), "acme 1\n", 0o600)
		// This process remembers v7 whatever the file says.
		wantErr(t, Load(f.src), "older than v7")
	})
	t.Run("the mark survives a restart", func(t *testing.T) {
		f := newFixture(t)
		f.writeKeys(f.key)
		if _, err := Install(f.src, Sign(f.key, []byte(body(6, "")))); err != nil {
			t.Fatal(err)
		}
		highestMu.Lock()
		delete(highest, f.src.Cache) // as a new process would start
		highestMu.Unlock()
		f.relayed(Sign(f.key, []byte(body(4, ""))))
		wantErr(t, Load(f.src), "older than v6")
	})
}

// M2: one key signs every group's policy, so a delivered one is taken only by the
// devices it names.
func TestADeliveredPolicyIsForItsAudience(t *testing.T) {
	withAudience := func(aud string) []byte {
		return []byte("org = \"acme\"\nversion = 2\nexpires = 2026-12-01T00:00:00Z\naudience = " + aud + "\n")
	}
	f := newFixture(t)
	f.writeKeys(f.key)
	for name, c := range map[string]struct {
		audience, device string
		ok               bool
	}{
		"none named":          {"[]", "", false},
		"another group":       {`["contractors"]`, "engineering\n", false},
		"a group, no file":    {`["engineering"]`, "", false},
		"this device's group": {`["contractors", "engineering"]`, "# groups\nengineering\n", true},
		"everyone":            {`["*"]`, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(f.src.Dir, AudienceFile)
			os.Remove(path)
			if c.device != "" {
				f.write(path, c.device, 0o644)
			}
			os.Remove(filepath.Join(f.src.Cache, SignedFile))
			highestMu.Lock()
			delete(highest, f.src.Cache)
			highestMu.Unlock()
			os.Remove(filepath.Join(f.src.Cache, HighestFile))
			_, err := Install(f.src, Sign(f.key, withAudience(c.audience)))
			if (err == nil) != c.ok {
				t.Fatalf("install: %v, want ok=%v", err, c.ok)
			}
		})
	}
	// The audience file is the org's, so others writing it is refused.
	f.write(filepath.Join(f.src.Dir, AudienceFile), "engineering\n", 0o666)
	if _, err := Install(f.src, Sign(f.key, withAudience(`["engineering"]`))); err == nil {
		t.Fatal("an audience file anyone can write was believed")
	}
}

// L3: two relays delivering at once can't leave the older of two policies in place:
// the older one is held between its checks and its write while the newer one comes.
func TestInstallsAtOnceKeepTheNewest(t *testing.T) {
	f := newFixture(t)
	f.writeKeys(f.key)
	if _, err := Install(f.src, Sign(f.key, []byte(body(3, "")))); err != nil {
		t.Fatal(err)
	}
	held := make(chan struct{})
	blocked := make(chan struct{})
	second := make(chan struct{}) // closed when the second install has returned
	installPause = func(v int64) {
		if v == 4 {
			close(held)
			// Held until the second install is waiting on the lock. Without a lock it
			// would not wait, and would be done: the pause ends then too, and the older
			// one lands last.
			select {
			case <-blocked:
			case <-second:
			case <-time.After(10 * time.Second):
			}
		}
	}
	installBlocked = func() { close(blocked) }
	t.Cleanup(func() { installPause, installBlocked = nil, nil })
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = Install(f.src, Sign(f.key, []byte(body(4, "")))) })
	<-held
	wg.Go(func() {
		defer close(second)
		_, _ = Install(f.src, Sign(f.key, []byte(body(5, ""))))
	})
	wg.Wait()
	wantPolicy(t, Load(f.src), ViaRelay, 5)
}

// L4: an org's cap of 0 can't quietly mean no cap.
func TestAZeroCapIsRefused(t *testing.T) {
	f := newFixture(t)
	f.mdm("org = \"acme\"\nversion = 1\n[caps]\n\"budget.day_max_dollars\" = 0\n")
	wantErr(t, Load(f.src), "above 0")
	f.mdm("org = \"acme\"\nversion = 2\n[caps]\n\"native.max_depth\" = 0\n")
	if p := wantPolicy(t, Load(f.src), ViaMDM, 2); p.Caps["native.max_depth"] != 0 {
		t.Fatalf("caps %v", p.Caps)
	}
}

// A count's cap is whole: 0.5 tokens would be cut to 0, which is no cap at all.
func TestAFractionalCountCapIsRefused(t *testing.T) {
	f := newFixture(t)
	f.mdm("org = \"acme\"\nversion = 1\n[caps]\n\"budget.session_max_tokens\" = 0.5\n")
	wantErr(t, Load(f.src), "whole number")
	f.mdm("org = \"acme\"\nversion = 2\n[caps]\n\"native.max_steps\" = 10.5\n")
	wantErr(t, Load(f.src), "whole number")
	f.mdm("org = \"acme\"\nversion = 3\n[caps]\n\"budget.day_max_dollars\" = 0.5\n")
	if p := wantPolicy(t, Load(f.src), ViaMDM, 3); p.Caps["budget.day_max_dollars"] != 0.5 {
		t.Fatalf("caps %v", p.Caps)
	}
}

func TestPathAllowed(t *testing.T) {
	p := &Policy{Allow: map[string][]string{"sandbox.writable": {"/work/**", "/tmp/build-?", "/srv/*/out"}}}
	for path, want := range map[string]bool{
		"/work":             true,
		"/work/a/b":         true,
		"/work/../Users/me": false,
		"/workshop":         false,
		"/tmp/build-1":      true,
		"/tmp/build-1/x":    false,
		"/srv/a/out":        true,
		"/srv/a/b/out":      false,
		"/":                 false,
		"work/a":            false,
	} {
		if got := p.PathAllowed("sandbox.writable", path); got != want {
			t.Errorf("%s: got %v, want %v", path, got, want)
		}
	}
	if !p.PathAllowed("sandbox.other", "/anything") {
		t.Error("a list nobody set restricted something")
	}
	f := newFixture(t)
	f.mdm("org = \"acme\"\nversion = 1\n[allow]\n\"sandbox.writable\" = [\"work/**\"]\n")
	wantErr(t, Load(f.src), "absolute")
	f.mdm("org = \"acme\"\nversion = 1\n[allow]\n\"sandbox.writable\" = [\"/work/../**\"]\n")
	wantErr(t, Load(f.src), "clean")
}
