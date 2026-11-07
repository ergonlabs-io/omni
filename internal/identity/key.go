package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// The device key lives in a directory of its own under the omni home, so that a
// sandbox can be kept out of it by name, whatever else the home comes to hold.
const (
	keyDir        = "identity"
	keyFile       = "device.key"
	rotationsFile = "rotations"
	lockFile      = "lock"
	tmpPrefix     = "tmp-"

	keyPEMType = "PRIVATE KEY"
	// maxKeyFile bounds what is read of the key file. A PEM Ed25519 key is about
	// 120 bytes.
	maxKeyFile = 4096
	// maxRotations bounds what is read of the rotation record.
	maxRotations = 1 << 20
)

var (
	// ErrNoKey is a device that has no key yet.
	ErrNoKey = errors.New("this device has no key yet")
	// ErrKeyExists refuses to create a key over one that is already there.
	ErrKeyExists = errors.New("this device already has a key")
	// ErrUnsafeKey is a key file, or its directory, that someone other than its
	// owner could read or change, or that isn't the owner's.
	ErrUnsafeKey = errors.New("unsafe device key")
)

// KeyDir is the directory holding this device's key, under home. Sandboxes keep
// sessions out of it.
func KeyDir(home string) string { return filepath.Join(home, keyDir) }

// Key is this device's Ed25519 identity key. Its private half never leaves it:
// printing, formatting or marshalling a Key gives its fingerprint, and nothing
// returns the private key's bytes but SecretForms, which is for redactors.
type Key struct {
	priv ed25519.PrivateKey
}

// GenerateKey makes a new device key.
func GenerateKey() (*Key, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate a device key: %w", err)
	}
	return &Key{priv: priv}, nil
}

// Public is the key's public half.
func (k Key) Public() ed25519.PublicKey { return k.priv.Public().(ed25519.PublicKey) }

// Fingerprint is the public key's fingerprint. See Fingerprint.
func (k Key) Fingerprint() string { return Fingerprint(k.Public()) }

// Sign signs message with the device key.
func (k Key) Sign(message []byte) []byte { return ed25519.Sign(k.priv, message) }

// String, GoString and Format keep the private key out of anything that prints one.
func (k Key) String() string   { return "device key " + k.Fingerprint() }
func (k Key) GoString() string { return k.String() }

// Format prints the key's String for every verb, %x and %#v included.
func (k Key) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, k.String()) }

// MarshalJSON gives the fingerprint, never the key.
func (k Key) MarshalJSON() ([]byte, error) { return json.Marshal(k.Fingerprint()) }

// MarshalText gives the fingerprint, never the key.
func (k Key) MarshalText() ([]byte, error) { return []byte(k.Fingerprint()), nil }

// SecretForms are the ways the private key could be spelled in text, for a redactor
// to take out of anything a session or a recording could show. Nothing else may use
// them.
func (k Key) SecretForms() []string {
	der, err := x509.MarshalPKCS8PrivateKey(k.priv)
	if err != nil {
		return nil
	}
	seed := k.priv.Seed()
	return []string{
		base64.StdEncoding.EncodeToString(der),
		base64.StdEncoding.EncodeToString(seed),
		base64.RawURLEncoding.EncodeToString(seed),
		fmt.Sprintf("%x", []byte(seed)),
	}
}

// Fingerprint names a public key in a form a person can compare: "SHA256:" and the
// SHA-256 of the key's 32 raw bytes, in standard base64 without padding. It hashes
// the bare key, not an SSH key blob, so it doesn't equal ssh-keygen's for the same key.
func Fingerprint(pub ed25519.PublicKey) string { return fingerprintOf(sha256.Sum256(pub)) }

// fingerprintOf spells an IdentityHash the way Fingerprint does.
func fingerprintOf(sum [32]byte) string {
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// Store keeps the device key's private half. FileStore keeps it in a file of its own
// under the omni home; a keychain can stand in for it later.
type Store interface {
	// Load returns the key, or ErrNoKey.
	Load() (*Key, error)
	// Create stores a key where there was none, or returns ErrKeyExists.
	Create(*Key) error
	// Replace swaps the key there for another, whole, so that a failure leaves the
	// one that was there.
	Replace(*Key) error
}

// FileStore keeps the key in KeyDir, in a file only its owner can read.
type FileStore struct {
	Dir string
}

// swapKey moves a new key into place. A test stands in for it to fail a rotation.
var swapKey = os.Rename

func (s FileStore) path() string { return filepath.Join(s.Dir, keyFile) }

// Load reads the key, and refuses one anybody but its owner could read or change.
func (s FileStore) Load() (*Key, error) {
	if err := checkDir(s.Dir); err != nil {
		return nil, err
	}
	path := s.path()
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoKey
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: %s is a symbolic link; the device key has to be a file of its own. Remove the link, and omni makes a new key", ErrUnsafeKey, path)
		}
		return nil, fmt.Errorf("read the device key: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read the device key: %w", err)
	}
	if err := checkPrivate(path, info, false); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil {
		return nil, fmt.Errorf("read the device key: %w", err)
	}
	// What a broken key file holds stays out of the error: it may be most of a key.
	block, _ := pem.Decode(data)
	if len(data) > maxKeyFile || block == nil || block.Type != keyPEMType {
		return nil, fmt.Errorf("%s doesn't hold a device key omni can read", path)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	priv, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, fmt.Errorf("%s doesn't hold an Ed25519 device key", path)
	}
	return &Key{priv: priv}, nil
}

