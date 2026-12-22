package relay

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestRoutesBetweenConnectedDevices(t *testing.T) {
	tr := startRelay(t, "", nil)
	alice, bob := newDevice(t), newDevice(t)
	a, b := tr.dial(t, alice), tr.dial(t, bob)
	if a.ID() != alice.id || b.ID() != bob.id {
		t.Fatalf("signed in as %s and %s, want %s and %s", a.ID(), b.ID(), alice.id, bob.id)
	}

	env, rid := seal(t, bob, []byte("hello bob"), tr.clock.Now().Add(time.Hour))
	if err := a.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}
	got := receive(t, b)
	if !bytes.Equal(got, env) {
		t.Fatal("delivered envelope differs from the one sent")
	}
	if pt := open(t, bob, got); string(pt) != "hello bob" {
		t.Fatalf("opened %q", pt)
	}
	if err := b.Ack(rid); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the ack", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })
	expectNothing(t, a, 50*time.Millisecond)
}

func TestQueuesForOfflineDeviceAcrossRestart(t *testing.T) {
	dir := dataDir(t)
	tr := startRelay(t, dir, nil)
	alice, bob := newDevice(t), newDevice(t)
	a := tr.dial(t, alice)

	var sent [][]byte
	for i := range 3 {
		env, _ := seal(t, bob, []byte{byte('a' + i)}, tr.clock.Now().Add(time.Hour))
		if err := a.Send(ctx5(t), env); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, env)
	}
	tr.stop()

	// Files are private to the relay's user.
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s is %04o, want %04o", p, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	tr2 := startRelay(t, dir, nil)
	b := tr2.dial(t, bob)
	for i, want := range sent {
		got := receive(t, b)
		if !bytes.Equal(got, want) {
			t.Fatalf("delivery %d out of order or changed", i)
		}
		if pt := open(t, bob, got); pt[0] != byte('a'+i) {
			t.Fatalf("delivery %d opened to %q", i, pt)
		}
	}
}

func TestUnackedEnvelopesComeAgain(t *testing.T) {
	tr := startRelay(t, "", nil)
	alice, bob := newDevice(t), newDevice(t)
	a := tr.dial(t, alice)
	env, rid := seal(t, bob, []byte("again"), tr.clock.Now().Add(time.Hour))
	if err := a.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}

	b := tr.dial(t, bob)
	receive(t, b)
	b.Close()
	waitFor(t, "bob to go", func() bool { return !tr.Connected(bob.id) })

	b = tr.dial(t, bob)
	if got := receive(t, b); !bytes.Equal(got, env) {
		t.Fatal("redelivered envelope differs")
	}
	if err := b.Ack(rid); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the ack", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })
	b.Close()
	waitFor(t, "bob to go", func() bool { return !tr.Connected(bob.id) })

	b = tr.dial(t, bob)
	expectNothing(t, b, 100*time.Millisecond)
}

func TestDedupsByRelayID(t *testing.T) {
	tr := startRelay(t, "", nil)
	alice, bob, mallory := newDevice(t), newDevice(t), newDevice(t)
	a := tr.dial(t, alice)
	env, rid := seal(t, bob, []byte("once"), tr.clock.Now().Add(time.Hour))
	for range 3 {
		if err := a.Send(ctx5(t), env); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := tr.Store().WaitingBytes(bob.id), int64(len(env)); got != want {
		t.Fatalf("queued %d bytes, want %d", got, want)
	}

	// Another sender can't take over the relay id.
	m := tr.dial(t, mallory)
	if err := m.Send(ctx5(t), env); rejectCode(err) != CodeConflict {
		t.Fatalf("got %v, want a conflict", err)
	}

	b := tr.dial(t, bob)
	receive(t, b)
	if err := b.Ack(rid); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the ack", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })

	// A retry after delivery is recognised, and not delivered again.
	if err := a.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}
	expectNothing(t, b, 100*time.Millisecond)
	if tr.Store().WaitingBytes(bob.id) != 0 {
		t.Fatal("a resend after the ack was queued again")
	}
}

