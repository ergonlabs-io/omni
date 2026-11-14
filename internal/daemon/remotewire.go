package daemon

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// Remote control is a person on a paired device driving this device's sessions as a
// client: the client protocol's own JSON-RPC frames, carried end to end in envelopes
// between the two daemons. Each connection is a stream. The device that dials picks
// its id; each direction numbers its parts from 0, so the other side puts them back
// in order, and a part lost for good ends the stream rather than leave a gap in it.
//
// An envelope's body, all big-endian:
//
//	version 1  = remoteWireVersion
//	op      1  one of the ops below
//	stream  16 random, chosen by the dialer
//	seq     8  this direction's number for the part
//	data    …  for data, a piece of the stream of frames; for refuse and close, why,
//	           as a short code; for the others, nothing
//
// The stream of frames is each frame as a u32 length and its bytes. A part holds as
// many frames as were waiting, or a piece of one too big for a part, so a backlog
// travels in few envelopes, which a relay's per-device rate needs.
const (
	// RemoteControlType is the envelope type remote control travels in.
	RemoteControlType = "omni.remote.control"

	remoteWireVersion = 1
	remoteHeaderLen   = 1 + 1 + 16 + 8

	// remotePartMax bounds the data in one part, well inside an envelope's inner
	// limit with its padding.
	remotePartMax = 256 << 10
	// remoteFrameMax bounds one frame, as the client protocol does.
	remoteFrameMax = 16 << 20
	// remoteReasonMax bounds a refusal's or a close's code.
	remoteReasonMax = 64
	// remoteTTL is how long a part may wait at a relay. A stream is live: a part that
	// waits longer than this is for a connection that has gone.
	remoteTTL = 2 * time.Minute
)

// The ops.
const (
	remoteOpen   byte = 1 // dialer → served: start a stream
	remoteAccept byte = 2 // served → dialer: it is open
	remoteRefuse byte = 3 // served → dialer: it isn't, and why
	remoteData   byte = 4 // either way: frames
	remoteClose  byte = 5 // either way: it has ended, and why
)

var errRemoteMalformed = errors.New("malformed remote control part")

// streamID names a remote control stream.
type streamID [16]byte

func newStreamID() streamID {
	var id streamID
	rand.Read(id[:])
	return id
}

func (id streamID) String() string { return hex.EncodeToString(id[:]) }

// remotePart is one envelope's body.
type remotePart struct {
	op     byte
	stream streamID
	seq    uint64
	data   []byte
}

func (p remotePart) marshal() []byte {
	b := make([]byte, 0, remoteHeaderLen+len(p.data))
	b = append(b, remoteWireVersion, p.op)
	b = append(b, p.stream[:]...)
	b = binary.BigEndian.AppendUint64(b, p.seq)
	return append(b, p.data...)
}

func parseRemotePart(b []byte) (remotePart, error) {
	if len(b) < remoteHeaderLen || b[0] != remoteWireVersion {
		return remotePart{}, errRemoteMalformed
	}
	p := remotePart{op: b[1], seq: binary.BigEndian.Uint64(b[18:26]), data: b[remoteHeaderLen:]}
	copy(p.stream[:], b[2:18])
	switch p.op {
	case remoteOpen, remoteAccept:
		if len(p.data) != 0 {
			return remotePart{}, errRemoteMalformed
		}
	case remoteRefuse, remoteClose:
		if !reasonCode(p.data) {
			return remotePart{}, errRemoteMalformed
		}
	case remoteData:
		if len(p.data) == 0 || len(p.data) > remotePartMax {
			return remotePart{}, errRemoteMalformed
		}
	default:
		return remotePart{}, errRemoteMalformed
	}
	return p, nil
}

// reasonCode is a refusal's or a close's code: a few lower-case letters and
// underscores, so nothing in one can be read as anything else in a log.
func reasonCode(b []byte) bool {
	if len(b) == 0 || len(b) > remoteReasonMax {
		return false
	}
	for _, c := range b {
		if (c < 'a' || c > 'z') && c != '_' {
			return false
		}
	}
	return true
}

// appendFrame adds a frame to a stream of frames.
func appendFrame(b, frame []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(frame)))
	return append(b, frame...)
}

// frameReader takes a stream of frames in pieces and gives back whole frames.
type frameReader struct {
	buf []byte
}

// add takes the next piece and returns the frames it completes.
func (r *frameReader) add(piece []byte) ([][]byte, error) {
	r.buf = append(r.buf, piece...)
	var out [][]byte
	for len(r.buf) >= 4 {
		n := binary.BigEndian.Uint32(r.buf)
		if n == 0 || n > remoteFrameMax {
			return nil, fmt.Errorf("%w: a frame of %d bytes", errRemoteMalformed, n)
		}
		if uint64(len(r.buf)-4) < uint64(n) {
			break
		}
		out = append(out, append([]byte(nil), r.buf[4:4+n]...))
		r.buf = r.buf[4+n:]
	}
	if len(r.buf) == 0 {
		r.buf = nil // let a big frame's buffer go
	}
	return out, nil
}
