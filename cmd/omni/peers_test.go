package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// loopbackRelay runs an omni-relay on a loopback port for the test.
func loopbackRelay(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := relay.DefaultConfig()
	cfg.Listen = ln.Addr().String()
	cfg.Origin = "ws://" + ln.Addr().String()
	cfg.InsecureWS = true
	cfg.DataDir = filepath.Join(t.TempDir(), "relay")
	srv, err := relay.New(cfg, relay.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cfg.Origin
}

var safetyLine = regexp.MustCompile(`safety number: ([0-9 ]+)\n`)

// Two homes, as two machines: omni peers pair on one shows a code, omni peers pair
// CODE on the other takes it, and both pin each other with the same safety number.
func TestPeersPairOnTwoMachines(t *testing.T) {
	origin := loopbackRelay(t)
	homeA, homeB := t.TempDir(), t.TempDir()
	envA := []string{config.HomeEnvVar + "=" + homeA}
	envB := []string{config.HomeEnvVar + "=" + homeB}
	for _, x := range []struct {
		env  []string
		name string
	}{{envA, "priya-mac"}, {envB, "sam-laptop"}} {
		if _, stderr, err := omni(t, x.env, "device", x.name); err != nil {
			t.Fatalf("%v: %s", err, stderr)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a := exec.CommandContext(ctx, os.Args[0], "peers", "pair", "--relay", origin, "--for", "2d")
	a.Env = append(append(os.Environ(), leashEnv(t)), envA...)
	a.WaitDelay = 2 * time.Second
	pipe, err := a.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var errA bytes.Buffer
	a.Stderr = &errA
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(pipe)
	line, err := r.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "Pairing code: ") {
		t.Fatalf("first line %q: %v (%s)", line, err, errA.String())
	}
	code := strings.TrimSpace(strings.TrimPrefix(line, "Pairing code: "))
	var rest bytes.Buffer
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		rest.ReadFrom(r)
	}()

	outB, stderrB, err := omni(t, envB, "peers", "pair", strings.ToLower(code), "--relay", origin, "--name", "priya")
	if err != nil {
		t.Fatalf("B: %v: %s", err, stderrB)
	}
	<-copied
	if err := a.Wait(); err != nil {
		t.Fatalf("A: %v: %s", err, errA.String())
	}
	sa, sb := safetyLine.FindStringSubmatch(rest.String()), safetyLine.FindStringSubmatch(outB)
	if sa == nil || sb == nil || sa[1] != sb[1] {
		t.Fatalf("safety numbers:\nA: %s\nB: %s", rest.String(), outB)
	}
	if !strings.Contains(outB, "Paired with priya (it calls itself priya-mac)") {
		t.Errorf("B said %q", outB)
	}

	out, _, err := omni(t, envA, "peers", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var listed []struct {
		Name, Device, Fingerprint, State string
		GrantUntil                       time.Time `json:"grant_until"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatal(err)
	}
	keyB, _ := identity.LoadDeviceKey(homeB)
	if len(listed) != 1 || listed[0].Name != "sam-laptop" || listed[0].Fingerprint != keyB.Fingerprint() || listed[0].State != "live" {
		t.Fatalf("listed %+v", listed)
	}
	if d := time.Until(listed[0].GrantUntil); d < 47*time.Hour || d > 48*time.Hour {
		t.Errorf("grant runs %s, want 2d", d)
	}

	if out, stderr, err := omni(t, envA, "peers", "revoke", "sam-laptop"); err != nil || !strings.HasPrefix(out, "revoked: sam-laptop") {
		t.Fatalf("revoke: %q %v %s", out, err, stderr)
	}
	out, _, _ = omni(t, envA, "peers")
	if !strings.Contains(out, "sam-laptop") || !strings.Contains(out, "revoked") {
		t.Errorf("after revoke: %q", out)
	}
	if _, stderr, err := omni(t, envA, "peers", "revoke", "nobody"); err == nil || !strings.Contains(stderr, "no paired device") {
		t.Errorf("revoke of nobody: %v %s", err, stderr)
	}

	// A code typed a second time is burned.
	_, stderr, err := omni(t, envB, "peers", "pair", code, "--relay", origin)
	if err == nil || !strings.Contains(stderr, "burned") {
		t.Errorf("second use of the code: %v %s", err, stderr)
	}
}

func TestPeersUsage(t *testing.T) {
	env := []string{config.HomeEnvVar + "=" + t.TempDir()}
	out, _, err := omni(t, env, "peers", "--help")
	if err != nil || !strings.Contains(out, "omni peers pair") {
		t.Fatalf("help: %v %q", err, out)
	}
	out, _, err = omni(t, env, "peers")
	if err != nil || !strings.Contains(out, "No paired devices") {
		t.Fatalf("empty list: %v %q", err, out)
	}
	if _, _, err := omni(t, env, "peers", "pair", "not-a-code", "--relay", "ws://127.0.0.1:1"); exitCode(t, err) != exitUsage {
		t.Errorf("a bad code: %v", err)
	}
	if _, stderr, err := omni(t, env, "peers", "pair"); err == nil || !strings.Contains(stderr, "relay") {
		t.Errorf("pair with no relay: %v %s", err, stderr)
	}
	if _, _, err := omni(t, env, "peers", "renew", "x", "--for", "400d"); exitCode(t, err) != exitUsage {
		t.Errorf("a grant too long: %v", err)
	}
}
