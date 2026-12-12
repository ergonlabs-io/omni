//go:build unix

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/testenv"
)

func TestRelayConfigCannotSupplyTestCA(t *testing.T) {
	noKeys(t)
	// No test trust hook is set, even though this subprocess is a test binary.
	t.Setenv(relayCAEnv, "")
	if err := os.Unsetenv(relayCAEnv); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", filepath.Join(os.Getenv("HOME"), ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(os.Getenv("HOME"), ".claude"))
	relayServer := testenv.RelayTLS(t)
	origin, caPath := relayServer.Origin, relayServer.CAFile
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	writeConf(t, home, fmt.Sprintf("[relay]\nurls = [%q]\nca = %q\nca_file = %q\nroot_cas = %q\ntls_ca = %q\ninsecure_skip_verify = true\n", origin, caPath, caPath, caPath, caPath))
	out, stderr, err := omni(t, env, "config", "check")
	if err == nil {
		t.Fatalf("config accepted relay trust keys: %s %s", out, stderr)
	}
	for _, key := range []string{"ca", "ca_file", "root_cas", "tls_ca", "insecure_skip_verify"} {
		if !strings.Contains(out+stderr, "relay."+key) {
			t.Errorf("config check did not report relay.%s: %s %s", key, out, stderr)
		}
	}
	startServe(t, home)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("relays: %+v", relayStatus(t, env))
		}
	})
	waitUntil(t, "a TLS verification failure without the test hook", func() bool {
		r := relayStatus(t, env)
		if len(r) != 1 || r[0].URL != origin {
			t.Fatalf("configured relay did not reach the dial: %+v", r)
		}
		if r[0].State == api.RelayConnected {
			t.Fatal("config gave the daemon trust in the test CA")
		}
		return r[0].Failures > 0 && strings.Contains(r[0].Reason, "failed to verify certificate")
	})
}

func TestTestRelayCAErrorsAreFatal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := serveHome(t)
	badPEM := filepath.Join(home, "bad.pem")
	if err := os.WriteFile(badPEM, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(home, "missing.pem"), badPEM, ""} {
		_, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home, relayCAEnv + "=" + path}, "serve")
		if err == nil || !strings.Contains(stderr, "test relay CA:") {
			t.Fatalf("CA %q: %v: %s", path, err, stderr)
		}
		if daemon.Ready(home) {
			t.Fatal("started a daemon after a CA load failure")
		}
	}
}
