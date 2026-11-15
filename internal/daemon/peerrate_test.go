package daemon

import (
	"fmt"
	"testing"
	"time"
)

func TestPeerRatesAreABucketPerPeer(t *testing.T) {
	oldBurst, oldRate := peerRecvBurst, peerRecvPerSecond
	peerRecvBurst, peerRecvPerSecond = 3, 1
	t.Cleanup(func() { peerRecvBurst, peerRecvPerSecond = oldBurst, oldRate })
	var r peerRates
	now := time.Unix(1_800_000_000, 0)
	for i := range 3 {
		if !r.allow("noisy", now) {
			t.Fatalf("message %d refused inside the burst", i)
		}
	}
	if r.allow("noisy", now) {
		t.Fatal("past the burst, allowed")
	}
	// Another peer has its own bucket.
	if !r.allow("quiet", now) {
		t.Fatal("another peer was refused")
	}
	// Time refills it, at the rate.
	if !r.allow("noisy", now.Add(time.Second)) || r.allow("noisy", now.Add(time.Second)) {
		t.Fatal("a second should give back one")
	}
	// Buckets that have filled again are forgotten.
	r.allow("other", now.Add(time.Hour))
	if len(r.buckets) != 1 {
		t.Fatalf("%d buckets kept, want 1", len(r.buckets))
	}
}

// A paired device past its rate has the rest of its messages refused: logged and
// counted like any refusal, and never on a session's log.
func TestAPeerOverItsRateIsRefused(t *testing.T) {
	oldBurst, oldRate := peerRecvBurst, peerRecvPerSecond
	peerRecvBurst, peerRecvPerSecond = 2, 1e-6
	t.Cleanup(func() { peerRecvBurst, peerRecvPerSecond = oldBurst, oldRate })
	p := newRefusalPair(t, "peer frontend-box * allow\n", true)
	for i := range 3 {
		p.send(t, p.backendAddr, "chat", fmt.Sprintf("message%c from the frontend", 'a'+i))
	}
	waitUntil(t, "two delivered and one refused", nativeTimeout, func() bool {
		_, in := p.back.link.Status()
		return in.Delivered == 2 && in.Refused[remoteRateLimited] == 1
	})
	p.waitLogged(t, `msg="peer message refused" why=rate_limited peer=frontend-box`)
}
