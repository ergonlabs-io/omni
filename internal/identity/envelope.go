package identity

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Envelope keys are what peers seal messages to. Each device has a hybrid
// MLKEM768-X25519 key (SuiteXWing) it
// replaces every week, and publishes it in a Bundle its identity key signs. Senders
// seal to the newest bundle still valid; the receiver keeps each key's private half
// until nothing sealed to it can still be in flight, and then deletes it. That
// deletion is the forward secrecy: once a key is gone, what was sealed to it can't
// be opened, even by whoever takes the device later.
const (
	// EnvelopeKeyRotation is how often a device makes a new envelope key.
	EnvelopeKeyRotation = 7 * 24 * time.Hour
	// EnvelopeKeyLifetime is how long a bundle is valid for senders: a rotation, and
	// a rotation's overlap for peers that haven't fetched the newer bundle yet.
	EnvelopeKeyLifetime = 2 * EnvelopeKeyRotation
	// Retention is how long an envelope may wait to be delivered. A sender sets an
	// envelope's expiry no later than its send time and this.
	Retention = 7 * 24 * time.Hour
	// ClockSkew is how far two devices' clocks may disagree.
	ClockSkew = 5 * time.Minute

	envelopeDirName = "envelope"
	envelopeSuffix  = ".key"
	maxEnvelopeFile = 4096
)

// ErrUnknownEnvelopeKey is an envelope key this device doesn't have: never made, or
// deleted after its grace.
var ErrUnknownEnvelopeKey = errors.New("no such envelope key")

// KeyID names an envelope key: the first 8 bytes of SHA-256("omni/v1/kid" || its
// KEM public key).
type KeyID [8]byte

func (id KeyID) String() string { return hex.EncodeToString(id[:]) }

// KeyIDFor is the id of the envelope key with this KEM public key.
func KeyIDFor(pub []byte) KeyID {
	h := sha256.New()
	h.Write([]byte("omni/v1/kid"))
	h.Write(pub)
	var id KeyID
	copy(id[:], h.Sum(nil))
	return id
}

// IdentityHash is the SHA-256 of an identity public key's 32 raw bytes: the raw form
// of its Fingerprint. Peers name each other by it on the wire.
func IdentityHash(pub ed25519.PublicKey) [32]byte { return sha256.Sum256(pub) }

// EnvelopeKey is one of this device's envelope keys: a hybrid MLKEM768-X25519 key
// for SuiteXWing. Like Key, printing or marshalling one gives its id and validity,
// never the private key.
type EnvelopeKey struct {
	id        KeyID
	suite     Suite
	priv      hpke.PrivateKey
	seed      []byte // the private key as the KEM serialises it
	NotBefore time.Time
	NotAfter  time.Time
}

// GenerateEnvelopeKey makes a new envelope key valid from notBefore for
// EnvelopeKeyLifetime.
func GenerateEnvelopeKey(notBefore time.Time) (*EnvelopeKey, error) {
	kem, _, _, err := SuiteXWing.HPKE()
	if err != nil {
		return nil, err
	}
	priv, err := kem.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("generate an envelope key: %w", err)
	}
	seed, err := priv.Bytes()
	if err != nil {
		return nil, fmt.Errorf("generate an envelope key: %w", err)
	}
	nb := notBefore.UTC().Truncate(time.Second)
	return &EnvelopeKey{id: KeyIDFor(priv.PublicKey().Bytes()), suite: SuiteXWing, priv: priv, seed: seed,
		NotBefore: nb, NotAfter: nb.Add(EnvelopeKeyLifetime)}, nil
}

// ID is the key's id.
func (k *EnvelopeKey) ID() KeyID { return k.id }

// Suite is the suite the key is for.
func (k *EnvelopeKey) Suite() Suite { return k.suite }

// Public is the key's KEM public half, Suite().PublicKeyLen() bytes.
func (k *EnvelopeKey) Public() []byte { return k.priv.PublicKey().Bytes() }

// HPKE is the key as an HPKE recipient key.
func (k *EnvelopeKey) HPKE() (hpke.PrivateKey, error) { return k.priv, nil }

