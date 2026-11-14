package daemon

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/peerproto"
)

func TestRemotePartsRoundTripAndRefuseWhatIsMalformed(t *testing.T) {
	id := newStreamID()
	for _, p := range []remotePart{
		{op: remoteOpen, stream: id},
		{op: remoteAccept, stream: id},
		{op: remoteRefuse, stream: id, data: []byte("no_grant")},
		{op: remoteData, stream: id, seq: 7, data: []byte("x")},
		{op: remoteClose, stream: id, seq: 9, data: []byte("paused")},
	} {
		got, err := parseRemotePart(p.marshal())
		if err != nil || got.op != p.op || got.stream != p.stream || got.seq != p.seq || !bytes.Equal(got.data, p.data) {
			t.Fatalf("%+v -> %+v, %v", p, got, err)
		}
	}
	for name, b := range map[string][]byte{
		"short":          {1, remoteOpen},
		"version":        append([]byte{2}, remotePart{op: remoteOpen}.marshal()[1:]...),
		"unknown op":     remotePart{op: 99}.marshal(),
		"open with data": remotePart{op: remoteOpen, data: []byte("x")}.marshal(),
		"empty data":     remotePart{op: remoteData}.marshal(),
		"big data":       remotePart{op: remoteData, data: make([]byte, remotePartMax+1)}.marshal(),
		"reason text":    remotePart{op: remoteClose, data: []byte("Revoked: \x1b[31m")}.marshal(),
		"empty reason":   remotePart{op: remoteRefuse}.marshal(),
	} {
		if _, err := parseRemotePart(b); !errors.Is(err, errRemoteMalformed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFramesSurviveAnySplit(t *testing.T) {
	frames := [][]byte{[]byte(`{"a":1}`), bytes.Repeat([]byte("z"), 1000), []byte(`{}`)}
	var stream []byte
	for _, f := range frames {
		stream = appendFrame(stream, f)
	}
	for size := 1; size <= len(stream); size += 7 {
		var r frameReader
		var got [][]byte
		for i := 0; i < len(stream); i += size {
			out, err := r.add(stream[i:min(i+size, len(stream))])
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, out...)
		}
		if len(got) != len(frames) {
			t.Fatalf("split %d: %d frames", size, len(got))
		}
		for i := range frames {
			if !bytes.Equal(got[i], frames[i]) {
				t.Fatalf("split %d: frame %d differs", size, i)
			}
		}
	}
	var r frameReader
	if _, err := r.add([]byte{0, 0, 0, 0}); !errors.Is(err, errRemoteMalformed) {
		t.Fatalf("an empty frame: %v", err)
	}
	if _, err := r.add([]byte{0xff, 0xff, 0xff, 0xff}); !errors.Is(err, errRemoteMalformed) {
		t.Fatalf("a huge frame: %v", err)
	}
}

// bareStream is a stream with no link under it, to feed parts to.
func bareStream(t *testing.T) *rstream {
	t.Helper()
	p := &PeerLink{opts: PeerLinkOptions{Log: discardLog}, ctx: context.Background()}
	m := newRemoteMux(p)
	s := m.newStream(streamKey{id: newStreamID()}, true, "x", "fp", recipientZero, nil)
	s.next = 1
	return s
}

func dataPart(seq uint64, frame string) remotePart {
	return remotePart{op: remoteData, seq: seq, data: appendFrame(nil, []byte(frame))}
}

func TestPartsArePutBackInOrder(t *testing.T) {
	s := bareStream(t)
	for _, seq := range []uint64{3, 1, 1, 4, 2} {
		s.take(dataPart(seq, string(rune('a'+seq))))
	}
	for _, want := range []string{"b", "c", "d", "e"} {
		select {
		case f := <-s.in:
			if string(f) != want {
				t.Fatalf("got %q, want %q", f, want)
			}
		default:
			t.Fatalf("missing %q", want)
		}
	}
	if len(s.in) != 0 || s.isDone() {
		t.Fatal("a duplicate was delivered, or the stream ended")
	}
}

func TestTooManyPartsAheadOfAGapEndTheStream(t *testing.T) {
	s := bareStream(t)
	for seq := uint64(2); seq <= remoteEarlyMax+2; seq++ {
		s.take(dataPart(seq, "x"))
	}
	if !s.isDone() || s.reason != remoteWhyLost {
		t.Fatalf("done %v, why %q", s.isDone(), s.reason)
	}
}

func TestAPartMissingForTooLongEndsTheStream(t *testing.T) {
	s := bareStream(t)
	s.inMu.Lock()
	s.gap = time.AfterFunc(time.Millisecond, func() { s.end(remoteWhyLost, true) })
	s.inMu.Unlock()
	waitUntil(t, "the gap to end it", time.Second, s.isDone)
}

var recipientZero peerproto.Recipient
