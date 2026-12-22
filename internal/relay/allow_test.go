package relay

import (
	"bytes"
	"crypto/ed25519"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// requireLists is startRelay with allow-lists required, as a relay runs by default.
func requireLists(edit func(*Config)) func(*Config) {
	return func(c *Config) {
		c.RequireAllowLists = true
		if edit != nil {
			edit(c)
		}
	}
}

func (tr *testRelay) publish(t *testing.T, c *Client, d *device, senders ...*device) {
	t.Helper()
	ids := make([]ID, len(senders))
	for i, s := range senders {
		ids[i] = s.id
	}
	list, err := SignAllowList(d, tr.origin, ids, tr.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PublishAllowList(ctx5(t), list); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

func TestUnlistedSenderIsRejected(t *testing.T) {
	tr := startRelay(t, "", requireLists(nil))
	bob, friend, stranger := newDevice(t), newDevice(t), newDevice(t)
	f, s := tr.dial(t, friend), tr.dial(t, stranger)

	// No list yet: the relay requires one, so nobody may queue for bob.
	env, _ := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
	if err := f.Send(ctx5(t), env); rejectCode(err) != CodeNotListed {
		t.Fatalf("before bob's list: got %v, want not listed", err)
	}

	b := tr.dial(t, bob)
	tr.publish(t, b, bob, friend)
	env, _ = seal(t, bob, []byte("from a friend"), tr.clock.Now().Add(time.Hour))
	if err := f.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}
	delivered := receive(t, b)
	if pt := open(t, bob, delivered); string(pt) != "from a friend" {
		t.Fatalf("opened %q", pt)
	}
	h, _ := ParseHeader(delivered)
	b.Ack(h.RelayID)
	waitFor(t, "the ack", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })
	junk, _ := seal(t, bob, []byte("junk"), tr.clock.Now().Add(time.Hour))
	if err := s.Send(ctx5(t), junk); rejectCode(err) != CodeNotListed {
		t.Fatalf("stranger: got %v, want not listed", err)
	}
	if tr.Store().WaitingBytes(bob.id) != 0 {
		t.Fatal("the stranger's envelope was queued")
	}

	// A new list replaces the last: the friend is out, the stranger in.
	tr.publish(t, b, bob, stranger)
	if err := f.Send(ctx5(t), env); rejectCode(err) != CodeNotListed {
		t.Fatalf("friend after the new list: got %v", err)
	}
	if err := s.Send(ctx5(t), junk); err != nil {
		t.Fatal(err)
	}

	// The list outlasts a restart, and bob being away.
	b.Close()
	tr.stop()
	tr = startRelay(t, tr.dir, func(c *Config) { c.RequireAllowLists = true; c.Origin = tr.origin })
	if got, ok := tr.allow.Senders(bob.id); !ok || !slices.Equal(got, []ID{stranger.id}) {
		t.Fatalf("after a restart bob's list is %v %v", got, ok)
	}
}

func TestAllowListIsTheDevicesOwnAndForThisRelay(t *testing.T) {
	tr := startRelay(t, "", requireLists(nil))
	bob, mallory, friend := newDevice(t), newDevice(t), newDevice(t)
	m := tr.dial(t, mallory)

	// Mallory can't publish a list for bob, even one bob signed for another relay
	// or one Mallory signed with bob's id in it.
	elsewhere, _ := SignAllowList(bob, "wss://other-relay.example.com", []ID{mallory.id}, tr.clock.Now())
	if err := m.PublishAllowList(ctx5(t), elsewhere); rejectCode(err) != CodeDenied {
		t.Fatalf("bob's list, from mallory: got %v, want denied", err)
	}
	b := tr.dial(t, bob)
	if err := b.PublishAllowList(ctx5(t), elsewhere); rejectCode(err) != CodeDenied {
		t.Fatalf("bob's list for another relay: got %v, want denied", err)
	}
	// A list with its signature changed doesn't parse.
	good, _ := SignAllowList(bob, tr.origin, []ID{friend.id}, tr.clock.Now())
	bad := bytes.Clone(good)
	bad[len(bad)-1] ^= 1
	if err := b.PublishAllowList(ctx5(t), bad); rejectCode(err) != CodeMalformed {
		t.Fatalf("bad signature: got %v, want malformed", err)
	}
	// Nor does one too long for the relay.
	many := make([]*device, 0, 3)
	for range 3 {
		many = append(many, newDevice(t))
	}
	tr2 := startRelay(t, "", requireLists(func(c *Config) { c.MaxAllowSenders = 2 }))
	b2 := tr2.dial(t, bob)
	ids := []ID{many[0].id, many[1].id, many[2].id}
	long, _ := SignAllowList(bob, tr2.origin, ids, tr2.clock.Now())
	if err := b2.PublishAllowList(ctx5(t), long); rejectCode(err) != CodeTooLarge {
		t.Fatalf("too long: got %v, want too large", err)
	}
	if err := b.PublishAllowList(ctx5(t), good); err != nil {
		t.Fatal(err)
	}
}

func TestAllowListIsDroppedOnceItsDeviceIsLongGone(t *testing.T) {
	tr := startRelay(t, "", requireLists(nil))
	bob, friend := newDevice(t), newDevice(t)
	b := tr.dial(t, bob)
	tr.publish(t, b, bob, friend)
	// Signed in, it stays however long that lasts.
	tr.clock.Advance(DefaultRetention + time.Hour)
	tr.Sweep()
	if _, ok := tr.allow.Senders(bob.id); !ok {
		t.Fatal("the list of a device signed in now was dropped")
	}
	b.Close()
	waitFor(t, "bob to go", func() bool { return !tr.Connected(bob.id) })
	tr.clock.Advance(DefaultRetention - time.Minute)
	tr.Sweep()
	if _, ok := tr.allow.Senders(bob.id); !ok {
		t.Fatal("dropped inside the retention")
	}
	tr.clock.Advance(2 * time.Minute)
	tr.Sweep()
	if _, ok := tr.allow.Senders(bob.id); ok {
		t.Fatal("kept past the retention")
	}
	if _, err := os.Stat(tr.allow.path(bob.id)); !os.IsNotExist(err) {
		t.Fatal("its file was left")
	}
}

func TestSenderQuotaTripIsReportedAndOthersGetThrough(t *testing.T) {
	tr := startRelay(t, "", requireLists(func(c *Config) { c.MaxSenderEntries = 3 }))
	bob, noisy, quiet := newDevice(t), newDevice(t), newDevice(t)
	b := tr.dial(t, bob)
	tr.publish(t, b, bob, noisy, quiet)
	b.Close() // away, so what is sent waits
	waitFor(t, "bob to go", func() bool { return !tr.Connected(bob.id) })
	n, q := tr.dial(t, noisy), tr.dial(t, quiet)
	for i := range 3 {
		env, _ := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
		if err := n.Send(ctx5(t), env); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	env, _ := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
	err := n.Send(ctx5(t), env)
	if rejectCode(err) != CodeSenderQuota || !strings.Contains(err.Error(), "sender quota") {
		t.Fatalf("fourth: got %v, want the sender quota", err)
	}
	if !bytes.Contains(tr.logs.Bytes(), []byte("sender quota reached")) {
		t.Fatal("the quota trip isn't in the relay's log")
	}
	if _, waiting := tr.Store().SenderUsage(bob.id, noisy.id); waiting != 3 {
		t.Fatalf("%d waiting from the noisy sender, want 3", waiting)
	}
	// The other sender isn't affected.
	for i := range 3 {
		env, _ := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
		if err := q.Send(ctx5(t), env); err != nil {
			t.Fatalf("the quiet sender's %d: %v", i, err)
		}
	}
	// Once bob takes what waits, the noisy sender may send again.
	b = tr.dial(t, bob)
	for range 6 {
		h, _ := ParseHeader(receive(t, b))
		b.Ack(h.RelayID)
	}
	waitFor(t, "the acks", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })
	if err := n.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}
}