// Keep is when the key may be deleted: once every envelope sealed to it has expired.
// A sender seals to a bundle only while it is valid and an envelope lives at most
// Retention, so the last one sealed to it expires by NotAfter + Retention; ClockSkew
// covers a sender whose clock is behind.
func (k *EnvelopeKey) Keep() time.Time { return k.NotAfter.Add(Retention + ClockSkew) }

func (k EnvelopeKey) String() string {
	return fmt.Sprintf("envelope key %s valid %s to %s", k.id, k.NotBefore.Format(time.RFC3339), k.NotAfter.Format(time.RFC3339))
}
func (k EnvelopeKey) GoString() string             { return k.String() }
func (k EnvelopeKey) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, k.String()) }
func (k EnvelopeKey) MarshalJSON() ([]byte, error) { return json.Marshal(k.id.String()) }
func (k EnvelopeKey) MarshalText() ([]byte, error) { return []byte(k.id.String()), nil }

// SecretForms are the ways the private key could be spelled in text, for a redactor.
func (k EnvelopeKey) SecretForms() []string {
	b := k.seed
	return []string{
		base64.StdEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b),
		hex.EncodeToString(b),
	}
}

// envelopeFile is an envelope key on disk. What a broken one holds stays out of
// every error.
type envelopeFile struct {
	KeyID      string `json:"key_id"`
	Suite      uint16 `json:"suite"`
	NotBefore  int64  `json:"not_before"`
	NotAfter   int64  `json:"not_after"`
	PrivateKey string `json:"private_key"`
}

func encodeEnvelopeKey(k *EnvelopeKey) ([]byte, error) {
	return json.Marshal(envelopeFile{
		KeyID: k.id.String(), Suite: uint16(k.suite), NotBefore: k.NotBefore.Unix(), NotAfter: k.NotAfter.Unix(),
		PrivateKey: base64.StdEncoding.EncodeToString(k.seed),
	})
}

func decodeEnvelopeKey(name string, data []byte) (*EnvelopeKey, error) {
	bad := fmt.Errorf("%s doesn't hold an envelope key omni can read", name)
	var f envelopeFile
	if json.Unmarshal(data, &f) != nil {
		return nil, bad
	}
	kem, _, _, err := Suite(f.Suite).HPKE()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	seed, err := base64.StdEncoding.DecodeString(f.PrivateKey)
	if err != nil {
		return nil, bad
	}
	priv, err := kem.NewPrivateKey(seed)
	if err != nil {
		return nil, bad
	}
	k := &EnvelopeKey{id: KeyIDFor(priv.PublicKey().Bytes()), suite: Suite(f.Suite), priv: priv, seed: seed,
		NotBefore: time.Unix(f.NotBefore, 0).UTC(), NotAfter: time.Unix(f.NotAfter, 0).UTC()}
	if k.id.String() != f.KeyID || name != f.KeyID+envelopeSuffix || !k.NotBefore.Before(k.NotAfter) {
		return nil, bad
	}
	return k, nil
}

// Envelopes keeps this device's envelope keys, a file each, in the identity
// directory's envelope directory.
//
// Lookup keeps the keys it has read in memory, since a receiver looks one up for every
// envelope; Prune drops them from memory as it deletes them. One process keeps the
// store: a key another process deleted stays in this one's memory until it exits.
type Envelopes struct {
	dir   PrivateDir
	mu    sync.Mutex
	cache map[KeyID]*EnvelopeKey
}

// OpenEnvelopes opens the envelope key store under home.
func OpenEnvelopes(home string) (*Envelopes, error) {
	d, err := OpenPrivateDir(home, envelopeDirName)
	if err != nil {
		return nil, err
	}
	return &Envelopes{dir: d, cache: map[KeyID]*EnvelopeKey{}}, nil
}