// Create writes the key where there was none. Of two at once, one gets there and the
// other gets ErrKeyExists.
func (s FileStore) Create(k *Key) error {
	if err := ensureDir(s.Dir); err != nil {
		return err
	}
	tmp, err := s.writeTemp(k)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, s.path()); errors.Is(err, fs.ErrExist) {
		return ErrKeyExists
	} else if err != nil {
		return fmt.Errorf("store the device key: %w", err)
	}
	return syncDir(s.Dir)
}

// Replace swaps in a new key by renaming over the old one, which is whole either way.
func (s FileStore) Replace(k *Key) error {
	if err := checkDir(s.Dir); err != nil {
		return err
	}
	tmp, err := s.writeTemp(k)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := swapKey(tmp, s.path()); err != nil {
		return fmt.Errorf("store the new device key: %w", err)
	}
	return syncDir(s.Dir)
}

// writeTemp writes k whole to a new file beside the key, and returns its path.
func (s FileStore) writeTemp(k *Key) (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k.priv)
	if err != nil {
		return "", fmt.Errorf("encode the device key: %w", err)
	}
	// CreateTemp makes the file 0600.
	f, err := os.CreateTemp(s.Dir, tmpPrefix+"*")
	if err != nil {
		return "", fmt.Errorf("store the device key: %w", err)
	}
	err = f.Chmod(0o600)
	if err == nil {
		err = pem.Encode(f, &pem.Block{Type: keyPEMType, Bytes: der})
	}
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("store the device key: %w", err)
	}
	return f.Name(), nil
}

// Rotation is a key this device used to have: its public half, kept so that what it
// signed can still be told from a stranger's, and when it was replaced and by what.
type Rotation struct {
	RetiredAt   time.Time `json:"retired_at"`
	PublicKey   string    `json:"public_key"` // standard base64 of the 32 raw bytes
	Fingerprint string    `json:"fingerprint"`
	ReplacedBy  string    `json:"replaced_by"` // the next key's fingerprint
	// Succession is the statement, signed by both keys, that the next key replaced
	// this one, in standard base64 of Succession.Marshal. Peers that pinned this key
	// re-pin to the next on it. Rotations made before statements existed have none.
	Succession string `json:"succession,omitempty"`
}

// DeviceKey returns this device's key, and makes one the first time. However many
// ask at once, they all get the same key.
func DeviceKey(home string) (*Key, error) {
	return withLock(home, func(s FileStore) (*Key, error) {
		k, err := s.Load()
		if !errors.Is(err, ErrNoKey) {
			return k, err
		}
		if k, err = GenerateKey(); err != nil {
			return nil, err
		}
		if err := s.Create(k); errors.Is(err, ErrKeyExists) {
			return s.Load()
		} else if err != nil {
			return nil, err
		}
		return k, nil
	})
}

// LoadDeviceKey returns this device's key, or ErrNoKey, and never makes one.
func LoadDeviceKey(home string) (*Key, error) {
	return FileStore{Dir: KeyDir(home)}.Load()
}

