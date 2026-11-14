package pairing

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"filippo.io/cpace"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// The exchange, through the mailbox the code picks. A is the device that showed
// the code (Initiate), B the one it was typed into (Join).
//
//	A->B  start    1 | 0x01 | msgA (48: CPace salt || A's element)
//	B->A  reply    1 | 0x02 | msgB (32) | macB (32)
//	A->B  confirm  1 | 0x03 | macA (32) | seal_A(payload_A)
//	B->A  finish   1 | 0x04 | seal_B(payload_B)
//	A->B  done     1 | 0x05 | macDone (32)
//	any   abort    1 | 0x7f | reason (1)
//
// K is CPace's key over the code's password, with context "omni/v1/pair" and the
// mailbox id. T = msgA || msgB. Every sub-key is HKDF-SHA256(K, salt T, info
// "omni/v1/pair " + label). macX = HMAC-SHA256(k_mac_X, "omni/v1/pair-confirm" ||
// X || T). seal_X is AES-256-GCM under k_seal_X with a zero nonce (each key seals
// one message) and T as associated data.
//
// CPace gives a key, not a verdict: B can't tell a wrong code until A's mac
// arrives. A checks macB before it sends anything sealed, and B checks macA before
// it sends its payload, so a wrong code leaks nothing but one failed guess. A
// answers one reply and then the code is burned, whatever happened.
//
// A payload is: device_len u16 | device | identity_pub 32 | bind_sig 64 | n u8 |
// n successions | bundle_len u16 | bundle. bind_sig is the identity key's
// signature over "omni/v1/pair-bind" || role || T || identity_pub, which ties
// the key to this one run. The successions are the device's own rotations, oldest
// first, for a peer that pinned an older key. The bundle is its envelope key
// bundle, signed by the identity key.
//
// B pins A only once A's done arrives, and done is a mac too, so a relay can't make
// B pin a device that refused it.

const (
	version = 1

	msgStart   = 0x01
	msgReply   = 0x02
	msgConfirm = 0x03
	msgFinish  = 0x04
	msgDone    = 0x05
	msgAbort   = 0x7f

	macLen          = sha256.Size
	maxSuccessions  = 16
	maxPayloadBytes = 16 << 10
	maxDeviceLen    = 255

	idA = "omni-pair-A"
	idB = "omni-pair-B"
)

// Abort reasons.
const (
	abortWrongCode byte = 1
	abortProtocol  byte = 2
	abortRefused   byte = 3
)

var (
	// ErrWrongCode is a pairing whose two sides didn't type the same code. The code
	// is burned.
	ErrWrongCode = errors.New("the codes didn't match, so the code is burned: start again with omni peers pair")
	// ErrBurned is a code that was used already, by this device or another.
	ErrBurned = errors.New("this pairing code was already used, so it is burned: start again with omni peers pair")
	// ErrRefused is a pairing the other side refused after the codes matched.
	ErrRefused = errors.New("the other device refused the pairing; it says why")
	// ErrProtocol is a message out of order or malformed.
	ErrProtocol = errors.New("pairing failed: a message out of order or malformed")
)

// Mailbox is the two-sided channel a code picks. RelayMailbox is the real one.
type Mailbox interface {
	// Put leaves a message for the other side.
	Put(ctx context.Context, data []byte) error
	// Recv waits for the other side's next message.
	Recv(ctx context.Context) ([]byte, error)
}

// Self is what this device tells the other.
type Self struct {
	Key         *identity.Key
	Device      identity.DeviceID
	Successions []identity.Succession // this device's rotations, oldest first
	Bundle      identity.Bundle
}

// Found is the other device, as pairing found it. Its keys are checked: the
// identity key signed this run, and its bundle.
type Found struct {
	Device       identity.DeviceID
	Identity     ed25519.PublicKey
	Successions  []identity.Succession
	Bundle       identity.Bundle
	SafetyNumber string
}

// Decide is what this device does with what pairing found. Check refuses a
// device (a key change without a valid succession, a name taken) before anything
// is pinned or sent about this device; Pin pins it. An error from either refuses
// the pairing: the other side is told, and pins nothing. A runs both before it
// says done; B checks before it sends its own payload, and pins once A is done.
type Decide struct {
	Check func(Found) error
	Pin   func(Found) error
}

type keys struct {
	t                    []byte
	macA, macB           []byte
	sealA, sealB, doneKy []byte
}

func derive(k, t []byte) (keys, error) {
	out := keys{t: t}
	for _, x := range []struct {
		label string
		to    *[]byte
	}{{"mac A", &out.macA}, {"mac B", &out.macB}, {"seal A", &out.sealA}, {"seal B", &out.sealB}, {"done", &out.doneKy}} {
		b, err := hkdf.Key(sha256.New, k, t, "omni/v1/pair "+x.label, 32)
		if err != nil {
			return keys{}, err
		}
		*x.to = b
	}
	return out, nil
}

func (k keys) mac(key []byte, role string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("omni/v1/pair-confirm"))
	h.Write([]byte(role))
	h.Write(k.t)
	return h.Sum(nil)
}