// All returns every envelope key kept, newest first.
func (e *Envelopes) All() ([]*EnvelopeKey, error) {
	names, err := e.dir.List()
	if err != nil {
		return nil, err
	}
	var out []*EnvelopeKey
	for _, name := range names {
		if !strings.HasSuffix(name, envelopeSuffix) {
			continue
		}
		data, err := e.dir.ReadFile(name, maxEnvelopeFile)
		if err != nil {
			return nil, err
		}
		k, err := decodeEnvelopeKey(name, data)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b *EnvelopeKey) int {
		if c := b.NotBefore.Compare(a.NotBefore); c != 0 {
			return c
		}
		return bytes.Compare(b.id[:], a.id[:])
	})
	return out, nil
}

// Lookup returns the key with this id, or ErrUnknownEnvelopeKey. A key kept in
// memory is returned only while its file is still there, so a key another process,
// or another Envelopes on the same store, pruned can't open anything after.
func (e *Envelopes) Lookup(id KeyID) (*EnvelopeKey, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	name := id.String() + envelopeSuffix
	if k := e.cache[id]; k != nil {
		info, err := os.Lstat(filepath.Join(e.dir.Path(), name))
		if err == nil && info.Mode().IsRegular() {
			return k, nil
		}
		delete(e.cache, id)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrUnknownEnvelopeKey
		}
		if err != nil {
			return nil, err
		}
	}
	data, err := e.dir.ReadFile(name, maxEnvelopeFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrUnknownEnvelopeKey
	}
	if err != nil {
		return nil, err
	}
	k, err := decodeEnvelopeKey(name, data)
	if err == nil {
		e.cache[id] = k
	}
	return k, err
}

// Current returns the key senders should seal to now, and makes a new one when there
// is none or the newest is a rotation old. Older keys stay until Prune deletes them.
func (e *Envelopes) Current(now time.Time) (*EnvelopeKey, error) {
	var out *EnvelopeKey
	err := e.dir.Lock(func() error {
		all, err := e.All()
		if err != nil {
			return err
		}
		if len(all) > 0 && now.Before(all[0].NotBefore.Add(EnvelopeKeyRotation)) {
			out = all[0]
			return nil
		}
		out, err = e.add(now)
		return err
	})
	return out, err
}

// Rotate makes a new key now, whatever the age of the newest. A rotation of the
// identity key does this: the envelope keys sit beside the identity key, so whatever
// exposed one may have exposed them.
func (e *Envelopes) Rotate(now time.Time) (*EnvelopeKey, error) {
	var out *EnvelopeKey
	err := e.dir.Lock(func() error {
		var err error
		out, err = e.add(now)
		return err
	})
	return out, err
}

func (e *Envelopes) add(now time.Time) (*EnvelopeKey, error) {
	k, err := GenerateEnvelopeKey(now)
	if err != nil {
		return nil, err
	}
	data, err := encodeEnvelopeKey(k)
	if err != nil {
		return nil, err
	}
	if err := e.dir.CreateFile(k.id.String()+envelopeSuffix, data); err != nil {
		return nil, fmt.Errorf("store an envelope key: %w", err)
	}
	return k, nil
}

// Prune deletes every key whose Keep has passed, and returns their ids. It never
// deletes the newest key, which senders may still be sealing to if this device's
// clock or rotation stalled.
//
// Nothing deletes keys but Prune, and forward secrecy rests on the deleting: whatever
// runs the protocol (the daemon, once it is wired in) must call Prune on a schedule,
// say hourly and at start, as well as Current to rotate. A receiver already refuses a
// key past its Keep whether or not Prune has run.
func (e *Envelopes) Prune(now time.Time) ([]KeyID, error) {
	var gone []KeyID
	err := e.dir.Lock(func() error {
		all, err := e.All()
		if err != nil {
			return err
		}
		for i, k := range all {
			if i == 0 || !now.After(k.Keep()) {
				continue
			}
			// The cache entry and the file go together under the cache's lock, so a
			// Lookup either finds both or neither, and can't cache a key being deleted.
			e.mu.Lock()
			delete(e.cache, k.id)
			err := e.dir.Remove(k.id.String() + envelopeSuffix)
			e.mu.Unlock()
			if err != nil {
				return fmt.Errorf("delete envelope key %s: %w", k.id, err)
			}
			gone = append(gone, k.id)
		}
		return nil
	})
	return gone, err
}