func TestRetentionAndExpiry(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) { c.Retention = Duration(2 * time.Hour) })
	alice, bob := newDevice(t), newDevice(t)
	a := tr.dial(t, alice)
	now := tr.clock.Now()

	// Already expired: refused.
	old, _ := seal(t, bob, []byte("late"), now.Add(-time.Second))
	if err := a.Send(ctx5(t), old); rejectCode(err) != CodeExpired {
		t.Fatalf("got %v, want expired", err)
	}

	short, _ := seal(t, bob, []byte("short"), now.Add(30*time.Minute)) // its own expiry
	long, _ := seal(t, bob, []byte("long"), now.Add(24*time.Hour))     // retention bounds it
	keep, _ := seal(t, bob, []byte("keep"), now.Add(24*time.Hour))
	for _, env := range [][]byte{short, long} {
		if err := a.Send(ctx5(t), env); err != nil {
			t.Fatal(err)
		}
	}
	tr.clock.Advance(time.Hour)
	tr.Sweep()
	if err := a.Send(ctx5(t), keep); err != nil {
		t.Fatal(err)
	}
	if got, want := tr.Store().WaitingBytes(bob.id), int64(len(long)+len(keep)); got != want {
		t.Fatalf("after an hour %d bytes queued, want %d", got, want)
	}
	tr.clock.Advance(90 * time.Minute)
	tr.Sweep()

	b := tr.dial(t, bob)
	if got := receive(t, b); !bytes.Equal(got, keep) {
		t.Fatalf("delivered %q, want only the envelope within retention", open(t, bob, got))
	}
	expectNothing(t, b, 100*time.Millisecond)
	if !bytes.Contains(tr.logs.Bytes(), []byte("envelope dropped: expired")) {
		t.Error("drops aren't logged")
	}
}

func TestDeviceGetsOnlyItsOwnQueue(t *testing.T) {
	tr := startRelay(t, "", nil)
	alice, bob, carol := newDevice(t), newDevice(t), newDevice(t)
	a := tr.dial(t, alice)
	env, rid := seal(t, bob, []byte("for bob"), tr.clock.Now().Add(time.Hour))
	if err := a.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}

	c := tr.dial(t, carol)
	expectNothing(t, c, 100*time.Millisecond)
	// Acking bob's envelope from carol's connection does nothing.
	if err := c.Ack(rid); err != nil {
		t.Fatal(err)
	}
	if err := c.Ping(ctx5(t)); err != nil {
		t.Fatal(err)
	}
	if tr.Store().WaitingBytes(bob.id) == 0 {
		t.Fatal("carol acked bob's envelope")
	}

	// Carol can't sign in as bob with bob's public key and her signature.
	impostor := &device{pub: bob.pub, priv: carol.priv, id: bob.id}
	if _, err := Dial(ctx5(t), tr.origin, impostor, DialOptions{AllowInsecure: true}); rejectCode(err) != CodeUnauthorized {
		t.Fatalf("impostor sign-in: got %v, want unauthorized", err)
	}

	b := tr.dial(t, bob)
	if got := receive(t, b); !bytes.Equal(got, env) {
		t.Fatal("bob didn't get his envelope")
	}
}

