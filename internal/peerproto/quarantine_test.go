package peerproto

import (
	"errors"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// C3-18 L1: a key caught cloned is refused "until it is paired again", and pairing
// it again lets it in, in the daemon that is running as well as in the next one. The
// pair's sequence stream starts afresh at the re-pair, as SP-04 has it, so what was
// sent before it is still refused, and a clone that goes on sending is caught again.
func TestPairingAgainLiftsACloneQuarantine(t *testing.T) {
	a, b, c := pair2(t)
	fr, err := OpenFileReplay(b.home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { fr.Close() }()
	b.recv.State = fr
	b.peers = openStore(t, b.home) // the daemon's copy of the store
	b.recv.Peers = b.peers
	pinA := NewPin{Name: "priya-mac", Device: a.name, Identity: a.key.Public()}
	if _, err := b.peers.PinPaired(pinA); err != nil {
		t.Fatal(err)
	}

	// Caught: a copy of a's process, sharing its epoch, uses a seq a used.
	counter := NewMemoryCounter()
	a.sender = a.newSender(t, counter)
	twin := *a.sender
	twinCounter := NewMemoryCounter()
	twinCounter.epoch = counter.epoch
	twin.counter = twinCounter
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("one")}).Envelope); err != nil {
		t.Fatal(err)
	}
	// Sealed now and held back, as a relay could: it must never be taken.
	old := seal(t, a.sender, a.to(t, b), Message{Body: []byte("held back")}).Envelope
	refused(t, b.recv, seal(t, &twin, a.to(t, b), Message{Body: []byte("two")}).Envelope, ErrClonedIdentity)
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("three")}).Envelope, ErrClonedIdentity)

	// The person kills the copy and pairs the device again, in the CLI.
	c.add(10 * time.Minute)
	cli := openStore(t, b.home)
	cli.SetClock(c.now)
	if res, err := cli.PinPaired(pinA); err != nil || !res.Unquarantined {
		t.Fatalf("pair again: %+v, %v", res, err)
	}
	c.add(time.Second)

	// The running daemon takes the device's next run.
	a.sender = a.newSender(t, NewMemoryCounter())
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("back")}).Envelope); err != nil {
		t.Fatalf("after pairing again: %v", err)
	}
	refused(t, b.recv, old, ErrReplay)

	// So does the next daemon, and it still refuses what came before.
	fr.Close()
	if fr, err = OpenFileReplay(b.home); err != nil {
		t.Fatal(err)
	}
	b.recv.State = fr
	if _, err := b.recv.Open(seal(t, a.sender, a.to(t, b), Message{Body: []byte("after a restart")}).Envelope); err != nil {
		t.Fatalf("after a restart: %v", err)
	}
	refused(t, b.recv, old, ErrReplay)

	// A copy still sending is caught again.
	again := *a.sender
	againCounter := NewMemoryCounter()
	againCounter.epoch = a.sender.counter.Epoch()
	again.counter = againCounter
	_, err = b.recv.Open(seal(t, &again, a.to(t, b), Message{Body: []byte("copy")}).Envelope)
	if !errors.Is(err, ErrClonedIdentity) {
		t.Fatalf("a copy after pairing again: %v", err)
	}
}

// Only pairing directly lifts a quarantine: a vouch is the voucher's word, and a
// statement from the key is what a clone can make as well as its owner.
func TestAVouchDoesntLiftACloneQuarantine(t *testing.T) {
	a, b, _ := pair2(t)
	fr, err := OpenFileReplay(b.home)
	if err != nil {
		t.Fatal(err)
	}
	defer fr.Close()
	b.recv.State = fr
	b.peers = openStore(t, b.home)
	b.recv.Peers = b.peers
	if err := fr.dir.WriteFile(clonedName(identity.IdentityHash(a.key.Public())), []byte(t0.Format(time.RFC3339)+"\n")); err != nil {
		t.Fatal(err)
	}
	voucher := mustKey(t)
	if _, err := b.peers.PinPaired(NewPin{Name: "priya-mac", Device: a.name, Identity: a.key.Public(),
		VouchedBy: "laptop", VouchedByKey: fpOf(voucher)}); err != nil {
		t.Fatal(err)
	}
	refused(t, b.recv, seal(t, a.sender, a.to(t, b), Message{Body: []byte("x")}).Envelope, ErrClonedIdentity)
}