// Bundle is an envelope key's public half as a device publishes it, signed by its
// identity key.
type Bundle struct {
	Device    DeviceID
	Suite     Suite
	KEMPub    []byte // Suite.PublicKeyLen() bytes
	KeyID     KeyID
	NotBefore time.Time
	NotAfter  time.Time
	// Ext is the signed extension: TLV records (tag 1, length 1, value). Empty for
	// a bundle without one, which is every bundle before protocol versions, and
	// what a device that speaks only protocol v1 still writes. Tags this build
	// doesn't know are kept, since the signature covers them, and ignored.
	Ext []byte
	Sig []byte // Ed25519, by the device's identity key
}

// Extension tags.
const (
	// ExtVersions lists the protocol versions the device opens, each 1 to
	// MaxProtocolVersion, strictly ascending. A bundle without it opens only v1.
	ExtVersions = 0x01
	// ExtMessageVersions lists the session-message body versions the device reads
	// (inbox.RemoteVersions), the same way. A bundle without it reads only v1. Builds
	// before it keep and ignore it, as any tag they don't know.
	ExtMessageVersions = 0x02

	// MaxProtocolVersion is the highest version a bundle can name. Versions 1 to 127
	// share v1's outer envelope header (see peerproto.MaxHeaderVersion).
	MaxProtocolVersion = 0x7f
	maxExt             = 1024
)

const (
	bundleContext = "omni/v1/bundle"
	maxDeviceID   = 255
)

// ErrBadBundle is a bundle that doesn't parse, or doesn't verify.
var ErrBadBundle = errors.New("bad key bundle")

// NewBundle signs k's public half for device with the identity key. It publishes
// no protocol versions, which means v1 only.
func NewBundle(id *Key, device DeviceID, k *EnvelopeKey) (Bundle, error) {
	return NewVersionedBundle(id, device, k, nil)
}

// NewVersionedBundle is NewBundle, publishing the protocol versions the device opens.
// Nil or just v1 writes no extension, so the bundle is exactly what a build before
// versions wrote.
func NewVersionedBundle(id *Key, device DeviceID, k *EnvelopeKey, versions []uint8) (Bundle, error) {
	return NewBundleWith(id, device, k, versions, nil)
}

// NewBundleWith is NewVersionedBundle, publishing the session-message body versions
// the device reads as well. Nil or just v1 of either writes no record for it.
func NewBundleWith(id *Key, device DeviceID, k *EnvelopeKey, versions, messages []uint8) (Bundle, error) {
	if len(device) == 0 || len(device) > maxDeviceID {
		return Bundle{}, fmt.Errorf("%w: device id of %d bytes", ErrBadBundle, len(device))
	}
	b := Bundle{Device: device, Suite: k.suite, KEMPub: k.Public(), KeyID: k.id, NotBefore: k.NotBefore, NotAfter: k.NotAfter}
	if !(len(versions) == 0 || len(versions) == 1 && versions[0] == 1) {
		if err := checkVersions(versions); err != nil {
			return Bundle{}, err
		}
		b.Ext = append([]byte{ExtVersions, byte(len(versions))}, versions...)
	}
	if !(len(messages) == 0 || len(messages) == 1 && messages[0] == 1) {
		if err := checkVersions(messages); err != nil {
			return Bundle{}, err
		}
		b.Ext = append(append(b.Ext, ExtMessageVersions, byte(len(messages))), messages...)
	}
	b.Sig = id.Sign(b.signed())
	return b, nil
}

// Versions is the protocol versions the bundle's device opens, ascending: those its
// extension lists, or just v1 when it lists none. Verify checks the list.
func (b Bundle) Versions() []uint8 {
	if v, ok := extRecord(b.Ext, ExtVersions); ok {
		return bytes.Clone(v)
	}
	return []uint8{1}
}

// MessageVersions is the session-message body versions the bundle's device reads,
// ascending: those its extension lists, or just v1 when it lists none.
func (b Bundle) MessageVersions() []uint8 {
	if v, ok := extRecord(b.Ext, ExtMessageVersions); ok {
		return bytes.Clone(v)
	}
	return []uint8{1}
}