// RotateDeviceKey replaces this device's key with a new one, and keeps the old one's
// public half in the rotation record with a Succession statement both keys signed.
// It makes a new envelope key first, since the old ones sat beside the key being
// retired. The record is written next, then the key is
// swapped whole, so a failure at any point leaves a usable key: the old one, or the
// new one. A record of a rotation that never took effect names the key still in use,
// and Rotations leaves it out.
func RotateDeviceKey(home string, now time.Time) (old, replacement *Key, err error) {
	_, err = withLock(home, func(s FileStore) (*Key, error) {
		if old, err = s.Load(); err != nil {
			if errors.Is(err, ErrNoKey) {
				return nil, fmt.Errorf("%w, so there is nothing to rotate: omni whoami makes one", ErrNoKey)
			}
			return nil, err
		}
		if replacement, err = GenerateKey(); err != nil {
			return nil, err
		}
		before, err := readRotations(s.Dir)
		if err != nil {
			return nil, err
		}
		// A failure after this leaves an envelope key made early, which is harmless:
		// it is signed by whichever identity key is in place when a bundle is made.
		envelopes, err := OpenEnvelopes(home)
		if err != nil {
			return nil, err
		}
		if _, err := envelopes.Rotate(now); err != nil {
			return nil, err
		}
		succession := NewSuccession(old, replacement, now)
		after := append(effective(before, old.Fingerprint()), Rotation{
			RetiredAt:   succession.TS,
			PublicKey:   base64.StdEncoding.EncodeToString(old.Public()),
			Fingerprint: old.Fingerprint(),
			ReplacedBy:  replacement.Fingerprint(),
			Succession:  base64.StdEncoding.EncodeToString(succession.Marshal()),
		})
		if err := writeRotations(s.Dir, after); err != nil {
			return nil, err
		}
		if err := s.Replace(replacement); err != nil {
			// The old key is still the one in place. Putting the record back is
			// tidiness: Rotations would leave the new entry out anyway.
			_ = writeRotations(s.Dir, before)
			return nil, fmt.Errorf("%w; the device keeps its key %s", err, old.Fingerprint())
		}
		return replacement, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return old, replacement, nil
}

// Rotations returns the keys this device has had before its current one, oldest
// first.
func Rotations(home string) ([]Rotation, error) {
	dir := KeyDir(home)
	k, err := FileStore{Dir: dir}.Load()
	if err != nil {
		return nil, err
	}
	all, err := readRotations(dir)
	if err != nil {
		return nil, err
	}
	return effective(all, k.Fingerprint()), nil
}

// effective drops the record of any rotation that didn't take effect: one that
// retired the key still in use, and anything after it.
func effective(all []Rotation, current string) []Rotation {
	for i, r := range all {
		if r.Fingerprint == current {
			return all[:i:i]
		}
	}
	return all
}

func readRotations(dir string) ([]Rotation, error) {
	path := filepath.Join(dir, rotationsFile)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the device key's rotations: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRotations+1))
	if err != nil {
		return nil, fmt.Errorf("read the device key's rotations: %w", err)
	}
	if len(data) > maxRotations {
		return nil, fmt.Errorf("%s is over %d bytes", path, maxRotations)
	}
	var out []Rotation
	for i, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r Rotation
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		out = append(out, r)
	}
	return out, nil
}

// writeRotations replaces the record whole: a line of JSON per rotation.
func writeRotations(dir string, all []Rotation) error {
	var b strings.Builder
	for _, r := range all {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	f, err := os.CreateTemp(dir, tmpPrefix+"*")
	if err != nil {
		return fmt.Errorf("record the rotation: %w", err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(b.String())
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("record the rotation: %w", err)
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, rotationsFile)); err != nil {
		return fmt.Errorf("record the rotation: %w", err)
	}
	return syncDir(dir)
}

// withLock runs fn holding the key directory's lock, so that a first run and a
// rotation each happen once at a time. It clears what a crashed writer left.
func withLock(home string, fn func(FileStore) (*Key, error)) (*Key, error) {
	dir := KeyDir(home)
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	var k *Key
	err := lockDir(dir, func() error {
		var err error
		k, err = fn(FileStore{Dir: dir})
		return err
	})
	return k, err
}

// ensureDir makes the key directory 0700 if it isn't there, and checks it if it is.
func ensureDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("make the omni home: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("make the device key's directory: %w", err)
	}
	return checkDir(dir)
}

// checkDir refuses a key directory that isn't a directory of the owner's, closed to
// everyone else. A missing one is no key.
func checkDir(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoKey
	}
	if err != nil {
		return fmt.Errorf("check the device key's directory: %w", err)
	}
	return checkPrivate(dir, info, true)
}

// checkPrivate refuses path unless it is the owner's own, of the kind wanted, and
// closed to its group and everyone else.
func checkPrivate(path string, info fs.FileInfo, dir bool) error {
	switch {
	case dir && !info.IsDir():
		return fmt.Errorf("%w: %s isn't a directory. Move it aside, and omni makes a new key", ErrUnsafeKey, path)
	case !dir && !info.Mode().IsRegular():
		return fmt.Errorf("%w: %s isn't a regular file. Move it aside, and omni makes a new key", ErrUnsafeKey, path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%w: %s belongs to user %d, not to you (user %d). Fix it with: chown %d %s",
			ErrUnsafeKey, path, st.Uid, os.Getuid(), os.Getuid(), path)
	}
	want := fs.FileMode(0o600)
	if dir {
		want = 0o700
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%w: %s is %04o, so others on this machine could read or change this device's key. "+
			"Fix it with: chmod %04o %s; if someone could have read the key, run omni device rotate-key after",
			ErrUnsafeKey, path, perm, want, path)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}
