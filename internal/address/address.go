// Package address keeps what sessions are called. An address is
// person-device/project/session, and nothing stored holds one: a session's log and
// meta hold IDs, and the address is put together from the names of the moment.
//
// Every name here was given by the owner of this daemon, through a client they
// granted. Nothing a peer sends names anything (D33). What peers are called is
// decided when they pair, and a message says who sent it by the daemon's word.
package address

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/policy"
)

// sessionIDPrefix starts every session ID. A name that looked like one could stand
// in for a session it isn't.
const sessionIDPrefix = "ses_"

// maxName is the longest session name, in bytes. An address gets shown on one line.
const maxName = 64

var (
	// ErrGone is a session that was deleted. Its address stays reserved, so a sender
	// hears that instead of nothing, and instead of reaching whoever took the name.
	ErrGone = errors.New("address: gone")
	// ErrNameTaken means another session has the name, now, as an alias or before it
	// was deleted.
	ErrNameTaken = errors.New("address: name taken")
	// ErrInvalid is a name or an address that can't be one.
	ErrInvalid = errors.New("address: invalid")
	// ErrElsewhere is an address on another device.
	ErrElsewhere = errors.New("address: on another device")
)

// Address is the parts of an address. Device and Project can be empty: a session
// with no project has no middle part, and a bare name means this device.
type Address struct {
	Device  string
	Project string
	Session string
}

// Parse reads an address, or a session's bare name. It says what was written and
// nothing about whether it means anything.
func Parse(s string) (Address, error) {
	parts := strings.Split(s, "/")
	if strings.ContainsFunc(s, unusable) || slices.Contains(parts, "") {
		return Address{}, fmt.Errorf("%w address %q", ErrInvalid, s)
	}
	switch len(parts) {
	case 1:
		return Address{Session: parts[0]}, nil
	case 2:
		return Address{Device: parts[0], Session: parts[1]}, nil
	case 3:
		return Address{Device: parts[0], Project: parts[1], Session: parts[2]}, nil
	}
	return Address{}, fmt.Errorf("%w address %q", ErrInvalid, s)
}

func (a Address) String() string {
	if a.Project == "" {
		return a.Device + "/" + a.Session
	}
	return a.Device + "/" + a.Project + "/" + a.Session
}

// unusable is what can't be part of any name: the separators, and what a terminal
// would act on or hide, which would let one name read as another.
func unusable(r rune) bool {
	return r == '\\' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

// CheckName refuses what can't name a session. Policy gives "parent", "child" and
// "person" a meaning of their own, so a session called any of them could pass for
// someone it isn't. A session named before "person" was reserved keeps its name.
func CheckName(name string) error {
	switch {
	case name == "", name == ".", name == "..", len(name) > maxName,
		name == policy.PeerParent, name == policy.PeerChild, name == policy.PeerPerson,
		strings.HasPrefix(name, sessionIDPrefix),
		strings.HasPrefix(name, "-"),
		// #name is a project channel to the message tool.
		strings.HasPrefix(name, "#"),
		name != strings.TrimSpace(name),
		strings.ContainsFunc(name, func(r rune) bool { return r == '/' || unusable(r) }):
		return fmt.Errorf("%w session name %q", ErrInvalid, name)
	}
	return nil
}

// Segment is what stands for a session in its address: its name, or its ID until it
// has one.
func Segment(id, name string) string { return cmp.Or(name, id) }