// A stranger floods a device's queue with junk the device opens, drops
// and acks. The records that left must not keep a friend's envelope out.
func TestFloodCantLockTheQueue(t *testing.T) {
	t.Run("records of acked junk", func(t *testing.T) {
		// No list, and none required: the root cause on its own.
		tr := startRelay(t, "", func(c *Config) { c.MaxQueueEntries = 64; c.RateBurst = 1000; c.AckBurst = 1000 })
		bob, friend := newDevice(t), newDevice(t)
		b := tr.dial(t, bob)
		for range 4 {
			m := tr.dial(t, newDevice(t))
			for range 64 {
				env, _ := seal(t, bob, []byte("junk"), tr.clock.Now().Add(7*24*time.Hour))
				if err := m.Send(ctx5(t), env); err != nil {
					break // its share of bob's queue is full until bob acks
				}
				h, _ := ParseHeader(receive(t, b))
				b.Ack(h.RelayID)
			}
		}
		waitFor(t, "the acks", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })
		if n := tr.Store().Tombstones(bob.id); n > 64 {
			t.Fatalf("%d records, past the cap of 64", n)
		}
		f := tr.dial(t, friend)
		env, _ := seal(t, bob, []byte("from a friend"), tr.clock.Now().Add(3*time.Hour))
		if err := f.Send(ctx5(t), env); err != nil {
			t.Fatalf("the friend after the flood: %v", err)
		}
		delivered := receive(t, b)
		if pt := open(t, bob, delivered); string(pt) != "from a friend" {
			t.Fatalf("opened %q", pt)
		}
		tr.clock.Advance(time.Minute) // so the friend's record outlasts the junk's
		h, _ := ParseHeader(delivered)
		b.Ack(h.RelayID)
		waitFor(t, "the friend's ack", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })
		// The records go after the dedup window, not the junk's 7-day expiry.
		tr.clock.Advance(DefaultConfig().DedupWindow.D() - 30*time.Second)
		tr.Sweep()
		if n := tr.Store().Tombstones(bob.id); n != 1 {
			t.Fatalf("%d records after the dedup window, want only the friend's", n)
		}
	})
	t.Run("junk waiting for a device that is away", func(t *testing.T) {
		tr := startRelay(t, "", requireLists(func(c *Config) { c.MaxQueueEntries = 64; c.RateBurst = 1000 }))
		bob, friend := newDevice(t), newDevice(t)
		b := tr.dial(t, bob)
		tr.publish(t, b, bob, friend)
		b.Close()
		waitFor(t, "bob to go", func() bool { return !tr.Connected(bob.id) })
		for range 4 {
			m := tr.dial(t, newDevice(t))
			for range 32 {
				env, _ := seal(t, bob, []byte("junk"), tr.clock.Now().Add(7*24*time.Hour))
				if err := m.Send(ctx5(t), env); rejectCode(err) != CodeNotListed {
					t.Fatalf("junk: got %v, want not listed", err)
				}
			}
		}
		f := tr.dial(t, friend)
		env, _ := seal(t, bob, []byte("from a friend"), tr.clock.Now().Add(time.Hour))
		if err := f.Send(ctx5(t), env); err != nil {
			t.Fatalf("the friend after the flood: %v", err)
		}
		if got := tr.Store().QueueBytes(bob.id); got != int64(len(env)) {
			t.Fatalf("bob's queue holds %d bytes, want only the friend's %d", got, len(env))
		}
	})
}

