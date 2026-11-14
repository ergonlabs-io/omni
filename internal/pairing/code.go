// Package pairing pins a peer's key: two devices that share a short code meet in
// a relay's pairing mailbox, run CPace (a PAKE) on the code, confirm they got the
// same key, and swap their identity keys and envelope key bundles under it. The
// design, with the threat cases, is written up for the crypto review (C3-18);
// this file and protocol.go say what the code does.
package pairing

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/ergonlabs-io/omni/internal/relay"
)

// A code is three groups of four characters of Crockford's base32, like
// 7KQ3-M9XD-2RTV. The first group is the nameplate, which picks the mailbox and is
// not secret. The other two are the password, 40 bits, which CPace is run on.
//
// Why 40 bits: CPace gives nobody an offline test of a guess, the relay included.
// A guess needs a live run against the device that showed the code, and that
// device answers exactly one run and then the code is burned. So a guesser's
// chance per code is 2^-40, about one in a trillion, and every failed guess shows
// as a failed pairing.
const (
	groupLen       = 4
	nameplateLen   = groupLen     // 20 bits
	passwordLen    = 2 * groupLen // 40 bits
	codeAlphabet   = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	mailboxContext = "omni/v1/pair-mailbox"
)

// PasswordBits is how many bits of the code are secret.
const PasswordBits = passwordLen * 5

// ErrBadCode is a code that isn't three groups of four of the alphabet.
var ErrBadCode = errors.New("a pairing code is three groups of four letters and digits, like 7KQ3-M9XD-2RTV")

// Code is a pairing code.
type Code struct {
	nameplate string
	password  string
}

// NewCode draws a code at random.
func NewCode() (Code, error) {
	s, err := randomChars(nameplateLen + passwordLen)
	if err != nil {
		return Code{}, err
	}
	return Code{nameplate: s[:nameplateLen], password: s[nameplateLen:]}, nil
}

func randomChars(n int) (string, error) {
	var b strings.Builder
	var buf [4]byte
	for b.Len() < n {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("draw a pairing code: %w", err)
		}
		// 32 divides 2^32, so taking the value mod 32 is uniform.
		b.WriteByte(codeAlphabet[binary.BigEndian.Uint32(buf[:])%32])
	}
	return b.String(), nil
}

// ParseCode reads a code as a person typed it: any case, with or without dashes
// and spaces, I and L read as 1 and O as 0.
func ParseCode(s string) (Code, error) {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch {
		case r == '-' || r == ' ':
			continue
		case r == 'I' || r == 'L':
			r = '1'
		case r == 'O':
			r = '0'
		}
		if !strings.ContainsRune(codeAlphabet, r) {
			return Code{}, ErrBadCode
		}
		b.WriteRune(r)
	}
	c := b.String()
	if len(c) != nameplateLen+passwordLen {
		return Code{}, ErrBadCode
	}
	return Code{nameplate: c[:nameplateLen], password: c[nameplateLen:]}, nil
}

// String is the code to show: XXXX-XXXX-XXXX.
func (c Code) String() string {
	return c.nameplate + "-" + c.password[:groupLen] + "-" + c.password[groupLen:]
}

// Mailbox is the relay mailbox the code picks.
func (c Code) Mailbox() relay.ID {
	sum := sha256.Sum256([]byte(mailboxContext + c.nameplate))
	return relay.ID(sum[:16])
}
