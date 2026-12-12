package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// The first start makes the device key, and the log names it by its fingerprint and
// holds nothing of the private key.
func TestTheFirstStartMakesTheDeviceKey(t *testing.T) {
	home := testHome(t)
	var logged lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, home, log.New(&logged, "", 0), 5*time.Millisecond, Options{}) }()
	waitFor(t, func() bool { return Ready(home) })
	key, err := identity.LoadDeviceKey(home)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "device key "+key.Fingerprint()) {
		t.Errorf("the log doesn't say which key: %s", logged.String())
	}
	for _, f := range key.SecretForms() {
		if strings.Contains(logged.String(), f) {
			t.Error("the log holds the private key")
		}
	}
	// A restart keeps it.
	if err := start(t, home)(); err != nil {
		t.Fatal(err)
	}
	if again, err := identity.LoadDeviceKey(home); err != nil || !again.Public().Equal(key.Public()) {
		t.Errorf("a restart changed the key: %v", err)
	}
}

func TestADaemonWontStartOnALooseKey(t *testing.T) {
	home := testHome(t)
	if _, err := identity.DeviceKey(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(identity.KeyDir(home), "device.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), home, quiet, 5*time.Millisecond, Options{})
	if !errors.Is(err, identity.ErrUnsafeKey) {
		t.Fatalf("got %v", err)
	}
}
