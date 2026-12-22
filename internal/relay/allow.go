package relay

import (
	"bytes"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Signed sender allow-lists. A device publishes, to each relay it uses, the
// devices it accepts envelopes from, and the relay queues an envelope for it only
// from a device the list names. A stranger's key can then neither fill a device's
// queue while it is away nor leave the delivery records that once locked it out.
//
// A list is signed by its device's identity key under its own context, names the
// relay it is for by origin, and is taken only from its own device, signed in. So a
// list is good at one relay, and only the device it belongs to can change it; the
// newest one it publishes replaces the last. The relay keeps it on disk:
//
//	<data>/allow/<device hex>.list   the list as the device signed it
//
// A list stays while its device signs in from time to time: one whose device has
// not signed in for the retention, and isn't signed in now, is dropped, as anything
// queued for it would have been.
//
// The wire form, all integers big-endian:
//
//	version  1  = allowVersion
//	owner    32 the device's Ed25519 identity key
//	issued   8  unix nanoseconds, when the device made the list
//	origin   2 + n  the relay's origin, as the device dials it
//	senders  2 + 16*n  device ids, ascending, none twice
//	sig      64 over allowContext and everything before it
const (
	allowContext = "omni/v1/relay-allow"
	allowVersion = 1
	allowDir     = "allow"
	allowSuffix  = ".list"
	// MaxAllowOrigin bounds the origin a list names.
	MaxAllowOrigin = 512
	allowFixed     = 1 + ed25519.PublicKeySize + 8 + 2 + 2 + ed25519.SignatureSize
)

// AllowListLen is how long a signed list naming n senders, for origin, is.
func AllowListLen(origin string, n int) int { return allowFixed + len(origin) + n*len(ID{}) }

var (
	errNotListed      = errors.New("the recipient doesn't accept envelopes from this device")
	errNoList         = errors.New("the recipient has published no allow-list at this relay")
	errTooManyLists   = errors.New("the relay holds as many allow-lists as it may")
	errListsBySource  = errors.New("the relay holds as many allow-lists from this network address as it may")
	errAllowNotOwner  = errors.New("an allow-list is published only by the device it belongs to")
	errAllowNotHere   = errors.New("the allow-list names another relay")
	errAllowTooLong   = errors.New("the allow-list names more senders than this relay takes")
	errAllowMalformed = errors.New("malformed allow-list")
)

// AllowList is a device's list of the devices it takes envelopes from, at one relay.
type AllowList struct {
	Owner   ed25519.PublicKey
	Issued  time.Time
	Origin  string
	Senders []ID
}

// body is the list's wire form up to its signature. Senders must be canonical.
func (a AllowList) body() []byte {
	b := make([]byte, 0, AllowListLen(a.Origin, len(a.Senders)))
	b = append(b, allowVersion)
	b = append(b, a.Owner...)
	b = binary.BigEndian.AppendUint64(b, uint64(a.Issued.UnixNano()))
	b = binary.BigEndian.AppendUint16(b, uint16(len(a.Origin)))
	b = append(b, a.Origin...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(a.Senders)))
	for _, id := range a.Senders {
		b = append(b, id[:]...)
	}
	return b
}

func allowSigned(body []byte) []byte {
	m := make([]byte, 0, len(allowContext)+len(body))
	m = append(m, allowContext...)
	return append(m, body...)
}

// SignAllowList signs a list of senders for the relay at origin with key, as of
// issued. Senders are sorted and made unique; the owner is key's.
func SignAllowList(key Signer, origin string, senders []ID, issued time.Time) ([]byte, error) {
	origin = strings.TrimRight(origin, "/")
	if origin == "" || len(origin) > MaxAllowOrigin {
		return nil, fmt.Errorf("allow-list origin: want 1 to %d bytes", MaxAllowOrigin)
	}
	s := slices.Clone(senders)
	slices.SortFunc(s, func(a, b ID) int { return bytes.Compare(a[:], b[:]) })
	s = slices.Compact(s)
	if len(s) > 0xffff {
		return nil, errors.New("allow-list: too many senders")
	}
	a := AllowList{Owner: key.Public(), Issued: issued, Origin: origin, Senders: s}
	body := a.body()
	return append(body, key.Sign(allowSigned(body))...), nil
}

