package daemon

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// The kill switch and who a message is from, with daemons running. The switch is
// thrown from a store opened apart from the daemon's, as the CLI does from its own
// process: the daemon is told nothing.

// pausePair is a paired a and b, each with a running link; b logs to logs.
func pausePair(t *testing.T) (r *testRelay, a, b *testDevice, la, lb *PeerLink, logs *lockedBuffer) {
	t.Helper()
	return pausePairWith(t, nil)
}

// pausePairWith is pausePair with edit changing b's link's options.
func pausePairWith(t *testing.T, edit func(*PeerLinkOptions)) (r *testRelay, a, b *testDevice, la, lb *PeerLink, logs *lockedBuffer) {
	t.Helper()
	r = runRelay(t, "", "")
	a, b = pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	logs = &lockedBuffer{}
	fast := func(o *PeerLinkOptions) { o.pauseCheck, o.recheck = 20*time.Millisecond, 100*time.Millisecond }
	la = startLink(t, a, []string{r.origin}, fast)
	lb = startLink(t, b, []string{r.origin}, func(o *PeerLinkOptions) {
		fast(o)
		if edit != nil {
			edit(o)
		}
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	waitConnected(t, la, lb)
	return
}

func heldCount(l *PeerLink, why string) int64 {
	_, in := l.Status()
	return in.Held[why]
}

func TestPausedDaemonOpensNothingAndResumesAtOnce(t *testing.T) {
	rechecks := make(chan struct{}, 1024)
	_, a, b, la, lb, logs := pausePairWith(t, func(o *PeerLinkOptions) {
		o.rechecked = func() { rechecks <- struct{}{} }
	})
	store := cliStore(t, b)
	if _, already, err := store.Pause(); err != nil || already {
		t.Fatalf("pause: %v %v", already, err)
	}
	waitUntil(t, "the daemon to show the pause", 5*time.Second, func() bool { _, in := lb.Status(); return in.Paused })

	sendNote(t, la, a, "sam-laptop", "while-paused")
	waitUntil(t, "the envelope held for the pause", 5*time.Second, func() bool { return heldCount(lb, "paused") >= 1 })
	_, in := lb.Status()
	if in.Problem != pausedProblem || in.PausedSince == "" || in.Stored != 0 || len(in.Dropped) != 0 {
		t.Fatalf("status: %+v", in)
	}
	if slices.Contains(inboxBodies(t, lb), "while-paused") {
		t.Fatal("a paused daemon stored a message")
	}
	// Held for a pause, it doesn't make the connection reconnect every recheck.
	for range 3 { // several rechecks have passed with the envelope held, and none ended the connection
		select {
		case <-rechecks:
		case <-time.After(10 * time.Second):
			t.Fatal("the held envelope was never rechecked")
		}
	}
	if n := strings.Count(logs.String(), "relay connected"); n != 1 {
		t.Fatalf("%d connections while paused, want 1:\n%s", n, logs)
	}
	if n := strings.Count(logs.String(), "inbound peer traffic paused"); n != 1 {
		t.Fatalf("the pause was logged %d times:\n%s", n, logs)
	}

	if _, was, err := store.Resume(); err != nil || !was {
		t.Fatalf("resume: %v %v", was, err)
	}
	// Nothing is sent again: the connection is made again and the relay delivers it.
	waitUntil(t, "the held message", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, lb), "while-paused") })
	waitUntil(t, "status to say resumed", 5*time.Second, func() bool { _, in := lb.Status(); return !in.Paused })
	if _, in := lb.Status(); in.Problem != "" || in.PausedSince != "" || in.Stored != 1 {
		t.Fatalf("status after resume: %+v", in)
	}
	if n := strings.Count(logs.String(), "inbound peer traffic resumed"); n != 1 {
		t.Fatalf("the resume was logged %d times:\n%s", n, logs)
	}
	checkExactlyOnce(t, lb, []string{"while-paused"})
}