func (k keys) seal(key, plain []byte) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	return g.Seal(nil, make([]byte, g.NonceSize()), plain, k.t), nil
}

func (k keys) open(key, sealed []byte) ([]byte, error) {
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	return g.Open(nil, make([]byte, g.NonceSize()), sealed, k.t)
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func contextInfo(c Code) *cpace.ContextInfo {
	mb := c.Mailbox()
	return cpace.NewContextInfo(idA, idB, append([]byte("omni/v1/pair"), mb[:]...))
}

func frame(typ byte, parts ...[]byte) []byte {
	out := []byte{version, typ}
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// recv waits for the next message, and returns its type and body. An abort comes
// back as the error it stands for.
func recv(ctx context.Context, mb Mailbox) (byte, []byte, error) {
	data, err := mb.Recv(ctx)
	if err != nil {
		return 0, nil, err
	}
	if len(data) < 2 || data[0] != version {
		return 0, nil, ErrProtocol
	}
	if data[1] == msgAbort {
		reason := byte(0)
		if len(data) > 2 {
			reason = data[2]
		}
		switch reason {
		case abortWrongCode:
			return 0, nil, ErrWrongCode
		case abortRefused:
			return 0, nil, ErrRefused
		}
		return 0, nil, fmt.Errorf("%w: the other side gave up", ErrProtocol)
	}
	return data[1], data[2:], nil
}

// abort tells the other side, best effort, and returns err.
func abort(ctx context.Context, mb Mailbox, reason byte, err error) error {
	_ = mb.Put(ctx, frame(msgAbort, []byte{reason}))
	return err
}

// Initiate runs side A: it leaves the start message, waits for one reply, and
// pairs or burns the code.
func Initiate(ctx context.Context, mb Mailbox, code Code, self Self, decide Decide) (Found, error) {
	msgA, state, err := cpace.Start(code.password, contextInfo(code))
	if err != nil {
		return Found{}, err
	}
	if err := mb.Put(ctx, frame(msgStart, msgA)); err != nil {
		return Found{}, err
	}
	typ, body, err := recv(ctx, mb)
	if err != nil {
		return Found{}, err
	}
	if typ != msgReply || len(body) != 32+macLen {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	msgB, macB := body[:32], body[32:]
	k, err := state.Finish(msgB)
	state = nil // one reply, ever
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	ks, err := derive(k, append(slices.Clone(msgA), msgB...))
	if err != nil {
		return Found{}, err
	}
	if !hmac.Equal(macB, ks.mac(ks.macB, "B")) {
		return Found{}, abort(ctx, mb, abortWrongCode, ErrWrongCode)
	}
	payload, err := makePayload(self, "A", ks.t)
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, err)
	}
	sealed, err := ks.seal(ks.sealA, payload)
	if err != nil {
		return Found{}, err
	}
	if err := mb.Put(ctx, frame(msgConfirm, ks.mac(ks.macA, "A"), sealed)); err != nil {
		return Found{}, err
	}
	typ, body, err = recv(ctx, mb)
	if err != nil {
		return Found{}, err
	}
	if typ != msgFinish {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	plain, err := ks.open(ks.sealB, body)
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	found, err := readPayload(plain, "B", ks.t, self.Key.Public())
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, err)
	}
	if err := decide.Check(found); err != nil {
		return Found{}, abort(ctx, mb, abortRefused, err)
	}
	if err := decide.Pin(found); err != nil {
		return Found{}, abort(ctx, mb, abortRefused, err)
	}
	if err := mb.Put(ctx, frame(msgDone, ks.mac(ks.doneKy, "done"))); err != nil {
		return found, fmt.Errorf("pinned %s, but couldn't tell the other device, which may not have pinned this one: %w", found.Device, err)
	}
	return found, nil
}

// Join runs side B with the code a person typed.
func Join(ctx context.Context, mb Mailbox, code Code, self Self, decide Decide) (Found, error) {
	typ, body, err := recv(ctx, mb)
	if err != nil {
		return Found{}, err
	}
	if typ != msgStart || len(body) != 48 {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	msgA := body
	msgB, k, err := cpace.Exchange(code.password, contextInfo(code), msgA)
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	ks, err := derive(k, append(slices.Clone(msgA), msgB...))
	if err != nil {
		return Found{}, err
	}
	if err := mb.Put(ctx, frame(msgReply, msgB, ks.mac(ks.macB, "B"))); err != nil {
		return Found{}, err
	}
	typ, body, err = recv(ctx, mb)
	if err != nil {
		return Found{}, err
	}
	if typ != msgConfirm || len(body) < macLen {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	if !hmac.Equal(body[:macLen], ks.mac(ks.macA, "A")) {
		return Found{}, abort(ctx, mb, abortWrongCode, ErrWrongCode)
	}
	plain, err := ks.open(ks.sealA, body[macLen:])
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, ErrProtocol)
	}
	found, err := readPayload(plain, "A", ks.t, self.Key.Public())
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, err)
	}
	// B decides before it sends its own payload, so a device it refuses learns
	// nothing about it.
	if err := decide.Check(found); err != nil {
		return Found{}, abort(ctx, mb, abortRefused, err)
	}
	payload, err := makePayload(self, "B", ks.t)
	if err != nil {
		return Found{}, abort(ctx, mb, abortProtocol, err)
	}
	sealed, err := ks.seal(ks.sealB, payload)
	if err != nil {
		return Found{}, err
	}
	if err := mb.Put(ctx, frame(msgFinish, sealed)); err != nil {
		return Found{}, err
	}
	typ, body, err = recv(ctx, mb)
	if err != nil {
		return Found{}, err
	}
	if typ != msgDone || !hmac.Equal(body, ks.mac(ks.doneKy, "done")) {
		return Found{}, ErrProtocol
	}
	if err := decide.Pin(found); err != nil {
		return Found{}, err
	}
	return found, nil
}