// The sign-in signature has its own domain tag. A hostile relay picks the
// challenge, so it chooses most of what a device signs to sign in; the tag in front
// keeps that from ever being what an envelope, an allow-list or anything else a
// device key signs is checked against.
func TestSignInSignatureCantBeReplayed(t *testing.T) {
	d := newDevice(t)
	origin := "wss://relay.example.com"
	// A challenge chosen to look like the start of an allow-list.
	list, _ := SignAllowList(d, origin, nil, time.Now())
	challenge := list[:challengeLen]
	sig := d.Sign(AuthMessage(challenge, origin))

	forged := append(bytes.Clone(list[:len(list)-ed25519.SignatureSize]), sig...)
	if _, err := ParseAllowList(forged); err == nil {
		t.Fatal("a sign-in signature passed as an allow-list's")
	}
	// Nor the other way: an allow-list signature isn't a sign-in.
	if ed25519.Verify(d.pub, AuthMessage(challenge, origin), list[len(list)-ed25519.SignatureSize:]) {
		t.Fatal("an allow-list signature passed as a sign-in")
	}
	// An envelope's signature covers "omni/v1/sig" and then the header, so a
	// sign-in, which starts with the relay-auth tag, can't be one.
	env, _ := seal(t, d, []byte("x"), time.Now().Add(time.Hour))
	h, _ := ParseHeader(env)
	envSigned := append([]byte("omni/v1/sig"), env[:h.Len()]...)
	if ed25519.Verify(d.pub, envSigned, d.Sign(AuthMessage(env[:challengeLen], origin))) {
		t.Fatal("a sign-in signature passed as an envelope's")
	}
	if !bytes.HasPrefix(AuthMessage(challenge, origin), []byte(authContext)) {
		t.Fatal("a sign-in doesn't start with its tag")
	}
}

