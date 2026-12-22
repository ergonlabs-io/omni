package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/peerproto"
)

const module = "github.com/ergonlabs-io/omni"

// TestRelayLinksNoAgentCode walks everything the omni-relay binary links and fails
// on any agent, PTY, proxy, daemon or tool code. The relay runs on a server that
// holds other people's ciphertext; nothing that can run commands belongs in it.
// Of omni's own packages it may link only the relay, identity and protocol ones.
func TestRelayLinksNoAgentCode(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", module+"/cmd/omni-relay").Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			t.Fatalf("go list -deps: %v\n%s", err, ee.Stderr)
		}
		t.Fatalf("go list -deps: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) < 10 {
		t.Fatalf("go list -deps listed only %d packages: %q", len(deps), deps)
	}
	forbidden := []string{
		module + "/internal/loop",
		module + "/internal/launcher",
		module + "/internal/proxy",
		module + "/internal/daemon",
		module + "/internal/tools",
		"github.com/creack/pty",
	}
	allowed := []string{
		module + "/cmd/omni-relay",
		module + "/internal/relay",
		module + "/internal/identity",
		module + "/internal/peerproto",
	}
	sawRelay := false
	for _, dep := range deps {
		for _, f := range forbidden {
			if dep == f || strings.HasPrefix(dep, f+"/") {
				t.Errorf("omni-relay links %s", dep)
			}
		}
		if !strings.HasPrefix(dep, module+"/") {
			continue
		}
		ok := false
		for _, a := range allowed {
			ok = ok || dep == a || strings.HasPrefix(dep, a+"/")
		}
		if !ok {
			t.Errorf("omni-relay links %s, which isn't the relay, identity or protocol code", dep)
		}
		sawRelay = sawRelay || dep == module+"/internal/relay"
	}
	if !sawRelay {
		t.Error("go list -deps didn't list internal/relay, so this test isn't looking at the right binary")
	}
}

func TestParseFlagsOverFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "relay.toml")
	conf := `
listen = "127.0.0.1:9000"
origin = "wss://relay.example.com"
data_dir = "/var/lib/omni-relay"
retention = "48h"
max_queue_bytes = 1048576
`
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := parse([]string{"-config", path, "-retention", "72h", "-listen", "127.0.0.1:9001"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:9001" || cfg.Retention.D() != 72*time.Hour {
		t.Errorf("flags didn't win: listen %q retention %v", cfg.Listen, cfg.Retention.D())
	}
	if cfg.Origin != "wss://relay.example.com" || cfg.DataDir != "/var/lib/omni-relay" || cfg.MaxQueueBytes != 1<<20 {
		t.Errorf("file not read: %+v", cfg)
	}
	if cfg.MaxEnvelopeBytes != peerproto.MaxEnvelope {
		t.Errorf("default lost: max envelope %d", cfg.MaxEnvelopeBytes)
	}
}

func TestParseQuotaFlags(t *testing.T) {
	cfg, _, err := parse(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.RequireAllowLists || cfg.MaxSenderBytes != 8<<20 || cfg.MaxSenderEntries != 2048 ||
		cfg.DedupWindow.D() != time.Hour || cfg.MaxMailboxesPerSource != 32 || cfg.ClientIPHeader != "" {
		t.Errorf("defaults wrong: %+v", cfg)
	}
	cfg, _, err = parse([]string{
		"-require-allow-lists=false", "-max-sender-bytes", "2097152", "-max-sender-entries", "100",
		"-dedup-window", "30m", "-max-mailboxes-per-source", "4", "-client-ip-header", "X-Forwarded-For",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RequireAllowLists || cfg.MaxSenderBytes != 2<<20 || cfg.MaxSenderEntries != 100 ||
		cfg.DedupWindow.D() != 30*time.Minute || cfg.MaxMailboxesPerSource != 4 || cfg.ClientIPHeader != "X-Forwarded-For" {
		t.Errorf("flags not applied: %+v", cfg)
	}
}

func TestParseSourceFlags(t *testing.T) {
	cfg, _, err := parse(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.TrustedProxies, ",") != "127.0.0.0/8,::1/128" || cfg.IPv6SourcePrefix != 48 ||
		cfg.MaxConnectionsPerSource != 64 || cfg.MaxSourceBytes != 64<<20 || cfg.MaxAllowListsPerSource != 64 {
		t.Errorf("defaults wrong: %+v", cfg)
	}
	cfg, _, err = parse([]string{
		"-trusted-proxies", "10.42.0.0/16, 10.43.0.7", "-ipv6-source-prefix", "56",
		"-max-connections-per-source", "5", "-max-outbound-bytes", "33554432", "-max-outbound-entries", "4096",
		"-max-source-bytes", "67108864", "-max-source-entries", "8192", "-max-allow-lists-per-source", "6",
		"-max-mailboxes-per-device", "2", "-source-rate-per-second", "50", "-source-rate-burst", "200",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.TrustedProxies, ",") != "10.42.0.0/16,10.43.0.7" || cfg.IPv6SourcePrefix != 56 ||
		cfg.MaxConnectionsPerSource != 5 || cfg.MaxOutboundBytes != 32<<20 || cfg.MaxOutboundEntries != 4096 ||
		cfg.MaxSourceBytes != 64<<20 || cfg.MaxSourceEntries != 8192 || cfg.MaxAllowListsPerSource != 6 ||
		cfg.MaxMailboxesPerDevice != 2 || cfg.SourceRatePerSecond != 50 || cfg.SourceRateBurst != 200 {
		t.Errorf("flags not applied: %+v", cfg)
	}
	// An empty list trusts no proxy.
	if cfg, _, err = parse([]string{"-trusted-proxies", ""}, io.Discard); err != nil || len(cfg.TrustedProxies) != 0 {
		t.Errorf("empty -trusted-proxies: %v, %v", cfg.TrustedProxies, err)
	}
	// A file's list replaces the default.
	path := filepath.Join(t.TempDir(), "relay.toml")
	if err := os.WriteFile(path, []byte("trusted_proxies = [\"192.0.2.0/24\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, _, err = parse([]string{"-config", path}, io.Discard); err != nil || strings.Join(cfg.TrustedProxies, ",") != "192.0.2.0/24" {
		t.Errorf("trusted_proxies from a file: %v, %v", cfg.TrustedProxies, err)
	}
}

func TestParseRefusesUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.toml")
	if err := os.WriteFile(path, []byte("retension = \"1h\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parse([]string{"-config", path}, io.Discard); err == nil || !strings.Contains(err.Error(), "retension") {
		t.Fatalf("got %v, want an unknown-key error", err)
	}
}

func TestRunRefusesPlainWSOffLoopback(t *testing.T) {
	err := run(t.Context(), []string{"-origin", "ws://relay.example.com", "-insecure-ws", "-listen", ":0", "-data-dir", t.TempDir()}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("got %v, want a refusal to serve ws:// off loopback", err)
	}
	err = run(t.Context(), []string{"-origin", "wss://relay.example.com", "-listen", "127.0.0.1:0", "-data-dir", t.TempDir()}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "tls_cert") {
		t.Fatalf("got %v, want a refusal to run without TLS", err)
	}
}
