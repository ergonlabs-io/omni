package relay

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

var testLimits = StoreLimits{Retention: time.Hour, MaxQueueBytes: 1 << 20, MaxStoreBytes: 1 << 20, MaxQueueEntries: 1 << 10}

// putAck queues an envelope for to and acks it, as a device sending to itself
// would, and returns the envelope.
func putAck(t *testing.T, s *Store, to *device, now time.Time) []byte {
	t.Helper()
	env, rid := seal(t, to, []byte("x"), now.Add(30*time.Minute))
	h, _ := ParseHeader(env)
	if _, err := s.Put(to.id, "", h, env, now); err != nil {
		t.Fatalf("put: %v", err)
	}
	if ok, err := s.Ack(to.id, rid, now); !ok || err != nil {
		t.Fatalf("ack: %v %v", ok, err)
	}
	return env
}

func TestTombstonesAreCappedAndKeptInOneLog(t *testing.T) {
	dir := dataDir(t)
	limits := testLimits
	limits.MaxQueueEntries = 5
	s, err := OpenStore(dir, limits)
	if err != nil {
		t.Fatal(err)
	}
	me, other := newDevice(t), newDevice(t)
	now := time.Now()
	var acked [][]byte
	for range 5 {
		acked = append(acked, putAck(t, s, me, now))
	}
	if n := s.Tombstones(me.id); n != 5 {
		t.Fatalf("%d delivery records, want 5", n)
	}
	// Records don't count against the recipient's queue, only the store's total.
	if got := s.QueueBytes(me.id); got != 0 || s.WaitingBytes(me.id) != 0 {
		t.Fatalf("queue charged %d (waiting %d), want 0", got, s.WaitingBytes(me.id))
	}
	if got := s.TotalBytes(); got != 5*TombstoneCost {
		t.Fatalf("store charged %d", got)
	}
	// At the cap of records, the next envelope is still taken: records never keep
	// one out.
	acked = append(acked, putAck(t, s, me, now))
	if n := s.Tombstones(me.id); n != 5 {
		t.Fatalf("%d delivery records past the cap, want 5", n)
	}
	if got := s.TotalBytes(); got != 5*TombstoneCost {
		t.Fatalf("store charged %d past the cap", got)
	}
	// The oldest record went: a retry of it is queued again, which the recipient's
	// replay state drops. The newest is still known.
	h0, _ := ParseHeader(acked[0])
	if dup, err := s.Put(me.id, "", h0, acked[0], now); dup || err != nil {
		t.Fatalf("retry of the dropped record: dup %v, %v", dup, err)
	}
	if ok, err := s.Ack(me.id, h0.RelayID, now); !ok || err != nil {
		t.Fatal(ok, err)
	}
	h5, _ := ParseHeader(acked[5])
	if dup, err := s.Put(me.id, "", h5, acked[5], now); !dup || err != nil {
		t.Fatalf("retry of a kept record: dup %v, %v", dup, err)
	}
	// Other recipients aren't affected.
	env2, _ := seal(t, other, []byte("x"), now.Add(30*time.Minute))
	h2, _ := ParseHeader(env2)
	if _, err := s.Put(me.id, "", h2, env2, now); err != nil {
		t.Fatal(err)
	}

	// One log file for all of them, not a file per ack.
	files, err := os.ReadDir(s.recipientDir(me.id))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != ackLogName {
		names := []string{}
		for _, f := range files {
			names = append(names, f.Name())
		}
		t.Fatalf("recipient directory holds %q, want only %s", names, ackLogName)
	}
	if info, _ := os.Stat(s.ackPath(me.id)); info.Size() != int64(len(ackMagic)+7*ackRecLen) || info.Mode().Perm() != 0o600 {
		t.Fatalf("log is %d bytes, %04o", info.Size(), info.Mode().Perm())
	}

	// The records survive a restart, cut to the cap oldest first, so retries are
	// still recognised.
	s, err = OpenStore(dir, limits)
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Tombstones(me.id); n != 5 {
		t.Fatalf("after reopening, %d delivery records", n)
	}
	if info, _ := os.Stat(s.ackPath(me.id)); info.Size() != int64(len(ackMagic)+5*ackRecLen) {
		t.Fatalf("log is %d bytes after reopening, want the 5 kept", info.Size())
	}
	if dup, err := s.Put(me.id, "", h0, acked[0], now); !dup || err != nil {
		t.Fatalf("retry after restart: dup %v, %v", dup, err)
	}
	if got := s.TotalBytes(); got != 5*TombstoneCost+int64(len(env2)) {
		t.Fatalf("store charged %d after reopening", got)
	}

	// Once they expire they go, and the log goes with them.
	if _, err := s.Sweep(now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if s.Tombstones(me.id) != 0 || s.QueueBytes(me.id) != 0 {
		t.Fatalf("after expiry: %d records, %d bytes", s.Tombstones(me.id), s.QueueBytes(me.id))
	}
	if _, err := os.Stat(s.ackPath(me.id)); !os.IsNotExist(err) {
		t.Fatal("empty delivery log left behind")
	}
	putAck(t, s, me, now.Add(time.Hour))
}

func TestTombstonesCountAgainstTheStore(t *testing.T) {
	me := newDevice(t)
	now := time.Now()
	probe, _ := seal(t, me, []byte("x"), now.Add(time.Hour))
	limits := testLimits
	limits.MaxStoreBytes = int64(len(probe)) + 2*TombstoneCost
	s, err := OpenStore(dataDir(t), limits)
	if err != nil {
		t.Fatal(err)
	}
	putAck(t, s, me, now)
	putAck(t, s, me, now)
	putAck(t, s, me, now) // fits: two records and one envelope
	env, _ := seal(t, me, []byte("x"), now.Add(time.Hour))
	h, _ := ParseHeader(env)
	if _, err := s.Put(me.id, "", h, env, now); !errors.Is(err, errStoreFull) {
		t.Fatalf("got %v, want the store full", err)
	}
}

func TestTornAckRecordIsDropped(t *testing.T) {
	dir := dataDir(t)
	s, err := OpenStore(dir, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	me := newDevice(t)
	now := time.Now()
	putAck(t, s, me, now)
	f, err := os.OpenFile(s.ackPath(me.id), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(make([]byte, ackRecLen/2)) // a crash halfway through the next record
	f.Close()

	s, err = OpenStore(dir, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Tombstones(me.id); n != 1 {
		t.Fatalf("%d records after a torn write, want 1", n)
	}
	putAck(t, s, me, now)
	s, err = OpenStore(dir, testLimits)
	if err != nil {
		t.Fatal(err)
	}
	if n := s.Tombstones(me.id); n != 2 {
		t.Fatalf("%d records after appending past a torn write, want 2", n)
	}
}

func TestPendingKeepsOrderAcrossAcks(t *testing.T) {
	s, err := OpenStore(dataDir(t), testLimits)
	if err != nil {
		t.Fatal(err)
	}
	me := newDevice(t)
	now := time.Now()
	var rids []ID
	for range 200 {
		env, rid := seal(t, me, []byte("x"), now.Add(time.Hour))
		h, _ := ParseHeader(env)
		if _, err := s.Put(me.id, "", h, env, now); err != nil {
			t.Fatal(err)
		}
		rids = append(rids, rid)
	}
	// Ack every other one, out of order, enough to compact the index.
	for i := len(rids) - 2; i >= 0; i -= 2 {
		if ok, err := s.Ack(me.id, rids[i], now); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	none := func(ID) bool { return false }
	got := s.Pending(me.id, none, 1000)
	if len(got) != 100 {
		t.Fatalf("%d pending, want 100", len(got))
	}
	for i, rid := range got {
		if rid != rids[2*i+1] {
			t.Fatalf("pending[%d] out of order", i)
		}
	}
	// Skipping what is in flight, and stopping at the limit.
	skip := func(r ID) bool { return r == got[0] || r == got[1] }
	if p := s.Pending(me.id, skip, 3); len(p) != 3 || p[0] != got[2] || p[2] != got[4] {
		t.Fatal("Pending didn't skip and stop")
	}
}

func TestSendingToSelfAndAckingFillsNothing(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) { c.MaxQueueEntries = 4; c.RateBurst = 1000; c.AckBurst = 1000 })
	me, other := newDevice(t), newDevice(t)
	c := tr.dial(t, me)
	// Acked envelopes leave records, and records never fill the queue: past the
	// cap the oldest go.
	for i := range 12 {
		env, rid := seal(t, me, []byte("x"), tr.clock.Now().Add(time.Hour))
		if err := c.Send(ctx5(t), env); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		receive(t, c)
		c.Ack(rid)
		want := min(i+1, 4)
		waitFor(t, "the ack", func() bool { return tr.Store().Tombstones(me.id) == want && tr.Store().WaitingBytes(me.id) == 0 })
	}
	// Someone else can still be sent to.
	env, _ := seal(t, other, []byte("x"), tr.clock.Now().Add(time.Hour))
	if err := c.Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}
}

func TestAcksAreRateLimited(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) { c.AckRatePerSecond = 1; c.AckBurst = 1 })
	alice, bob := newDevice(t), newDevice(t)
	a, b := tr.dial(t, alice), tr.dial(t, bob)
	var rids []ID
	for range 2 {
		env, rid := seal(t, bob, []byte("x"), tr.clock.Now().Add(time.Hour))
		if err := a.Send(ctx5(t), env); err != nil {
			t.Fatal(err)
		}
		rids = append(rids, rid)
	}
	receive(t, b)
	receive(t, b)
	b.Ack(rids[0])
	b.Ack(rids[1])
	select {
	case re := <-b.Refusals():
		if re.Code != CodeRateLimited || re.ID != rids[1] {
			t.Fatalf("refusal %+v", re)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second ack wasn't refused")
	}
	if n := tr.Store().Tombstones(bob.id); n != 1 {
		t.Fatalf("%d acked, want 1", n)
	}
	// Later, the ack goes through.
	tr.clock.Advance(2 * time.Second)
	b.Ack(rids[1])
	waitFor(t, "the second ack", func() bool { return tr.Store().WaitingBytes(bob.id) == 0 })
}

func TestNothingBigBeforeSignIn(t *testing.T) {
	tr := startRelay(t, "", nil)
	ws, _ := rawConn(t, tr)
	start := time.Now()
	if err := websocket.Message.Send(ws, append([]byte{msgAuth}, bytes.Repeat([]byte{1}, 64<<10)...)); err != nil {
		t.Fatal(err)
	}
	if code := expectHangUp(t, ws); code != CodeUnauthorized {
		t.Fatalf("got %v, want unauthorized", code)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("the relay read a big frame from a connection that hadn't signed in")
	}
	waitFor(t, "the refusal to be logged", func() bool {
		return bytes.Contains(tr.logs.Bytes(), []byte("bigger than a sign-in"))
	})
	// A device can still sign in and send full-size envelopes afterwards.
	bob := newDevice(t)
	c := tr.dial(t, bob)
	env, _ := seal(t, bob, make([]byte, 32<<10), tr.clock.Now().Add(time.Hour))
	if err := c.Send(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}
