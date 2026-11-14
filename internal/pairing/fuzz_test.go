package pairing

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// What pairing reads comes from the other side of a relay mailbox: whoever has the
// nameplate, the relay included. These fuzz targets run the exchange against a
// mailbox that answers with the fuzzer's bytes.

// scripted is a mailbox whose other side says what the fuzzer wrote, one message
// per Recv, and then nothing.
type scripted struct {
	in  [][]byte
	out [][]byte
}

var errScriptDone = errors.New("the other side said nothing more")

func (m *scripted) Put(_ context.Context, data []byte) error {
	m.out = append(m.out, bytes.Clone(data))
	return nil
}

func (m *scripted) Recv(context.Context) ([]byte, error) {
	if len(m.in) == 0 {
		return nil, errScriptDone
	}
	b := m.in[0]
	m.in = m.in[1:]
	return b, nil
}

func fuzzSelf(tb testing.TB, device identity.DeviceID) Self {
	tb.Helper()
	k, err := identity.GenerateKey()
	if err != nil {
		tb.Fatal(err)
	}
	ek, err := identity.GenerateEnvelopeKey(time.Now())
	if err != nil {
		tb.Fatal(err)
	}
	b, err := identity.NewBundle(k, device, ek)
	if err != nil {
		tb.Fatal(err)
	}
	return Self{Key: k, Device: device, Bundle: b}
}

func splitMessages(data []byte) [][]byte {
	parts := bytes.Split(data, []byte("\x00\xff\x00"))
	if len(parts) > 6 {
		parts = parts[:6]
	}
	return parts
}

// record runs a real pairing between a and b on code, and returns what each side
// left in the mailbox, as seeds: the fuzzer starts from messages of the right shape.
func record(tb testing.TB, code Code, a, b Self) (fromA, fromB [][]byte) {
	tb.Helper()
	aIn, bIn := make(chan []byte, 8), make(chan []byte, 8)
	ma, mb := &chanBox{out: bIn, in: aIn}, &chanBox{out: aIn, in: bIn}
	ok := Decide{Check: func(Found) error { return nil }, Pin: func(Found) error { return nil }}
	done := make(chan error, 1)
	go func() {
		_, err := Join(context.Background(), mb, code, b, ok)
		done <- err
	}()
	if _, err := Initiate(context.Background(), ma, code, a, ok); err != nil {
		tb.Fatal(err)
	}
	if err := <-done; err != nil {
		tb.Fatal(err)
	}
	return mb.got, ma.got
}

type chanBox struct {
	out, in chan []byte
	got     [][]byte // what this side received
}

func (c *chanBox) Put(_ context.Context, d []byte) error { c.out <- bytes.Clone(d); return nil }
func (c *chanBox) Recv(ctx context.Context) ([]byte, error) {
	select {
	case d := <-c.in:
		c.got = append(c.got, d)
		return d, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Someone who doesn't know the code is never pinned, by either side, whatever they
// send: CPace gives them one live guess per code. Each run starts afresh, so what a
// recorded pairing said doesn't work twice either. Nothing panics, and a side that
// is answered wrongly sends nothing sealed after it.
func FuzzPairingExchange(f *testing.F) {
	code, err := ParseCode("7KQ3-M9XD-2RTV")
	if err != nil {
		f.Fatal(err)
	}
	a, b := fuzzSelf(f, "priya-mac"), fuzzSelf(f, "sam-mac")
	fromA, fromB := record(f, code, a, b)
	f.Add(true, bytes.Join(fromB, []byte("\x00\xff\x00")))
	f.Add(false, bytes.Join(fromA, []byte("\x00\xff\x00")))
	f.Add(true, []byte{version, msgAbort, abortWrongCode})
	f.Add(false, []byte{version, msgStart})
	f.Fuzz(func(t *testing.T, initiator bool, data []byte) {
		mb := &scripted{in: splitMessages(data)}
		pinned := false
		decide := Decide{Check: func(Found) error { return nil }, Pin: func(Found) error { pinned = true; return nil }}
		var err error
		if initiator {
			_, err = Initiate(context.Background(), mb, code, a, decide)
		} else {
			_, err = Join(context.Background(), mb, code, b, decide)
		}
		if pinned || err == nil {
			t.Fatalf("paired with whoever sent this (%v)", err)
		}
		// A's payload goes only in its confirm, after B's mac checked; B's only in its
		// finish, after A's did. With the code unknown neither mac checks, so neither
		// payload goes.
		for _, m := range mb.out {
			if len(m) >= 2 && (m[1] == msgConfirm || m[1] == msgFinish) {
				t.Fatalf("sent its payload (type %#02x) to whoever sent this", m[1])
			}
		}
	})
}

// A payload is the other side's own words, sealed under the key the code gave.
// readPayload takes one only if its identity key signed this run's transcript, its
// bundle is signed by that key for the device it names, and it isn't this device.
func FuzzReadPayload(f *testing.F) {
	a, me := fuzzSelf(f, "priya-mac"), fuzzSelf(f, "sam-mac")
	tr := bytes.Repeat([]byte{5}, 80)
	p, err := makePayload(a, "A", tr)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(p)
	old, err := identity.GenerateKey()
	if err != nil {
		f.Fatal(err)
	}
	a.Successions = []identity.Succession{identity.NewSuccession(old, a.Key, time.Now())}
	if p, err = makePayload(a, "A", tr); err != nil {
		f.Fatal(err)
	}
	f.Add(p)
	f.Fuzz(func(t *testing.T, data []byte) {
		found, err := readPayload(data, "A", tr, me.Key.Public())
		if err != nil {
			return
		}
		if found.Identity.Equal(me.Key.Public()) {
			t.Fatal("took this device's own key")
		}
		if err := found.Bundle.Verify(found.Identity); err != nil || found.Bundle.Device != found.Device {
			t.Fatalf("took a bundle that isn't the device's: %v", err)
		}
		if _, err := readPayload(data, "B", tr, me.Key.Public()); err == nil {
			t.Fatal("a payload signed for A read as B's")
		}
		if _, err := readPayload(data, "A", append(bytes.Clone(tr), 0), me.Key.Public()); err == nil {
			t.Fatal("a payload signed for one run read in another")
		}
	})
}