// ParseAllowList reads a signed list and checks its signature. It refuses anything
// not in the canonical form SignAllowList makes.
func ParseAllowList(b []byte) (AllowList, error) {
	var a AllowList
	if len(b) < allowFixed || b[0] != allowVersion {
		return a, errAllowMalformed
	}
	body, sig := b[:len(b)-ed25519.SignatureSize], b[len(b)-ed25519.SignatureSize:]
	r := body[1:]
	a.Owner = ed25519.PublicKey(bytes.Clone(r[:ed25519.PublicKeySize]))
	r = r[ed25519.PublicKeySize:]
	a.Issued = time.Unix(0, int64(binary.BigEndian.Uint64(r)))
	r = r[8:]
	n := int(binary.BigEndian.Uint16(r))
	r = r[2:]
	if n == 0 || n > MaxAllowOrigin || len(r) < n+2 {
		return AllowList{}, errAllowMalformed
	}
	a.Origin = string(r[:n])
	r = r[n:]
	count := int(binary.BigEndian.Uint16(r))
	r = r[2:]
	if len(r) != count*len(ID{}) {
		return AllowList{}, errAllowMalformed
	}
	a.Senders = make([]ID, count)
	for i := range a.Senders {
		copy(a.Senders[i][:], r[i*16:])
		if i > 0 && bytes.Compare(a.Senders[i-1][:], a.Senders[i][:]) >= 0 {
			return AllowList{}, errAllowMalformed
		}
	}
	if !ed25519.Verify(a.Owner, allowSigned(body), sig) {
		return AllowList{}, errors.New("allow-list: bad signature")
	}
	return a, nil
}

// allowed is one device's list as the relay holds it.
type allowed struct {
	senders []ID // ascending
	issued  time.Time
	seen    time.Time // when the device last signed in, or was seen signed in
	src     string    // the network address it was last published from; empty once loaded from disk
}

func (a *allowed) has(id ID) bool {
	_, ok := slices.BinarySearchFunc(a.senders, id, func(x, y ID) int { return bytes.Compare(x[:], y[:]) })
	return ok
}

// allowLists are the lists the relay holds, by device.
type allowLists struct {
	dir        string
	origin     string
	max        int
	maxSenders int
	maxSource  int
	keep       time.Duration

	mu       sync.Mutex
	lists    map[ID]*allowed
	bySource map[string]int // lists by the address they were last published from
}

func openAllowLists(dataDir string, cfg Config, log *slog.Logger) (*allowLists, error) {
	dir := filepath.Join(dataDir, allowDir)
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	a := &allowLists{
		dir: dir, origin: cfg.Origin, max: cfg.MaxAllowLists, maxSenders: cfg.MaxAllowSenders,
		maxSource: cfg.MaxAllowListsPerSource,
		keep:      cfg.Retention.D(), lists: map[ID]*allowed{}, bySource: map[string]int{},
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		name := f.Name()
		path := filepath.Join(dir, name)
		if strings.HasPrefix(name, tmpPrefix) {
			os.Remove(path)
			continue
		}
		base, ok := strings.CutSuffix(name, allowSuffix)
		if !ok {
			continue
		}
		dev, err := ParseID(base)
		if err != nil {
			continue
		}
		l, info, err := readAllowFile(path)
		switch {
		case err == nil && DeviceID(l.Owner) != dev:
			err = errors.New("its owner isn't the device its name says")
		case err == nil && l.Origin != a.origin:
			err = errAllowNotHere // the relay's origin changed since
		case err == nil && len(l.Senders) > a.maxSenders:
			err = errAllowTooLong
		}
		if err != nil {
			// A list that doesn't check out is dropped: its device publishes again
			// when it signs in, and until then its queue takes nothing.
			log.Warn("allow-list dropped", "device", dev.String(), "err", err)
			os.Remove(path)
			continue
		}
		a.lists[dev] = &allowed{senders: l.Senders, issued: l.Issued, seen: info.ModTime()}
	}
	return a, nil
}