// Every context a device key signs under, anywhere in omni, is no prefix of
// another. With that, what is signed under one can never be what is checked under
// another, whatever follows the tag.
func TestSigningContextsArePrefixFree(t *testing.T) {
	root := filepath.Join("..", "..")
	re := regexp.MustCompile(`"(omni/v[0-9]+/[A-Za-z0-9_-]+)"`)
	found := map[string]string{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range re.FindAllSubmatch(src, -1) {
				found[string(m[1])] = path
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{authContext, allowContext, "omni/v1/sig", "omni/v1/bundle", "omni/v1/vouch"} {
		if found[want] == "" {
			t.Errorf("context %q not found in the source", want)
		}
	}
	// Contexts nothing signs with a device key: they key a hash, an HMAC, CPace or
	// HPKE, so they can't be confused with a signature.
	notSigned := map[string]bool{
		"omni/v1/pair":         true, // CPace's context
		"omni/v1/pair-confirm": true, // an HMAC under the CPace key
		"omni/v1/pair-mailbox": true, // hashed into a mailbox id
		"omni/v1/env":          true, // HPKE's info
	}
	for a, pa := range found {
		for b, pb := range found {
			if a != b && strings.HasPrefix(b, a) && !notSigned[a] && !notSigned[b] {
				t.Errorf("context %q (%s) is a prefix of %q (%s)", a, pa, b, pb)
			}
		}
	}
}

// Throwaway keys from one address can't hold every pairing mailbox.
func TestMailboxesAreCappedPerSource(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxMailboxesPerSource = 4
	b := newMailboxes(cfg)
	now := time.Now()
	opened := 0
	for range 10 { // ten keys, each well under its own cap
		dev := newDevice(t).id
		for range 2 {
			var id ID
			copy(id[:], dev[:])
			id[15] = byte(opened)
			if _, _, _, err := b.put(id, dev, "203.0.113.7", []byte("x"), now); err == nil {
				opened++
			} else if err != errTooManyBySource {
				t.Fatal(err)
			}
		}
	}
	if opened != 4 {
		t.Fatalf("%d mailboxes opened from one address, want 4", opened)
	}
	// Another address is unaffected, and so is joining as the second side from it.
	if _, _, _, err := b.put(ID{1}, newDevice(t).id, "198.51.100.1", []byte("x"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := b.get(ID{1}, newDevice(t).id, "198.51.100.2", 0, now); err != nil {
		t.Fatal(err)
	}
	// Once they expire, the address has room again.
	b.sweep(now.Add(cfg.MailboxTTL.D()))
	if _, _, _, err := b.put(ID{2}, newDevice(t).id, "203.0.113.7", []byte("x"), now.Add(cfg.MailboxTTL.D())); err != nil {
		t.Fatal(err)
	}

	// Through the relay: every key here comes from 127.0.0.1.
	tr := startRelay(t, "", func(c *Config) { c.MaxMailboxesPerSource = 3 })
	n := 0
	for i := range 4 {
		c := tr.dial(t, newDevice(t))
		_, err := c.MailboxPut(ctx5(t), ID{byte(i + 1)}, []byte("hello"))
		switch {
		case err == nil:
			n++
		case rejectCode(err) != CodeRateLimited:
			t.Fatalf("mailbox %d: %v", i, err)
		}
	}
	if n != 3 {
		t.Fatalf("%d mailboxes opened from loopback, want 3", n)
	}
}

func TestSourceOf(t *testing.T) {
	req := func(remote string, fwd ...string) *http.Request {
		r := &http.Request{RemoteAddr: remote, Header: http.Header{}}
		for _, f := range fwd {
			r.Header.Add("X-Forwarded-For", f)
		}
		return r
	}
	loopback, err := parseTrusted(DefaultConfig().TrustedProxies)
	if err != nil {
		t.Fatal(err)
	}
	ingress, err := parseTrusted([]string{"10.42.0.0/16", "10.43.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	const xff = "X-Forwarded-For"
	for _, c := range []struct {
		r       *http.Request
		header  string
		trusted []netip.Prefix
		v6bits  int
		want    string
	}{
		{req("203.0.113.7:4000"), "", loopback, 64, "203.0.113.7"},
		{req("[2001:db8:1:2:3:4:5:6]:4000"), "", loopback, 64, "2001:db8:1:2::/64"},
		{req("[2001:db8:1:2:ffff::1]:4000"), "", loopback, 64, "2001:db8:1:2::/64"},
		// By default a whole /48 is one source: one customer's is easy to come by.
		{req("[2001:db8:1:2:3:4:5:6]:4000"), "", loopback, 48, "2001:db8:1::/48"},
		{req("[2001:db8:1:ffff::1]:4000"), "", loopback, 48, "2001:db8:1::/48"},
		{req("[::ffff:203.0.113.7]:4000"), "", loopback, 48, "203.0.113.7"},
		// The header counts only from a trusted proxy, and only its last address.
		{req("127.0.0.1:4000", "10.0.0.1, 198.51.100.9"), xff, loopback, 64, "198.51.100.9"},
		{req("127.0.0.1:4000", "1.1.1.1", "198.51.100.9"), xff, loopback, 64, "198.51.100.9"},
		{req("[::1]:4000", "198.51.100.9"), xff, loopback, 64, "198.51.100.9"},
		{req("127.0.0.1:4000", "198.51.100.9"), "", loopback, 64, "127.0.0.1"},
		{req("127.0.0.1:4000", "not an address"), xff, loopback, 64, "127.0.0.1"},
		// Anyone who isn't a trusted proxy can't name its own source.
		{req("203.0.113.7:4000", "198.51.100.9"), xff, loopback, 64, "203.0.113.7"},
		{req("10.44.0.1:4000", "198.51.100.9"), xff, ingress, 64, "10.44.0.1"},
		{req("127.0.0.1:4000", "198.51.100.9"), xff, ingress, 64, "127.0.0.1"},
		{req("127.0.0.1:4000", "198.51.100.9"), xff, nil, 64, "127.0.0.1"},
		// From the ingress, the first address from the right that isn't a proxy of
		// its own; what the client wrote to the left of it is never reached.
		{req("10.42.3.4:4000", "6.6.6.6, 198.51.100.9"), xff, ingress, 64, "198.51.100.9"},
		{req("10.42.3.4:4000", "6.6.6.6, 198.51.100.9, 10.43.0.7"), xff, ingress, 64, "198.51.100.9"},
		{req("10.42.3.4:4000", "6.6.6.6", "198.51.100.9, 10.42.9.9"), xff, ingress, 64, "198.51.100.9"},
		{req("10.42.3.4:4000", "[2001:db8:5::1]:443"), xff, ingress, 64, "10.42.3.4"},
		{req("10.42.3.4:4000", "6.6.6.6, junk, 10.42.9.9"), xff, ingress, 64, "10.42.9.9"},
		{req("10.42.3.4:4000", "2001:db8:5:6::1"), xff, ingress, 48, "2001:db8:5::/48"},
		{req("10.42.3.4:4000", "::ffff:198.51.100.9"), xff, ingress, 64, "198.51.100.9"},
		{req("10.42.3.4:4000", "10.42.0.9"), xff, ingress, 64, "10.42.0.9"},
		{req("10.42.3.4:4000"), xff, ingress, 64, "10.42.3.4"},
	} {
		if got := sourceOf(c.r, c.header, c.trusted, c.v6bits); got != c.want {
			t.Errorf("sourceOf(%s, %v, %v) = %s, want %s", c.r.RemoteAddr, c.r.Header, c.trusted, got, c.want)
		}
	}
}

func TestParseTrusted(t *testing.T) {
	got, err := parseTrusted([]string{"10.0.0.0/8", " 192.0.2.1 ", "2001:db8::/32", "::ffff:10.1.0.0/112", "10.1.2.3/8"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.0/8", "192.0.2.1/32", "2001:db8::/32", "10.1.0.0/16", "10.0.0.0/8"}
	for i, p := range got {
		if p.String() != want[i] {
			t.Errorf("parseTrusted[%d] = %s, want %s", i, p, want[i])
		}
	}
	for _, bad := range []string{"", "10.0.0.0/33", "relay.example.com", "fe80::1%en0"} {
		if _, err := parseTrusted([]string{bad}); err == nil {
			t.Errorf("parseTrusted(%q) took it", bad)
		}
	}
}

func TestParseAllowListRoundTrip(t *testing.T) {
	d := newDevice(t)
	a, b := newDevice(t), newDevice(t)
	issued := time.Unix(1_800_000_000, 5)
	raw, err := SignAllowList(d, "wss://r.example.com/", []ID{b.id, a.id, b.id}, issued)
	if err != nil {
		t.Fatal(err)
	}
	l, err := ParseAllowList(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !l.Owner.Equal(d.pub) || l.Origin != "wss://r.example.com" || !l.Issued.Equal(issued) || len(l.Senders) != 2 {
		t.Fatalf("parsed %+v", l)
	}
	for cut := range len(raw) {
		if _, err := ParseAllowList(raw[:cut]); err == nil {
			t.Fatalf("a list cut to %d bytes parsed", cut)
		}
	}
}