func TestPauseDuringTheDaemonsStartIsLogged(t *testing.T) {
	r := runRelay(t, "", "")
	b := pairedDevice(t, "sam-laptop")
	if _, _, err := cliStore(t, b).Pause(); err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	startLink(t, b, []string{r.origin}, func(o *PeerLinkOptions) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
	})
	waitUntil(t, "the pause in the log", 5*time.Second, func() bool {
		return strings.Contains(logs.String(), "inbound peer traffic paused")
	})
}

func TestDeviceRevokedDuringAPauseIsRefusedAtResume(t *testing.T) {
	_, a, b, la, lb, _ := pausePair(t)
	store := cliStore(t, b)
	if _, _, err := store.Pause(); err != nil {
		t.Fatal(err)
	}
	sendNote(t, la, a, "sam-laptop", "sent-during-pause")
	waitUntil(t, "the envelope held", 5*time.Second, func() bool { return heldCount(lb, "paused") >= 1 })
	if _, _, err := store.RevokeName("priya-mac", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Resume(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the envelope refused as revoked", 5*time.Second, func() bool { return dropped(lb, "revoked") == 1 })
	if len(inboxBodies(t, lb)) != 0 {
		t.Fatalf("stored: %v", inboxBodies(t, lb))
	}
}

// What a message is from, for policy, is the pin's local name and key: never what
// the sender calls itself.
func TestPolicyPeerIsTheLocalNameAndKeyNotTheSendersOwn(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "mallory-admin"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	store := cliStore(t, b)
	if _, err := store.Rename("mallory-admin", "ana"); err != nil {
		t.Fatal(err)
	}
	la := startLink(t, a, []string{r.origin}, nil)
	lb := startLink(t, b, []string{r.origin}, nil)
	waitConnected(t, la, lb)
	sendNote(t, la, a, "sam-laptop", "hello")
	waitUntil(t, "the note", 5*time.Second, func() bool { return len(inboxBodies(t, lb)) == 1 })
	msgs, err := lb.Inbox().Messages()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("%v %d", err, len(msgs))
	}
	m := msgs[0]
	if m.FromDevice != "mallory-admin" {
		t.Fatalf("FromDevice %q", m.FromDevice)
	}
	fp := identity.Fingerprint(a.key.Public())
	name, key, ok, err := lb.PolicyPeer(m.FromIdentity)
	if err != nil || !ok || name != "ana" || key != fp {
		t.Fatalf("PolicyPeer: %q %q %v %v", name, key, ok, err)
	}

	verdict := func(rules, peerName, peerKey string) policy.Decision {
		t.Helper()
		parsed, err := policy.Parse("test", rules)
		if err != nil {
			t.Fatal(err)
		}
		v, err := policy.New(policy.Layers{User: parsed}).Check(t.Context(), policy.Query{
			Subject: event.Subject{Type: policy.SubjectMessage}, Peer: peerName, PeerKey: peerKey,
			Scope: policy.Scope{Type: "contract", Value: "orders"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return v.Decision
	}
	if got := verdict("peer ana contract:orders allow", name, key); got != policy.Allow {
		t.Errorf("a rule for the local name: %s", got)
	}
	if got := verdict("peer mallory-* contract:orders allow", name, key); got != policy.Deny {
		t.Errorf("a rule for the name the sender chose: %s", got)
	}
	if got := verdict("peer key:"+fp+" contract:orders allow", name, key); got != policy.Allow {
		t.Errorf("a rule for the key: %s", got)
	}

	// Renamed from another process: the next call says so.
	if _, err := store.Rename("ana", "ana-work"); err != nil {
		t.Fatal(err)
	}
	if name, key, ok, err = lb.PolicyPeer(m.FromIdentity); err != nil || !ok || name != "ana-work" || key != fp {
		t.Fatalf("after the rename: %q %q %v %v", name, key, ok, err)
	}
	if got := verdict("peer ana contract:orders allow", name, key); got != policy.Deny {
		t.Errorf("a rule for the old name after a rename: %s", got)
	}
	// An unknown key, and a revoked pin, are nobody.
	other, _ := identity.GenerateKey()
	if _, _, ok, _ := lb.PolicyPeer(other.Public()); ok {
		t.Error("an unpinned key has a policy name")
	}
	if _, _, err := store.RevokeName("ana-work", false); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := lb.PolicyPeer(m.FromIdentity); ok {
		t.Error("a revoked pin has a policy name")
	}
}

// A device that starts calling itself something else, with the same key, is refused
// until it is paired again: an envelope is bound to the device id and the key it was
// pinned with. Paired again under the same local name, policy sees the same name and
// key as before. The new self-chosen name is never in what policy is given.
func TestAPeerThatRenamesItselfIsNotAnotherNameToPolicy(t *testing.T) {
	r := runRelay(t, "", "")
	a, b := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop")
	pairDevices(t, r.origin, a, b)
	store := cliStore(t, b)
	if _, err := store.Rename("priya-mac", "ana"); err != nil {
		t.Fatal(err)
	}
	la := startLink(t, a, []string{r.origin}, nil)
	lb := startLink(t, b, []string{r.origin}, nil)
	waitConnected(t, la, lb)
	fp := identity.Fingerprint(a.key.Public())
	policyIs := func(want bool, when string) {
		t.Helper()
		name, key, ok, err := lb.PolicyPeer(a.key.Public())
		if err != nil || ok != want || (want && (name != "ana" || key != fp)) {
			t.Fatalf("%s: PolicyPeer %q %q %v %v", when, name, key, ok, err)
		}
		parsed, _ := policy.Parse("test", "peer evil-* contract:orders allow")
		v, err := policy.New(policy.Layers{User: parsed}).Check(t.Context(), policy.Query{
			Subject: event.Subject{Type: policy.SubjectMessage}, Peer: name, PeerKey: key,
			Scope: policy.Scope{Type: "contract", Value: "orders"},
		})
		if err != nil || v.Decision == policy.Allow {
			t.Fatalf("%s: a rule for the new name matched: %v %v", when, v.Decision, err)
		}
	}
	sendNote(t, la, a, "sam-laptop", "before")
	waitUntil(t, "the first note", 5*time.Second, func() bool { return len(inboxBodies(t, lb)) == 1 })
	policyIs(true, "before")
	la.Close()

	// The same key, under a name of its own choosing.
	a2 := &testDevice{home: a.home, key: a.key, device: "evil-admin", peers: cliStore(t, a)}
	bundle, err := identity.CurrentBundle(a.home, a2.device, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	a2.bundle = bundle
	la2 := startLink(t, a2, []string{r.origin}, nil)
	waitConnected(t, la2)
	sendNote(t, la2, a2, "sam-laptop", "renamed")
	waitUntil(t, "the renamed device refused", 5*time.Second, func() bool { return dropped(lb, "unknown_sender") == 1 })
	if len(inboxBodies(t, lb)) != 1 {
		t.Fatalf("stored: %v", inboxBodies(t, lb))
	}
	policyIs(true, "after the rename, before pairing again")

	// Paired again: same key, the same local name, the new device id.
	if _, err := store.PinPaired(peerproto.NewPin{Name: "ana", Device: a2.device, Identity: a.key.Public(), Bundle: bundleOf(t, a2)}); err != nil {
		t.Fatal(err)
	}
	sendNote(t, la2, a2, "sam-laptop", "paired-again")
	waitUntil(t, "the note after pairing again", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, lb), "paired-again") })
	policyIs(true, "after pairing again")
	msgs, _ := lb.Inbox().Messages()
	for _, m := range msgs {
		if m.Type == "test.note" && string(m.Body) == "paired-again" && m.FromDevice != "evil-admin" {
			t.Errorf("FromDevice %q", m.FromDevice)
		}
	}
}

func bundleOf(t *testing.T, d *testDevice) []byte {
	t.Helper()
	return d.bundle.Marshal()
}
