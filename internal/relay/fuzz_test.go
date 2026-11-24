package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// The relay's parsers read what any device with a key sends it, and the client's
// read what any relay sends back. These fuzz targets run in this process, on
// loopback, against relays with their data in a temporary directory.

// Whatever header the relay routes, peerproto reads the same way: a relay and a
// receiver never disagree on where the ciphertext starts or whom it is for.
func FuzzParseHeader(f *testing.F) {
	n, _ := EncLen(SuiteHybrid)
	h := Header{Version: HeaderVersion, Suite: SuiteHybrid, Expires: 1_900_000_000, Enc: make([]byte, n)}
	h.To[0], h.RelayID[0] = 1, 2
	good := append(AppendHeader(nil, h), make([]byte, MinCiphertext)...)
	f.Add(good)
	f.Add(good[:len(good)-1])
	f.Add(good[:FixedHeaderLen])
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, env []byte) {
		h, err := ParseHeader(env)
		o, ct, perr := peerproto.ParseOuter(env)
		if len(env) <= peerproto.MaxEnvelope && (err == nil) != (perr == nil) {
			t.Fatalf("the relay says %v and peerproto %v", err, perr)
		}
		if err != nil {
			return
		}
		if len(env) < MinEnvelopeLen || h.Len() > len(env)-MinCiphertext || h.To.IsZero() || h.RelayID.IsZero() {
			t.Fatalf("routed a header it can't: %d bytes, header %d", len(env), h.Len())
		}
		if !bytes.Equal(AppendHeader(nil, h), env[:h.Len()]) {
			t.Fatal("ParseHeader doesn't give back what it read")
		}
		if perr == nil && (h.Len() != o.Len() || h.To != ID(o.To) || h.RelayID != ID(o.RelayID) || len(ct) != len(env)-h.Len()) {
			t.Fatalf("relay %+v, peerproto %+v", h, o)
		}
	})
}

// splitFrames cuts fuzz input into up to 8 frames, at each "\x00\xff\x00".
func splitFrames(data []byte) [][]byte {
	parts := bytes.Split(data, []byte("\x00\xff\x00"))
	if len(parts) > 8 {
		parts = parts[:8]
	}
	return parts
}

func joinFrames(frames ...[]byte) []byte { return bytes.Join(frames, []byte("\x00\xff\x00")) }

// fuzzRelay is a relay on loopback for a fuzz run, small enough that its limits are
// reached: a fuzzer that fills it finds what happens then.
func fuzzRelay(tb testing.TB) (*Server, string) {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "ws://" + ln.Addr().String()
	cfg.InsecureWS = true
	cfg.DataDir = filepath.Join(tb.TempDir(), "relay")
	cfg.SweepInterval = Duration(time.Second)
	cfg.MaxQueueBytes = 4 << 20
	cfg.MaxSenderBytes = 4 << 20
	cfg.RequireAllowLists = false // the devices that check it still routes publish no lists
	cfg.MaxStoreBytes = 64 << 20
	cfg.MaxMailboxes = 256
	// The devices that check the relay still works send once per input.
	cfg.RatePerSecond, cfg.RateBurst = 1e6, 1e6
	cfg.AckRatePerSecond, cfg.AckBurst = 1e6, 1e6
	srv, err := New(cfg, WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	tb.Cleanup(func() {
		cancel()
		<-done
	})
	return srv, cfg.Origin
}

// rawDial signs in to origin with d and hands back the bare WebSocket, for sending
// frames no Client would.
func rawDial(tb testing.TB, origin string, d *device) (*websocket.Conn, ID) {
	tb.Helper()
	cfg, err := websocket.NewConfig(origin+Path, origin)
	if err != nil {
		tb.Fatal(err)
	}
	ws, err := cfg.DialContext(context.Background())
	if err != nil {
		tb.Fatal(err)
	}
	ws.PayloadType = websocket.BinaryFrame
	ws.MaxPayloadBytes = 1 + DefaultConfig().MaxEnvelopeBytes
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	dev, err := signIn(ws, origin, d)
	if err != nil {
		tb.Fatal(err)
	}
	return ws, dev
}

// What a signed-in device sends, in any order and any shape, never takes the relay
// down or wedges it: afterwards it still answers a ping from another device, and
// still routes an envelope between two others.
func FuzzServerFrames(f *testing.F) {
	_, origin := fuzzRelay(f)
	other := newDevice(f)
	env, rid := seal(f, other, []byte("hi"), time.Now().Add(time.Hour))
	mb := ID{9}
	f.Add(joinFrames(frame(msgSend, env), frame(msgAck, rid[:]), frame(msgPing)))
	f.Add(joinFrames(frame(msgMailboxPut, mb[:], []byte("x")), frame(msgMailboxGet, mb[:], []byte{0, 0, 0, 0})))
	f.Add(joinFrames(frame(msgSend), frame(msgAck), frame(msgMailboxPut, mb[:]), frame(msgMailboxGet, mb[:]), []byte{}))
	f.Add(joinFrames(frame(msgAuth, make([]byte, authLen-1)), frame(msgDeliver, env), frame(0x99)))
	f.Add(joinFrames(frame(msgSend, env[:FixedHeaderLen+10])))
	alice, bob := newDevice(f), newDevice(f)
	ac, err := Dial(context.Background(), origin, alice, DialOptions{AllowInsecure: true, Timeout: 5 * time.Second})
	if err != nil {
		f.Fatal(err)
	}
	bc, err := Dial(context.Background(), origin, bob, DialOptions{AllowInsecure: true, Timeout: 5 * time.Second})
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { ac.Close(); bc.Close() })
	var mu sync.Mutex // one input at a time on the shared clients
	f.Fuzz(func(t *testing.T, data []byte) {
		mu.Lock()
		defer mu.Unlock()
		ws, _ := rawDial(t, origin, newDevice(t))
		defer ws.Close()
		read := make(chan struct{})
		go func() {
			defer close(read)
			for {
				var msg []byte
				if websocket.Message.Receive(ws, &msg) != nil {
					return
				}
			}
		}()
		for _, fr := range splitFrames(data) {
			if websocket.Message.Send(ws, fr) != nil {
				break
			}
		}
		_ = websocket.Message.Send(ws, frame(msgPing))
		ws.Close()
		<-read
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := ac.Ping(ctx); err != nil {
			t.Fatalf("the relay stopped answering another device: %v", err)
		}
		// It expires soon, so its delivery record does too: otherwise a long run fills
		// bob's queue with them, the lock-out the review reports.
		e, _ := seal(t, bob, []byte("still routing"), time.Now().Add(3*time.Second))
		if err := ac.Send(ctx, e); err != nil {
			t.Fatalf("the relay stopped routing: %v", err)
		}
		select {
		case got := <-bc.Deliveries():
			h, _ := ParseHeader(got)
			_ = bc.Ack(h.RelayID)
		case <-ctx.Done():
			t.Fatal("the relay stopped delivering")
		}

	})
}