func readAllowFile(path string) (AllowList, fs.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return AllowList{}, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return AllowList{}, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(allowFixed+MaxAllowOrigin+0xffff*len(ID{})) {
		return AllowList{}, nil, errors.New("not an allow-list")
	}
	data := make([]byte, info.Size())
	if _, err := f.ReadAt(data, 0); err != nil {
		return AllowList{}, nil, err
	}
	l, err := ParseAllowList(data)
	return l, info, err
}

func (a *allowLists) path(dev ID) string { return filepath.Join(a.dir, dev.String()+allowSuffix) }

// publish takes a list from dev, signed in from src: raw as it came, l as parsed
// from it. A list counts against the address it was last published from, so a
// device that moves takes its list's place with it, and throwaway keys from one
// address can hold no more than max_allow_lists_per_source of max_allow_lists.
func (a *allowLists) publish(dev ID, src string, raw []byte, l AllowList, now time.Time) error {
	switch {
	case DeviceID(l.Owner) != dev:
		return errAllowNotOwner
	case l.Origin != a.origin:
		return errAllowNotHere
	case len(l.Senders) > a.maxSenders:
		return errAllowTooLong
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	old := a.lists[dev]
	if old == nil && len(a.lists) >= a.max {
		return errTooManyLists
	}
	// A new list, or one moving here from another address, needs room here. One
	// loaded from disk has no address yet: its device may always change it, as that
	// adds no list, and from then on it counts here.
	if (old == nil || (old.src != "" && old.src != src)) && a.bySource[src] >= a.maxSource {
		return errListsBySource
	}
	if err := writeFile(a.dir, a.path(dev), raw); err != nil {
		return err
	}
	if old != nil {
		a.uncount(old.src)
	}
	a.bySource[src]++
	a.lists[dev] = &allowed{senders: l.Senders, issued: l.Issued, seen: now, src: src}
	return nil
}

// uncount takes a list off src's count. Called with mu held.
func (a *allowLists) uncount(src string) {
	if src == "" {
		return
	}
	if a.bySource[src]--; a.bySource[src] <= 0 {
		delete(a.bySource, src)
	}
}

// check says whether to takes envelopes from from: errNotListed if its list leaves
// from out, errNoList if it has none and require says one is needed.
func (a *allowLists) check(to, from ID, require bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.lists[to]
	switch {
	case l == nil && require:
		return errNoList
	case l == nil, l.has(from):
		return nil
	}
	return errNotListed
}

// signedIn notes that dev signed in, so its list is kept.
func (a *allowLists) signedIn(dev ID, now time.Time) {
	a.mu.Lock()
	l := a.lists[dev]
	if l != nil {
		l.seen = now
	}
	a.mu.Unlock()
	if l != nil {
		_ = os.Chtimes(a.path(dev), now, now) // for a restart: the file's time is when it was last seen
	}
}

// sweep drops the lists of devices that haven't signed in for keep and aren't
// signed in now. It returns how many it dropped.
func (a *allowLists) sweep(now time.Time, connected func(ID) bool) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for dev, l := range a.lists {
		if connected(dev) {
			l.seen = now
			continue
		}
		if now.Sub(l.seen) < a.keep {
			continue
		}
		if err := os.Remove(a.path(dev)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		a.uncount(l.src)
		delete(a.lists, dev)
		n++
	}
	return n
}

// Senders returns the senders dev's list names, and whether it has one.
func (a *allowLists) Senders(dev ID) ([]ID, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.lists[dev]
	if l == nil {
		return nil, false
	}
	return slices.Clone(l.senders), true
}
