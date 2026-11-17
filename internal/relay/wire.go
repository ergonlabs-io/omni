package relay

import (
	"crypto/ed25519"
	"fmt"
)

// The relay protocol. Every message is one binary WebSocket message whose first
// byte says what it is. The server speaks first, with a challenge; until the device
// has answered it with a valid signature, the only message the relay reads is that
// answer.
//
//	relay  -> device  challenge     0x01  challenge[32]
//	device -> relay   auth          0x02  pubkey[32] sig[64]
//	relay  -> device  auth ok       0x03  device id[16]
//	device -> relay   send          0x10  envelope
//	relay  -> device  accepted      0x11  relay id[16]
//	relay  -> device  rejected      0x12  id[16] code[1] reason (UTF-8)
//	relay  -> device  deliver       0x20  envelope
//	device -> relay   ack           0x21  relay id[16]
//	device -> relay   mailbox put   0x30  mailbox[16] message
//	device -> relay   mailbox get   0x32  mailbox[16] after seq[4]
//	relay  -> device  mailbox msg   0x33  mailbox[16] seq[4] message
//	relay  -> device  mailbox ok    0x34  mailbox[16] seq[4]
//	device -> relay   ping          0x40
//	relay  -> device  pong          0x41
//	device -> relay   allow-list    0x50  signed allow-list (see AllowList)
//	relay  -> device  allow ok      0x51
//	relay  -> device  allow refused 0x52  code[1] reason (UTF-8)
//	device -> relay   org policy?   0x60
//	relay  -> device  org policy    0x61  signed policy, or nothing (see Config.OrgPolicy)
//	relay  -> device  error         0x7f  code[1] reason, and the relay hangs up
//
// The device signs AuthMessage(challenge, origin), where origin is the relay URL it
// dialed. A signature is good for one connection to one relay.
const (
	msgChallenge  byte = 0x01
	msgAuth       byte = 0x02
	msgAuthOK     byte = 0x03
	msgSend       byte = 0x10
	msgAccepted   byte = 0x11
	msgRejected   byte = 0x12
	msgDeliver    byte = 0x20
	msgAck        byte = 0x21
	msgMailboxPut byte = 0x30
	msgMailboxGet byte = 0x32
	msgMailboxMsg byte = 0x33
	msgMailboxOK  byte = 0x34
	msgPing       byte = 0x40
	msgPong       byte = 0x41
	msgAllowList  byte = 0x50
	msgAllowOK    byte = 0x51
	msgAllowNo    byte = 0x52
	msgOrgGet     byte = 0x60
	msgOrgPolicy  byte = 0x61
	msgError      byte = 0x7f

	challengeLen = 32
	authLen      = 1 + ed25519.PublicKeySize + ed25519.SignatureSize
)

// authContext is the sign-in's domain tag: it separates relay sign-ins from
// anything else a device key signs. No other context a device key signs under
// starts with it, or is a prefix of it (TestSigningContextsArePrefixFree), so a
// sign-in signature, over whatever challenge a hostile relay picks, never verifies
// as an envelope's, an allow-list's, a bundle's or a vouch's, and none of those
// verifies as a sign-in.
const authContext = "omni/v1/relay-auth"

// AuthMessage is what a device signs to sign in: the context, the relay's
// challenge, and the relay's origin.
func AuthMessage(challenge []byte, origin string) []byte {
	m := make([]byte, 0, len(authContext)+len(challenge)+len(origin))
	m = append(m, authContext...)
	m = append(m, challenge...)
	return append(m, origin...)
}

// Code says why the relay refused something.
type Code byte

const (
	CodeMalformed     Code = 1
	CodeTooLarge      Code = 2
	CodeExpired       Code = 3
	CodeQueueFull     Code = 4
	CodeRateLimited   Code = 5
	CodeConflict      Code = 6
	CodeDenied        Code = 7
	CodeMailboxFull   Code = 8
	CodeMailboxClosed Code = 9
	CodeUnavailable   Code = 10
	CodeUnauthorized  Code = 11
	CodeTimeout       Code = 12
	// CodeNotListed: the recipient's allow-list doesn't name the sender, or the
	// recipient has published none and the relay requires one. It can change: the
	// recipient publishes a new list when it pairs.
	CodeNotListed Code = 13
	// CodeSenderQuota: the sender has as much waiting for this recipient as one
	// sender may. Other senders to the same recipient aren't affected.
	CodeSenderQuota Code = 14
)

func (c Code) String() string {
	switch c {
	case CodeMalformed:
		return "malformed"
	case CodeTooLarge:
		return "too large"
	case CodeExpired:
		return "expired"
	case CodeQueueFull:
		return "queue full"
	case CodeRateLimited:
		return "rate limited"
	case CodeConflict:
		return "conflict"
	case CodeDenied:
		return "denied"
	case CodeMailboxFull:
		return "mailbox full"
	case CodeMailboxClosed:
		return "mailbox closed"
	case CodeUnavailable:
		return "unavailable"
	case CodeUnauthorized:
		return "unauthorized"
	case CodeTimeout:
		return "timeout"
	case CodeNotListed:
		return "not listed"
	case CodeSenderQuota:
		return "sender quota"
	}
	return fmt.Sprintf("code %d", byte(c))
}

// RejectError is a refusal from the relay.
type RejectError struct {
	ID     ID
	Code   Code
	Reason string
}

func (e *RejectError) Error() string {
	if e.Reason == "" {
		return "relay refused: " + e.Code.String()
	}
	return "relay refused: " + e.Code.String() + ": " + e.Reason
}

func frame(typ byte, parts ...[]byte) []byte {
	n := 1
	for _, p := range parts {
		n += len(p)
	}
	b := make([]byte, 0, n)
	b = append(b, typ)
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

func rejectFrame(id ID, code Code, reason string) []byte {
	return frame(msgRejected, id[:], []byte{byte(code)}, []byte(reason))
}

func errorFrame(code Code, reason string) []byte {
	return frame(msgError, []byte{byte(code)}, []byte(reason))
}