// rawConn opens a WebSocket to the relay without signing in.
func rawConn(t *testing.T, tr *testRelay) (*websocket.Conn, []byte) {
	t.Helper()
	ws, err := websocket.Dial(tr.origin+Path, "", tr.origin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	ws.PayloadType = websocket.BinaryFrame
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	var msg []byte
	if err := websocket.Message.Receive(ws, &msg); err != nil {
		t.Fatal(err)
	}
	if len(msg) != 1+challengeLen || msg[0] != msgChallenge {
		t.Fatalf("first message %x isn't a challenge", msg)
	}
	return ws, msg[1:]
}

// expectHangUp reads until the relay hangs up, and returns the error code it gave.
func expectHangUp(t *testing.T, ws *websocket.Conn) Code {
	t.Helper()
	var code Code
	for {
		var msg []byte
		if err := websocket.Message.Receive(ws, &msg); err != nil {
			return code
		}
		switch {
		case len(msg) >= 2 && msg[0] == msgError:
			code = Code(msg[1])
		case len(msg) > 0 && msg[0] == msgAuthOK:
			t.Fatal("the relay signed in a connection it shouldn't have")
		}
	}
}

func TestUnauthenticatedCannotSend(t *testing.T) {
	tr := startRelay(t, "", nil)
	bob := newDevice(t)
	env, _ := seal(t, bob, []byte("sneaky"), tr.clock.Now().Add(time.Hour))

	t.Run("send before signing in", func(t *testing.T) {
		ws, _ := rawConn(t, tr)
		if err := websocket.Message.Send(ws, frame(msgSend, env)); err != nil {
			t.Fatal(err)
		}
		if code := expectHangUp(t, ws); code != CodeUnauthorized {
			t.Fatalf("got %v, want unauthorized", code)
		}
	})
	t.Run("bad signature", func(t *testing.T) {
		mallory := newDevice(t)
		ws, challenge := rawConn(t, tr)
		sig := mallory.Sign(AuthMessage(challenge, tr.origin))
		sig[0] ^= 1
		websocket.Message.Send(ws, frame(msgAuth, mallory.pub, sig))
		if code := expectHangUp(t, ws); code != CodeUnauthorized {
			t.Fatalf("got %v, want unauthorized", code)
		}
	})
	t.Run("replayed signature", func(t *testing.T) {
		mallory := newDevice(t)
		ws, challenge := rawConn(t, tr)
		auth := frame(msgAuth, mallory.pub, mallory.Sign(AuthMessage(challenge, tr.origin)))
		websocket.Message.Send(ws, auth)
		var msg []byte
		if err := websocket.Message.Receive(ws, &msg); err != nil || msg[0] != msgAuthOK {
			t.Fatalf("first sign-in failed: %x %v", msg, err)
		}
		ws2, _ := rawConn(t, tr)
		websocket.Message.Send(ws2, auth)
		if code := expectHangUp(t, ws2); code != CodeUnauthorized {
			t.Fatalf("replay: got %v, want unauthorized", code)
		}
	})
	t.Run("signature for another relay", func(t *testing.T) {
		mallory := newDevice(t)
		ws, challenge := rawConn(t, tr)
		websocket.Message.Send(ws, frame(msgAuth, mallory.pub, mallory.Sign(AuthMessage(challenge, "wss://other-relay.example.com"))))
		if code := expectHangUp(t, ws); code != CodeUnauthorized {
			t.Fatalf("got %v, want unauthorized", code)
		}
	})
	t.Run("signature without the context", func(t *testing.T) {
		mallory := newDevice(t)
		ws, challenge := rawConn(t, tr)
		websocket.Message.Send(ws, frame(msgAuth, mallory.pub, mallory.Sign(append(challenge, tr.origin...))))
		if code := expectHangUp(t, ws); code != CodeUnauthorized {
			t.Fatalf("got %v, want unauthorized", code)
		}
	})
	t.Run("silent connection", func(t *testing.T) {
		tr := startRelay(t, "", func(c *Config) { c.AuthTimeout = Duration(100 * time.Millisecond) })
		ws, _ := rawConn(t, tr)
		if code := expectHangUp(t, ws); code != CodeTimeout {
			t.Fatalf("got %v, want timeout", code)
		}
	})

	if n := tr.Store().WaitingBytes(bob.id); n != 0 {
		t.Fatalf("%d bytes queued by connections that never signed in", n)
	}
}

func TestLimits(t *testing.T) {
	t.Run("envelope size", func(t *testing.T) {
		tr := startRelay(t, "", func(c *Config) { c.MaxEnvelopeBytes = 4096; c.MailboxMaxBytes = 512 })
		alice, bob := newDevice(t), newDevice(t)
		a := tr.dial(t, alice)
		env, _ := seal(t, bob, make([]byte, 4096), tr.clock.Now().Add(time.Hour))
		a.Send(ctx5(t), env)
		<-a.Done()
		if rejectCode(a.Err()) != CodeTooLarge {
			t.Fatalf("got %v, want too large", a.Err())
		}
		if tr.Store().WaitingBytes(bob.id) != 0 {
			t.Fatal("oversized envelope queued")
		}
	})
	t.Run("queue bytes per recipient", func(t *testing.T) {
		tr := startRelay(t, "", func(c *Config) {
			c.MaxEnvelopeBytes, c.MailboxMaxBytes, c.MaxQueueBytes, c.MaxSenderBytes = 4096, 512, 8192, 4096
		})
		bob, carol := newDevice(t), newDevice(t)
		big := func(to *device) []byte {
			env, _ := seal(t, to, make([]byte, 2500), tr.clock.Now().Add(time.Hour)) // ~3.7 KB
			return env
		}
		// Each sender may have one waiting for bob; the queue holds two.
		for i := range 2 {
			a := tr.dial(t, newDevice(t))
			if err := a.Send(ctx5(t), big(bob)); err != nil {
				t.Fatalf("sender %d: %v", i, err)
			}
			if err := a.Send(ctx5(t), big(bob)); rejectCode(err) != CodeSenderQuota {
				t.Fatalf("sender %d's second: got %v, want its quota", i, err)
			}
		}
		a := tr.dial(t, newDevice(t))
		if err := a.Send(ctx5(t), big(bob)); rejectCode(err) != CodeQueueFull {
			t.Fatalf("third sender: got %v, want queue full", err)
		}
		// Other recipients aren't affected.
		if err := a.Send(ctx5(t), big(carol)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("rate per sender", func(t *testing.T) {
		tr := startRelay(t, "", func(c *Config) { c.RatePerSecond = 1; c.RateBurst = 3 })
		alice, bob, carol := newDevice(t), newDevice(t), newDevice(t)
		a := tr.dial(t, alice)
		for i := range 4 {
			env, _ := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
			err := a.Send(ctx5(t), env)
			if i < 3 && err != nil || i == 3 && rejectCode(err) != CodeRateLimited {
				t.Fatalf("send %d: %v", i, err)
			}
		}
		// Reconnecting doesn't refill the bucket; time does.
		a.Close()
		a = tr.dial(t, alice)
		env, _ := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
		if err := a.Send(ctx5(t), env); rejectCode(err) != CodeRateLimited {
			t.Fatalf("after reconnecting: %v", err)
		}
		tr.clock.Advance(2 * time.Second)
		if err := a.Send(ctx5(t), env); err != nil {
			t.Fatal(err)
		}
		// Each sender has its own bucket.
		c := tr.dial(t, carol)
		env, _ = seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
		if err := c.Send(ctx5(t), env); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("malformed header", func(t *testing.T) {
		tr := startRelay(t, "", nil)
		alice, bob := newDevice(t), newDevice(t)
		a := tr.dial(t, alice)
		env, _ := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
		h, _ := ParseHeader(env)
		bad := map[string][]byte{
			"version 0":   append([]byte{0}, env[1:]...),
			"version 128": append([]byte{128}, env[1:]...),
			"suite 1":     append(append([]byte{1, 0, 1}, env[3:FixedHeaderLen]...), make([]byte, 32+MinCiphertext)...),
			"suite 3":     append([]byte{1, 0, 3}, env[3:]...),
			"short enc":   env[:h.Len()-1],
		}
		for name, b := range bad {
			websocket.Message.Send(a.ws, frame(msgSend, b))
			if err := a.Ping(ctx5(t)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if tr.Store().WaitingBytes(bob.id) != 0 {
				t.Fatalf("%s envelope queued", name)
			}
		}
		// Through the client, the refusal says why.
		if err := a.Send(ctx5(t), env[:MinEnvelopeLen-1]); err == nil || !errors.Is(err, ErrMalformed) {
			t.Fatalf("short envelope: got %v", err)
		}
	})
	t.Run("idle connection", func(t *testing.T) {
		tr := startRelay(t, "", func(c *Config) { c.IdleTimeout = Duration(100 * time.Millisecond) })
		a := tr.dial(t, newDevice(t))
		select {
		case <-a.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("idle connection left open")
		}
	})
	t.Run("max connections", func(t *testing.T) {
		tr := startRelay(t, "", func(c *Config) { c.MaxConnections = 1 })
		tr.dial(t, newDevice(t))
		if _, err := Dial(ctx5(t), tr.origin, newDevice(t), DialOptions{AllowInsecure: true}); err == nil {
			t.Fatal("second connection allowed")
		}
	})
}

func TestReconnectReplacesOldConnection(t *testing.T) {
	tr := startRelay(t, "", nil)
	bob := newDevice(t)
	first := tr.dial(t, bob)
	second := tr.dial(t, bob)
	select {
	case <-first.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("old connection left open")
	}
	if err := second.Ping(ctx5(t)); err != nil {
		t.Fatal(err)
	}
}

func TestPairingMailbox(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) {
		c.MailboxTTL = Duration(10 * time.Minute)
		c.MailboxMaxMessages = 3
	})
	alice, bob, carol := newDevice(t), newDevice(t), newDevice(t)
	a, b, c := tr.dial(t, alice), tr.dial(t, bob), tr.dial(t, carol)
	var box ID
	rand.Read(box[:])

	if seq, err := a.MailboxPut(ctx5(t), box, []byte("pake-1")); err != nil || seq != 1 {
		t.Fatalf("put: %d %v", seq, err)
	}
	if err := b.MailboxGet(box, 0); err != nil {
		t.Fatal(err)
	}
	m := <-b.Mailbox()
	if string(m.Data) != "pake-1" || m.Seq != 1 || m.Mailbox != box {
		t.Fatalf("bob got %+v", m)
	}
	// Now bob is a side, what he leaves comes straight to alice.
	if _, err := b.MailboxPut(ctx5(t), box, []byte("pake-2")); err != nil {
		t.Fatal(err)
	}
	if m := <-a.Mailbox(); string(m.Data) != "pake-2" || m.Seq != 2 {
		t.Fatalf("alice got %+v", m)
	}
	// A third device can't join.
	if _, err := c.MailboxPut(ctx5(t), box, []byte("hi")); rejectCode(err) != CodeMailboxClosed {
		t.Fatalf("carol: got %v, want mailbox closed", err)
	}
	// It holds a bounded amount.
	a.MailboxPut(ctx5(t), box, []byte("pake-3"))
	if _, err := a.MailboxPut(ctx5(t), box, []byte("pake-4")); rejectCode(err) != CodeMailboxFull {
		t.Fatalf("got %v, want mailbox full", err)
	}
	// It expires, and then the id is free again.
	tr.clock.Advance(11 * time.Minute)
	tr.Sweep()
	if seq, err := c.MailboxPut(ctx5(t), box, []byte("new")); err != nil || seq != 1 {
		t.Fatalf("after expiry: %d %v", seq, err)
	}
	if bytes.Contains(tr.logs.Bytes(), []byte(box.String())) {
		t.Error("the log names a mailbox id, which is all it takes to join one")
	}
}

func TestStoreRefusesOpenDataDir(t *testing.T) {
	dir := dataDir(t)
	os.Mkdir(dir, 0o755)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := OpenStore(dir, testLimits)
	if err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatalf("got %v, want a refusal of a 0755 data dir", err)
	}
}

func TestStoreClearsHalfWrittenFiles(t *testing.T) {
	dir := dataDir(t)
	s, err := OpenStore(dir, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	bob := newDevice(t)
	env, _ := seal(t, bob, []byte("x"), time.Now().Add(time.Hour))
	h, _ := ParseHeader(env)
	if _, err := s.Put(ID{1}, "", h, env, time.Now()); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(s.recipientDir(bob.id), tmpPrefix+"123")
	os.WriteFile(tmp, []byte("half"), 0o600)
	s2, err := OpenStore(dir, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	if s2.WaitingBytes(bob.id) != int64(len(env)) {
		t.Fatal("queued envelope lost on reopen")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("half-written file left behind")
	}
}
