package peerproto

import (
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// C3-18 L5: one paired device sending vouch after vouch keeps only so many waiting,
// and pushes out its own oldest, never another's.
func TestOnePeersVouchesDontPushOutAnothers(t *testing.T) {
	store := openStore(t, t.TempDir())
	me, honest, noisy := mustKey(t), mustKey(t), mustKey(t)
	now := time.Now()
	add := func(key *identity.Key, n int) []string {
		t.Helper()
		var ids []string
		for range n {
			subject := mustKey(t)
			v, err := NewVouch(key, me.Public(), subject.Public(), "some-device", nil, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.AddVouch(PendingVouch{ID: v.ID(), Statement: v.Marshal(), Received: now}); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, v.ID())
		}
		return ids
	}
	kept := add(honest, 3)
	flood := add(noisy, 2*maxPendingVouches)
	waiting, err := store.Vouches()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, w := range waiting {
		have[w.ID] = true
	}
	for _, id := range kept {
		if !have[id] {
			t.Errorf("the honest peer's vouch %s was pushed out", id)
		}
	}
	n := 0
	for _, id := range flood {
		if have[id] {
			n++
		}
	}
	if n > maxVouchesPerVoucher || !have[flood[len(flood)-1]] {
		t.Errorf("the noisy peer has %d waiting (cap %d), newest kept %v", n, maxVouchesPerVoucher, have[flood[len(flood)-1]])
	}
}
