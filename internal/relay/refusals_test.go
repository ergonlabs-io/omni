package relay

import (
	"testing"
	"time"
)

func TestRefusalsNobodyTakesAreCounted(t *testing.T) {
	tr := startRelay(t, "", func(c *Config) { c.AckRatePerSecond, c.AckBurst = 0.001, 1 })
	from, to := newDevice(t), newDevice(t)
	env, rid := seal(t, to, []byte("hi"), time.Now().Add(time.Hour))
	if err := tr.dial(t, from).Send(ctx5(t), env); err != nil {
		t.Fatal(err)
	}
	c := tr.dial(t, to)
	receive(t, c)
	if c.RefusalsLost() != 0 {
		t.Fatal("lost refusals before any")
	}
	// The first ack spends the burst; the rest are refused, more than Refusals holds.
	for range 200 {
		if err := c.Ack(rid); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "refusals to be lost", func() bool { return c.RefusalsLost() > 0 })
	if got := len(c.Refusals()); got != cap(c.refusals) {
		t.Errorf("%d refusals waiting, want a full %d", got, cap(c.refusals))
	}
}
