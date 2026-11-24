package daemon

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// An enrolled daemon takes the org's policy from its relay, and only one the org's
// key signed: a relay handing out a forged one, or an older one, changes nothing.
func TestPeerLinkTakesTheOrgPolicyFromTheRelay(t *testing.T) {
	me := newTestDevice(t, "me-mac")
	root := t.TempDir()
	src := org.ForTests(filepath.Join(root, "org"), org.CacheDir(me.home), root)
	if err := os.Mkdir(src.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	_, forger, _ := ed25519.GenerateKey(rand.Reader)
	if err := os.WriteFile(filepath.Join(src.Dir, org.KeysFile), []byte(org.FormatKey(key.Public().(ed25519.PublicKey))+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	policy := func(signer ed25519.PrivateKey, version, rule string) []byte {
		return org.Sign(signer, []byte("org = \"acme\"\nversion = "+version+"\nexpires = 2099-01-01T00:00:00Z\naudience = [\"*\"]\nrules = [\""+rule+"\"]\n"))
	}
	served := filepath.Join(t.TempDir(), "org-policy.signed")
	serve := func(b []byte) {
		t.Helper()
		if err := os.WriteFile(served, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	serve(policy(forger, "9", "tool bash * allow"))
	r := runRelayWith(t, "", "", func(c *relay.Config) { c.OrgPolicy = served })
	fetched := make(chan struct{}, 1024)
	startLink(t, me, []string{r.origin}, func(o *PeerLinkOptions) {
		o.org = &src
		o.orgEvery = 20 * time.Millisecond
		o.orgFetched = func() { fetched <- struct{}{} }
	})
	// afterFetches waits for n asks that began after it was called, so the file
	// served just before it has been seen and refused (or taken) by then.
	afterFetches := func(t *testing.T, fetched chan struct{}, n int) {
		t.Helper()
		for len(fetched) > 0 { // asks that may have read the file before it changed
			<-fetched
		}
		select { // one in flight when the drain ended may predate the change: not counted
		case <-fetched:
		case <-time.After(10 * time.Second):
			t.Fatal("the relay was not asked for the org policy again")
		}
		for i := 0; i < n; i++ {
			select {
			case <-fetched:
			case <-time.After(10 * time.Second):
				t.Fatal("the relay was not asked for the org policy again")
			}
		}
	}
	version := func() int64 {
		if p := org.Load(src).Policy; p != nil {
			return p.Version
		}
		return 0
	}

	afterFetches(t, fetched, 3)
	if st := org.Load(src); st.Policy != nil {
		t.Fatalf("a forged policy was taken: %+v", st.Policy)
	}
	serve(policy(key, "3", "tool bash * deny"))
	waitUntil(t, "the signed policy", 10*time.Second, func() bool { return version() == 3 })
	serve(policy(key, "2", "tool bash * allow"))
	afterFetches(t, fetched, 3)
	if v := version(); v != 3 {
		t.Fatalf("a replayed older policy replaced v3: now v%d", v)
	}
	serve(policy(key, "4", "tool bash * ask"))
	waitUntil(t, "the newer policy", 10*time.Second, func() bool { return version() == 4 })

	// The rules a session gets are the delivered ones.
	e, err := PolicyFiles{Org: src}.Of(t.Context(), event.SessionMeta{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := decideBash(t, e); got != "ask" {
		t.Fatalf("bash is %s under v4", got)
	}
}