// What a hostile relay sends a client, in any order and any shape, never panics it,
// and never makes Send report an envelope stored that the relay didn't accept by its
// relay id.
func FuzzClientFrames(f *testing.F) {
	next := make(chan [][]byte, 1)
	origin := hostileRelay(f, func(ws *websocket.Conn) {
		frames := <-next
		for _, fr := range frames {
			if websocket.Message.Send(ws, fr) != nil {
				return
			}
		}
		// Hang up after a moment, so whatever is waiting on the client hears it.
		time.Sleep(time.Millisecond) // sleep: hang up after a moment so the client is already waiting
	})
	me := newDevice(f)
	env, _ := seal(f, me, []byte("x"), time.Now().Add(time.Hour))
	var rid ID
	for i := range rid {
		rid[i] = 0x11
	}
	copy(env[27:43], rid[:])
	mb := ID{0x22}
	seq := binary.BigEndian.AppendUint32(nil, 1)
	f.Add(joinFrames(frame(msgAccepted, rid[:])))
	f.Add(joinFrames(frame(msgRejected, rid[:]), frame(msgRejected, rid[:], []byte{4}, []byte("full"))))
	f.Add(joinFrames(frame(msgMailboxOK, mb[:], seq), frame(msgMailboxMsg, mb[:], seq, []byte("hello")), frame(msgRejected, mb[:], []byte{9})))
	f.Add(joinFrames(frame(msgDeliver, env), frame(msgPong), frame(msgError, []byte{1}, []byte("bye")), frame(msgError)))
	f.Add(joinFrames([]byte{}, frame(0x99), frame(msgChallenge, make([]byte, 32)), frame(msgAuthOK)))
	f.Fuzz(func(t *testing.T, data []byte) {
		frames := splitFrames(data)
		accepted := false
		for _, fr := range frames {
			if len(fr) >= 17 && fr[0] == msgAccepted && ID(fr[1:17]) == rid {
				accepted = true
			}
		}
		next <- frames
		c, err := Dial(context.Background(), origin, me, DialOptions{AllowInsecure: true, Timeout: 5 * time.Second})
		if err != nil {
			<-next
			t.Fatal(err)
		}
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		var sendErr, putErr error
		wg.Add(2)
		go func() { defer wg.Done(); sendErr = c.Send(ctx, env) }()
		go func() { defer wg.Done(); _, putErr = c.MailboxPut(ctx, mb, []byte("p")) }()
		_ = c.MailboxGet(mb, 0)
		_ = c.Ping(ctx)
	drain:
		for {
			select {
			case <-c.Deliveries():
			case <-c.Mailbox():
			case <-c.Refusals():
			case <-c.Done():
				break drain
			case <-ctx.Done():
				t.Fatal("the client didn't hear the relay hang up")
			}
		}
		wg.Wait()
		if sendErr == nil && !accepted {
			t.Fatal("Send said stored with no accept for its relay id")
		}
		_ = putErr
	})
}
