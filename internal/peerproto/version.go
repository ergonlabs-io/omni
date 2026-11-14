package peerproto

import (
	"errors"
	"fmt"
	"slices"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// Protocol versions. Peers don't meet to agree on one: an envelope may wait days at
// a relay for a recipient that is offline. Instead each device publishes the versions
// it opens in its signed envelope-key bundle (identity.Bundle.Versions; a bundle that
// lists none opens only v1), a sender seals with the highest version both it and the
// recipient's bundle name, and the envelope's version byte says which it used. A
// receiver refuses one it doesn't open in plain words, as ErrNewerVersion or
// ErrOldVersion, never as ErrMalformed.
//
// Versions 1 to MaxHeaderVersion share v1's outer header, so a relay routes them all
// without knowing what they are. A version that changes the outer header must be
// MaxHeaderVersion+1 or more, which relays built before it refuse.
const MaxHeaderVersion = identity.MaxProtocolVersion

// Supported is the protocol versions this build seals and opens, ascending.
var Supported = []uint8{Version}

var (
	// ErrNewerVersion is an envelope sealed with a version newer than this omni
	// opens: this omni needs updating.
	ErrNewerVersion = errors.New("envelope sealed with a newer protocol version")
	// ErrOldVersion is an envelope sealed with a version this omni no longer opens:
	// the sender needs updating.
	ErrOldVersion = errors.New("envelope sealed with a protocol version this omni no longer opens")
	// ErrNoCommonVersion is a recipient whose bundle names no version this omni
	// seals with.
	ErrNoCommonVersion = errors.New("no protocol version in common")
)

// VersionError says, in words a person can act on, which side needs updating. It
// wraps ErrNewerVersion, ErrOldVersion or ErrNoCommonVersion.
type VersionError struct {
	Err    error
	Peer   identity.DeviceID // the other device, when known
	Got    uint8             // the envelope's version, for a refusal
	Theirs []uint8           // the peer's versions, for ErrNoCommonVersion
	Ours   []uint8
}

func (e *VersionError) Unwrap() error { return e.Err }

func (e *VersionError) Error() string {
	ours := versionList(e.Ours)
	switch e.Err {
	case ErrNewerVersion:
		return fmt.Sprintf("%v: sent with protocol v%d; this omni speaks %s: update omni", e.Err, e.Got, ours)
	case ErrOldVersion:
		return fmt.Sprintf("%v: sent with protocol v%d, which this omni no longer speaks (it speaks %s): the sender must update omni", e.Err, e.Got, ours)
	}
	peer := "the recipient"
	if e.Peer != "" {
		peer = fmt.Sprintf("%q", e.Peer)
	}
	if len(e.Theirs) > 0 && len(e.Ours) > 0 && e.Theirs[0] > e.Ours[len(e.Ours)-1] {
		return fmt.Sprintf("%v: %s speaks %s and this omni speaks %s: update omni", e.Err, peer, versionList(e.Theirs), ours)
	}
	return fmt.Sprintf("%v: %s speaks %s and this omni no longer does (it speaks %s): %s must update omni", e.Err, peer, versionList(e.Theirs), ours, peer)
}

func versionList(vs []uint8) string {
	if len(vs) == 0 {
		return "no protocol version"
	}
	s := "protocol "
	for i, v := range vs {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprintf("v%d", v)
	}
	return s
}

// Negotiate is the highest version in both lists, and false if there is none.
func Negotiate(ours, theirs []uint8) (uint8, bool) {
	best, ok := uint8(0), false
	for _, v := range ours {
		if slices.Contains(theirs, v) && v >= best {
			best, ok = v, true
		}
	}
	return best, ok
}

// checkVersion is nil if versions opens v, and otherwise why not.
func checkVersion(v uint8, versions []uint8) error {
	if slices.Contains(versions, v) {
		return nil
	}
	e := &VersionError{Got: v, Ours: versions, Err: ErrOldVersion}
	if len(versions) == 0 || v > versions[len(versions)-1] {
		e.Err = ErrNewerVersion
	}
	return e
}
