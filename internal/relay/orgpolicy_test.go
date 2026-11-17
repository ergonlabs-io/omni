package relay

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The relay hands out whatever file its operator set, read on each ask, and nothing
// with none set. It vouches for none of it: devices check the org's signature.
func TestRelayHandsOutTheOrgPolicy(t *testing.T) {
	file := filepath.Join(t.TempDir(), "org-policy.signed")
	tr := startRelay(t, dataDir(t), func(c *Config) { c.OrgPolicy = file })
	c := tr.dial(t, newDevice(t))

	if got, err := c.OrgPolicy(ctx5(t)); err != nil || got != nil {
		t.Fatalf("with no file: %q, %v", got, err)
	}
	for _, want := range [][]byte{[]byte("omni-org-policy-1 sig\nv1"), []byte("omni-org-policy-1 sig\nv2")} {
		if err := os.WriteFile(file, want, 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := c.OrgPolicy(ctx5(t))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
	}

	none := startRelay(t, dataDir(t), nil).dial(t, newDevice(t))
	if got, err := none.OrgPolicy(ctx5(t)); err != nil || got != nil {
		t.Fatalf("a relay with no org policy: %q, %v", got, err)
	}
	// The connection is still good after.
	if err := none.Ping(ctx5(t)); err != nil {
		t.Fatal(err)
	}
}