// extRecord finds tag's value in ext; ok is false if it isn't there, or ext doesn't
// parse.
func extRecord(ext []byte, tag byte) ([]byte, bool) {
	for len(ext) >= 2 {
		t, n := ext[0], int(ext[1])
		if len(ext) < 2+n {
			return nil, false
		}
		if t == tag {
			return ext[2 : 2+n], true
		}
		ext = ext[2+n:]
	}
	return nil, false
}

// checkExt checks ext is whole TLV records, each tag once, and that a versions
// record is a good list.
func checkExt(ext []byte) error {
	if len(ext) > maxExt {
		return fmt.Errorf("%w: a %d-byte extension", ErrBadBundle, len(ext))
	}
	seen := map[byte]bool{}
	for len(ext) > 0 {
		if len(ext) < 2 || len(ext) < 2+int(ext[1]) {
			return fmt.Errorf("%w: a truncated extension", ErrBadBundle)
		}
		t, v := ext[0], ext[2:2+int(ext[1])]
		if seen[t] {
			return fmt.Errorf("%w: extension tag %#02x twice", ErrBadBundle, t)
		}
		seen[t] = true
		if t == ExtVersions || t == ExtMessageVersions {
			if err := checkVersions(v); err != nil {
				return err
			}
		}
		ext = ext[2+len(v):]
	}
	return nil
}

func checkVersions(vs []uint8) error {
	if len(vs) == 0 {
		return fmt.Errorf("%w: an empty list of protocol versions", ErrBadBundle)
	}
	for i, v := range vs {
		if v == 0 || v > MaxProtocolVersion || i > 0 && v <= vs[i-1] {
			return fmt.Errorf("%w: protocol versions %v aren't ascending, from 1 to %d", ErrBadBundle, vs, MaxProtocolVersion)
		}
	}
	return nil
}

// signed is what the signature covers: a context string, then every field. Without
// an extension it is what it was before there were extensions, so bundles signed
// then still verify.
func (b Bundle) signed() []byte {
	out := []byte(bundleContext)
	out = append(out, byte(len(b.Device)))
	out = append(out, b.Device...)
	out = binary.BigEndian.AppendUint16(out, uint16(b.Suite))
	out = append(out, b.KEMPub...)
	out = append(out, b.KeyID[:]...)
	out = binary.BigEndian.AppendUint64(out, uint64(b.NotBefore.Unix()))
	out = binary.BigEndian.AppendUint64(out, uint64(b.NotAfter.Unix()))
	if len(b.Ext) > 0 {
		out = binary.BigEndian.AppendUint16(out, uint16(len(b.Ext)))
		out = append(out, b.Ext...)
	}
	return out
}

// Marshal is the bundle's wire form: device_len (1), device_id, suite (2), kem_pub
// (its length set by the suite), key_id (8), not_before and not_after (8 each, unix
// seconds), then, only when there is an extension, ext_len (2) and ext, then sig (64).
func (b Bundle) Marshal() []byte {
	return append(b.signed()[len(bundleContext):], b.Sig...)
}