func makePayload(self Self, role string, t []byte) ([]byte, error) {
	pub := self.Key.Public()
	if len(self.Device) == 0 || len(self.Device) > maxDeviceLen {
		return nil, fmt.Errorf("device id %q: out of range", self.Device)
	}
	if len(self.Successions) > maxSuccessions {
		self.Successions = self.Successions[len(self.Successions)-maxSuccessions:]
	}
	out := binary.BigEndian.AppendUint16(nil, uint16(len(self.Device)))
	out = append(out, self.Device...)
	out = append(out, pub...)
	out = append(out, self.Key.Sign(bindMessage(role, t, pub))...)
	out = append(out, byte(len(self.Successions)))
	for _, s := range self.Successions {
		out = append(out, s.Marshal()...)
	}
	bundle := self.Bundle.Marshal()
	out = binary.BigEndian.AppendUint16(out, uint16(len(bundle)))
	return append(out, bundle...), nil
}

func bindMessage(role string, t []byte, pub ed25519.PublicKey) []byte {
	m := append([]byte("omni/v1/pair-bind"), role...)
	m = append(m, t...)
	return append(m, pub...)
}

func readPayload(data []byte, role string, t []byte, mine ed25519.PublicKey) (Found, error) {
	bad := func(what string) (Found, error) {
		return Found{}, fmt.Errorf("%w: the other device's %s", ErrProtocol, what)
	}
	if len(data) > maxPayloadBytes {
		return bad("message size")
	}
	r := data
	take := func(n int) ([]byte, bool) {
		if n < 0 || len(r) < n {
			return nil, false
		}
		b := r[:n]
		r = r[n:]
		return b, true
	}
	u16 := func() (int, bool) {
		b, ok := take(2)
		if !ok {
			return 0, false
		}
		return int(binary.BigEndian.Uint16(b)), true
	}
	var f Found
	n, ok := u16()
	if !ok || n == 0 || n > maxDeviceLen {
		return bad("device id")
	}
	dev, ok := take(n)
	if !ok {
		return bad("device id")
	}
	f.Device = identity.DeviceID(dev)
	pub, ok1 := take(ed25519.PublicKeySize)
	sig, ok2 := take(ed25519.SignatureSize)
	if !ok1 || !ok2 {
		return bad("keys")
	}
	f.Identity = ed25519.PublicKey(bytes.Clone(pub))
	if !ed25519.Verify(f.Identity, bindMessage(role, t, f.Identity), sig) {
		return bad("signature over this pairing")
	}
	if f.Identity.Equal(mine) {
		return bad("key, which is this device's own")
	}
	cnt, ok := take(1)
	if !ok || int(cnt[0]) > maxSuccessions {
		return bad("succession statements")
	}
	for range int(cnt[0]) {
		raw, ok := take(identity.SuccessionLen)
		if !ok {
			return bad("succession statements")
		}
		s, err := identity.ParseSuccession(raw)
		if err != nil {
			return bad("succession statements")
		}
		f.Successions = append(f.Successions, s)
	}
	n, ok = u16()
	if !ok || len(r) != n {
		return bad("envelope key bundle")
	}
	b, err := identity.ParseBundle(r)
	if err != nil || b.Verify(f.Identity) != nil || b.Device != f.Device {
		return bad("envelope key bundle")
	}
	f.Bundle = b
	f.SafetyNumber = SafetyNumber(f.Identity, mine)
	return f, nil
}

// SafetyNumber is five groups of four digits that both sides of a pair compute
// alike from the pair's two identity keys, for two people to compare out of band:
// SHA-256 of a context and the two keys, smaller first, each group a u32 mod 10000.
func SafetyNumber(a, b ed25519.PublicKey) string {
	lo, hi := a, b
	if bytes.Compare(lo, hi) > 0 {
		lo, hi = hi, lo
	}
	h := sha256.New()
	h.Write([]byte("omni/v1/safety-number"))
	h.Write(lo)
	h.Write(hi)
	sum := h.Sum(nil)
	var groups []string
	for i := range 5 {
		groups = append(groups, fmt.Sprintf("%04d", binary.BigEndian.Uint32(sum[4*i:])%10000))
	}
	return groups[0] + " " + groups[1] + " " + groups[2] + " " + groups[3] + " " + groups[4]
}
