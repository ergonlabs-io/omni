package build

import (
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"testing"
	"time"
)

func TestCooldown(t *testing.T) {
	published := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	r := driver.Release{Version: "1.2.3", Published: published}
	if err := cooled("x", r, 7, published.Add(6*24*time.Hour)); err == nil {
		t.Error("a 6-day-old release passed a 7-day cooldown")
	}
	if err := cooled("x", r, 7, published.Add(7*24*time.Hour)); err != nil {
		t.Errorf("a 7-day-old release: %v", err)
	}
	r.SecurityFix = "GHSA-xxxx-xxxx-xxxx"
	if err := cooled("x", r, 7, published.Add(time.Hour)); err != nil {
		t.Errorf("a security fix was held back: %v", err)
	}
}
