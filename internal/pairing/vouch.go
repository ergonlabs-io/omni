package pairing

import (
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// A vouch arrives through the daemon, which checks it and keeps it waiting in the
// peers store. Nothing is pinned until this device's person accepts it here.

// PendingVouch is a vouch waiting, as a person sees it.
type PendingVouch struct {
	ID           string
	Voucher      string // this device's name for the peer that vouched
	Device       identity.DeviceID
	Fingerprint  string
	SafetyNumber string
	Expires      time.Time
	// Problem says why it can't be accepted now, if it can't.
	Problem string
}

// ErrNoSuchVouch is an id no waiting vouch has.
var ErrNoSuchVouch = errors.New("no vouch is waiting with that id; omni peers vouches lists them")

// ListVouches is the vouches waiting, oldest first.
func ListVouches(home string, now time.Time) ([]PendingVouch, error) {
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return nil, err
	}
	key, err := identity.LoadDeviceKey(home)
	if err != nil {
		return nil, err
	}
	waiting, err := store.Vouches()
	if err != nil {
		return nil, err
	}
	var out []PendingVouch
	for _, w := range waiting {
		v, voucher, err := checkVouch(store, key, w, now)
		pv := PendingVouch{ID: w.ID, Voucher: voucher.Name}
		if v.Subject != nil {
			pv.Device, pv.Fingerprint, pv.Expires = v.Device, identity.Fingerprint(v.Subject), v.Expires
			pv.SafetyNumber = SafetyNumber(v.Subject, key.Public())
		}
		if err != nil {
			pv.Problem = err.Error()
		}
		out = append(out, pv)
	}
	return out, nil
}

// checkVouch checks a waiting vouch again: the peer that vouched must still be
// pinned, not revoked and in its grant, and the vouch signed by it, for this
// device, and in date.
func checkVouch(store *peerproto.PinnedPeers, me *identity.Key, w peerproto.PendingVouch, now time.Time) (peerproto.Vouch, peerproto.Peer, error) {
	v, err := peerproto.ParseVouch(w.Statement)
	if err != nil {
		return v, peerproto.Peer{}, err
	}
	voucher, ok, err := store.Lookup(v.Voucher)
	switch {
	case err != nil:
		return v, voucher, err
	case !ok:
		return v, voucher, errors.New("the device that vouched isn't paired any more")
	case !voucher.Live(now):
		return v, voucher, fmt.Errorf("%q, which vouched, is revoked or its grant has run out", voucher.Name)
	}
	if err := v.Verify(voucher.Identity, me.Public(), now); err != nil {
		return v, voucher, err
	}
	if have, ok, err := store.Lookup(identity.IdentityHash(v.Subject)); err != nil {
		return v, voucher, err
	} else if ok && have.Live(now) {
		return v, voucher, fmt.Errorf("%w, as %q: the vouch adds nothing; reject it", peerproto.ErrAlreadyPaired, have.Name)
	}
	// The bundle is pinned with the device, as pairing pins one, so it is held to what
	// pairing holds one to: signed by the subject's key, for the device the vouch
	// names. The voucher's signature over it says only that the voucher passed it on.
	if len(v.Bundle) > 0 {
		b, err := identity.ParseBundle(v.Bundle)
		if err == nil {
			err = b.Verify(v.Subject)
		}
		if err == nil && b.Device != v.Device {
			err = fmt.Errorf("it is for device %q, and the vouch names %q", b.Device, v.Device)
		}
		if err != nil {
			return v, voucher, fmt.Errorf("%w: the vouched-for device's envelope key bundle: %v", peerproto.ErrBadVouch, err)
		}
	}
	return v, voucher, nil
}

// AcceptVouch pins the device a waiting vouch is for, as name (required), for
// grant (zero is DefaultGrant), and drops the vouch.
func AcceptVouch(home, id, name string, grant time.Duration, now time.Time) (Result, error) {
	if name == "" {
		return Result{}, errNameRequired
	}
	if grant == 0 {
		grant = DefaultGrant
	}
	if grant < 0 || grant > MaxGrant {
		return Result{}, fmt.Errorf("a grant runs from a minute to %d days", int(MaxGrant/(24*time.Hour)))
	}
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return Result{}, err
	}
	key, err := identity.LoadDeviceKey(home)
	if err != nil {
		return Result{}, err
	}
	waiting, err := store.Vouches()
	if err != nil {
		return Result{}, err
	}
	for _, w := range waiting {
		if w.ID != id {
			continue
		}
		v, voucher, err := checkVouch(store, key, w, now)
		if err != nil {
			return Result{}, err
		}
		r, err := store.PinPaired(peerproto.NewPin{
			Name: name, Device: v.Device, Identity: v.Subject, Bundle: v.Bundle,
			GrantUntil: now.Add(grant), VouchedBy: voucher.Name,
			VouchedByKey: identity.Fingerprint(voucher.Identity),
		})
		if err != nil {
			return Result{}, err
		}
		if _, err := store.RemoveVouch(id); err != nil {
			return Result{}, err
		}
		return Result{Peer: r.Peer, SafetyNumber: SafetyNumber(v.Subject, key.Public()), Rotated: r.Rotated, Again: r.Again}, nil
	}
	return Result{}, ErrNoSuchVouch
}

// RejectVouch drops a waiting vouch.
func RejectVouch(home, id string) error {
	store, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return err
	}
	found, err := store.RemoveVouch(id)
	if err == nil && !found {
		err = ErrNoSuchVouch
	}
	return err
}
