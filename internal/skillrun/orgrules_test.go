package skillrun

import (
	"context"
	"errors"
	"testing"

	"github.com/ergonlabs-io/omni/internal/policy"
)

// L2: a run goes under the layers above it, read as it starts, and an enrolled device
// with no org policy it can trust starts none.
func TestARunNeedsTheRulesAboveIt(t *testing.T) {
	untrusted := errors.New("organization policy: this device is enrolled but has no organization policy yet")
	h := NewHost(HostOptions{Enabled: func() bool { return true }, Rules: func() (policy.Layers, error) { return policy.Layers{}, untrusted }})
	if _, err := h.Start(context.Background(), RunOptions{ID: "r1"}); !errors.Is(err, untrusted) {
		t.Fatalf("started with %v, want the org's error", err)
	}
}
