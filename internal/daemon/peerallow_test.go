package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/relay"
)

func relayID(d *testDevice) relay.ID { return relay.DeviceID(d.key.Public()) }

// rawSend seals one message from d to them and hands it to the relay c is on.
func rawSend(t *testing.T, d *testDevice, c *relay.Client, them *testDevice) error {
	t.Helper()
	sealed, err := d.sender(t).Seal(them.recipient(), peerproto.Message{Type: "test.note", Body: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.Send(ctx, sealed.Envelope)
}

func notListed(err error) bool {
	var re *relay.RejectError
	return errors.As(err, &re) && re.Code == relay.CodeNotListed
}

// The daemon publishes the devices it is paired with to its relays, which then
// refuse anyone else, and keeps the list current as pins change.
func TestDaemonPublishesItsAllowList(t *testing.T) {
	r := runRelayWith(t, "", "", func(c *relay.Config) { c.RequireAllowLists = true })
	a, b, c := pairedDevice(t, "priya-mac"), pairedDevice(t, "sam-laptop"), pairedDevice(t, "lee-phone")
	stranger := pairedDevice(t, "eve-box")
	pairDevices(t, r.origin, a, b)
	fast := func(o *PeerLinkOptions) { o.noAllowList, o.allowEvery = false, 50*time.Millisecond }
	la := startLink(t, a, []string{r.origin}, fast)
	lb := startLink(t, b, []string{r.origin}, fast)
	waitConnected(t, la, lb)
	listed := func(of *testDevice, want ...*testDevice) func() bool {
		return func() bool {
			got, ok := r.srv.AllowList(relayID(of))
			ids := make([]relay.ID, len(want))
			for i, w := range want {
				ids[i] = relayID(w)
			}
			slices.SortFunc(ids, compareIDs)
			return ok && slices.Equal(got, ids)
		}
	}
	waitUntil(t, "sam-laptop's list naming priya-mac", 5*time.Second, listed(b, a))

	// A paired device's note goes; a stranger's is refused at the relay, and never
	// reaches the daemon.
	sendNote(t, la, a, "sam-laptop", "from-a-friend")
	waitUntil(t, "the note", 5*time.Second, func() bool { return slices.Contains(inboxBodies(t, lb), "from-a-friend") })
	if err := rawSend(t, stranger, stranger.dial(t, r.origin), b); !notListed(err) {
		t.Fatalf("a stranger: got %v, want not listed", err)
	}
	if n := dropped(lb, "unknown_sender"); n != 0 {
		t.Fatalf("the daemon saw %d envelopes from strangers", n)
	}

	// A new pairing, made by the CLI, is published without a restart.
	pairDevices(t, r.origin, b, c)
	waitUntil(t, "the new device listed", 5*time.Second, listed(b, a, c))

	// A revoke takes the device off.
	if _, _, err := cliStore(t, b).RevokeName("priya-mac", false); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the revoked device off the list", 5*time.Second, listed(b, c))
	if err := rawSend(t, a, a.dial(t, r.origin), b); !notListed(err) {
		t.Fatalf("a revoked device: got %v, want not listed", err)
	}

	// The list stays while sam-laptop is away, so its peers can still queue for it.
	if err := lb.Close(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "sam-laptop gone", 5*time.Second, func() bool { return !r.srv.Connected(relayID(b)) })
	if err := rawSend(t, c, c.dial(t, r.origin), b); err != nil {
		t.Fatalf("queueing for a device that is away: %v", err)
	}
	if n := len(waiting(r, b)); n != 1 {
		t.Fatalf("%d waiting for sam-laptop, want 1", n)
	}
}