// ParseBundle reads Marshal's form, refusing a suite it doesn't know. It doesn't
// verify: Verify does, against the key pinned for the device.
func ParseBundle(data []byte) (Bundle, error) {
	var b Bundle
	if len(data) < 3 {
		return b, fmt.Errorf("%w: %d bytes", ErrBadBundle, len(data))
	}
	n := int(data[0])
	if n == 0 || len(data) < 1+n+2 {
		return b, fmt.Errorf("%w: %d bytes", ErrBadBundle, len(data))
	}
	b.Device = DeviceID(data[1 : 1+n])
	p := data[1+n:]
	b.Suite = Suite(binary.BigEndian.Uint16(p))
	pubLen, err := b.Suite.PublicKeyLen()
	if err != nil {
		return Bundle{}, fmt.Errorf("%w: %w", ErrBadBundle, err)
	}
	p = p[2:]
	fixed := pubLen + 8 + 8 + 8
	if len(p) < fixed+ed25519.SignatureSize {
		return Bundle{}, fmt.Errorf("%w: %d bytes", ErrBadBundle, len(data))
	}
	b.KEMPub = bytes.Clone(p[:pubLen])
	copy(b.KeyID[:], p[pubLen:pubLen+8])
	b.NotBefore = time.Unix(int64(binary.BigEndian.Uint64(p[pubLen+8:pubLen+16])), 0).UTC()
	b.NotAfter = time.Unix(int64(binary.BigEndian.Uint64(p[pubLen+16:fixed])), 0).UTC()
	p = p[fixed:]
	if len(p) != ed25519.SignatureSize {
		// An extension: ext_len, at least 1, then that many bytes, then the sig.
		if len(p) < 2+1+ed25519.SignatureSize {
			return Bundle{}, fmt.Errorf("%w: %d bytes", ErrBadBundle, len(data))
		}
		n := int(binary.BigEndian.Uint16(p))
		if n == 0 || len(p) != 2+n+ed25519.SignatureSize {
			return Bundle{}, fmt.Errorf("%w: %d bytes", ErrBadBundle, len(data))
		}
		b.Ext = bytes.Clone(p[2 : 2+n])
		p = p[2+n:]
	}
	b.Sig = bytes.Clone(p)
	return b, nil
}

// Verify checks the bundle was signed by identity, is for a known suite, carries a
// public key of that suite's length, names it by its id, has a validity that ends
// after it starts, and an extension that parses.
func (b Bundle) Verify(identity ed25519.PublicKey) error {
	kem, _, _, err := b.Suite.HPKE()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBadBundle, err)
	}
	pubLen, _ := b.Suite.PublicKeyLen()
	switch {
	case len(identity) != ed25519.PublicKeySize:
		return fmt.Errorf("%w: no identity key to check it with", ErrBadBundle)
	case len(b.KEMPub) != pubLen || KeyIDFor(b.KEMPub) != b.KeyID:
		return fmt.Errorf("%w: key id %s doesn't name its key", ErrBadBundle, b.KeyID)
	case !b.NotBefore.Before(b.NotAfter):
		return fmt.Errorf("%w: valid from %s to %s", ErrBadBundle, b.NotBefore, b.NotAfter)
	case !ed25519.Verify(identity, b.signed(), b.Sig):
		return fmt.Errorf("%w: the signature doesn't verify", ErrBadBundle)
	}
	if err := checkExt(b.Ext); err != nil {
		return err
	}
	if _, err := kem.NewPublicKey(b.KEMPub); err != nil {
		return fmt.Errorf("%w: %v", ErrBadBundle, err)
	}
	return nil
}

// ValidAt reports whether a sender may seal to the bundle at t. ClockSkew lets a
// sender whose clock is a little ahead start on a new bundle, never keep on an old one.
func (b Bundle) ValidAt(t time.Time) bool {
	return !t.Before(b.NotBefore.Add(-ClockSkew)) && t.Before(b.NotAfter)
}

// NewestValid returns the bundle a sender should seal to at now: of those valid then,
// the one that became valid last.
func NewestValid(bundles []Bundle, now time.Time) (Bundle, bool) {
	var best Bundle
	found := false
	for _, b := range bundles {
		if b.ValidAt(now) && (!found || b.NotBefore.After(best.NotBefore)) {
			best, found = b, true
		}
	}
	return best, found
}

// CurrentBundle is the bundle this device publishes at now: its current envelope key,
// made or rotated as needed, signed by its identity key for device.
func CurrentBundle(home string, device DeviceID, now time.Time) (Bundle, error) {
	return CurrentBundleWith(home, device, now, nil)
}

// CurrentBundleWith is CurrentBundle, publishing the session-message body versions
// the device reads (see NewBundleWith).
func CurrentBundleWith(home string, device DeviceID, now time.Time, messages []uint8) (Bundle, error) {
	id, err := LoadDeviceKey(home)
	if err != nil {
		return Bundle{}, err
	}
	envelopes, err := OpenEnvelopes(home)
	if err != nil {
		return Bundle{}, err
	}
	k, err := envelopes.Current(now)
	if err != nil {
		return Bundle{}, err
	}
	return NewBundleWith(id, device, k, nil, messages)
}
