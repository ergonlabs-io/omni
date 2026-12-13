package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/ergonlabs-io/omni/internal/peerproto"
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
	t.Parallel()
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
	a := exec.CommandContext(ctx, os.Args[0], "peers", "pair", "--relay", origin, "--for", "2d", "--name", "sam-laptop")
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
	_, stderr, err := omni(t, envB, "peers", "pair", code, "--relay", origin, "--name", "priya")
	if err == nil || !strings.Contains(stderr, "burned") {
		t.Errorf("second use of the code: %v %s", err, stderr)
	}
}

func TestPeersUsage(t *testing.T) {
	t.Parallel()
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
	if _, stderr, err := omni(t, env, "peers", "pair", "--name", "x"); err == nil || !strings.Contains(stderr, "relay") {
		t.Errorf("pair with no relay: %v %s", err, stderr)
	}
	if _, _, err := omni(t, env, "peers", "renew", "x", "--for", "400d"); exitCode(t, err) != exitUsage {
		t.Errorf("a grant too long: %v", err)
	}
}

// pairedHomes pairs two fake homes over a loopback relay: A names B "sam-laptop",
// B names A "priya". It returns the safety number pairing printed on A's side.
func pairedHomes(t *testing.T) (homeA, homeB string, envA, envB []string, safety string) {
	t.Helper()
	origin := loopbackRelay(t)
	homeA, homeB = t.TempDir(), t.TempDir()
	envA = []string{config.HomeEnvVar + "=" + homeA}
	envB = []string{config.HomeEnvVar + "=" + homeB}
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
	a := exec.CommandContext(ctx, os.Args[0], "peers", "pair", "--relay", origin, "--name", "sam-laptop")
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
	if _, stderrB, err := omni(t, envB, "peers", "pair", code, "--relay", origin, "--name", "priya"); err != nil {
		t.Fatalf("B: %v: %s", err, stderrB)
	}
	<-copied
	if err := a.Wait(); err != nil {
		t.Fatalf("A: %v: %s", err, errA.String())
	}
	m := safetyLine.FindStringSubmatch(rest.String())
	if m == nil {
		t.Fatalf("no safety number: %s", rest.String())
	}
	return homeA, homeB, envA, envB, m[1]
}

func openPeers(t *testing.T, home string) *peerproto.PinnedPeers {
	t.Helper()
	s, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newKey(t *testing.T) *identity.Key {
	t.Helper()
	k, err := identity.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pin(t *testing.T, s *peerproto.PinnedPeers, name, device string, k *identity.Key, voucher string, voucherKey *identity.Key) {
	t.Helper()
	in := peerproto.NewPin{Name: name, Device: identity.DeviceID(device), Identity: k.Public(), GrantUntil: time.Now().Add(24 * time.Hour)}
	if voucherKey != nil {
		in.VouchedBy, in.VouchedByKey = voucher, voucherKey.Fingerprint()
	}
	if _, err := s.PinPaired(in); err != nil {
		t.Fatal(err)
	}
}

func TestPeersPauseAndResume(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	daemonView := openPeers(t, home) // opened before, as a running daemon holds it
	if isPaused(t, daemonView) {
		t.Fatal("paused at the start")
	}
	out, _, err := omni(t, env, "peers", "resume")
	if err != nil || strings.TrimSpace(out) != "not paused" {
		t.Fatalf("resume when not paused: %v %q", err, out)
	}
	out, _, err = omni(t, env, "peers", "pause")
	want := "paused: nothing from any paired device is taken from now on, a running daemon included. Messages wait at the relay. Undo with: omni peers resume"
	if err != nil || strings.TrimSpace(out) != want {
		t.Fatalf("pause: %v %q", err, out)
	}
	t.Log(out)
	if !isPaused(t, daemonView) {
		t.Error("the open handle did not see the pause")
	}
	out, _, _ = omni(t, env, "peers")
	if !strings.HasPrefix(out, "PAUSED since ") || !strings.Contains(out, "(omni peers resume)") || !strings.Contains(out, "No paired devices") {
		t.Errorf("list while paused: %q", out)
	}
	t.Log(out)
	out, _, err = omni(t, env, "peers", "pause")
	if err != nil || !strings.HasPrefix(out, "already paused since ") {
		t.Errorf("pause again: %v %q", err, out)
	}
	t.Log(out)
	if out, _, _ := omni(t, env, "peers", "--json"); strings.TrimSpace(out) != "[]" {
		t.Errorf("json while paused: %q", out)
	}
	out, _, err = omni(t, env, "peers", "resume")
	if err != nil || !strings.HasPrefix(out, "resumed: messages from paired devices are taken again (paused since ") {
		t.Fatalf("resume: %v %q", err, out)
	}
	t.Log(out)
	if isPaused(t, daemonView) {
		t.Error("the open handle still sees a pause")
	}
	if out, _, _ := omni(t, env, "peers", "resume"); strings.TrimSpace(out) != "not paused" {
		t.Errorf("resume again: %q", out)
	}
	if _, _, err := omni(t, env, "peers", "pause", "now"); exitCode(t, err) != exitUsage {
		t.Errorf("pause with an argument: %v", err)
	}
}

func isPaused(t *testing.T, s *peerproto.PinnedPeers) bool {
	t.Helper()
	_, paused, err := s.Paused()
	if err != nil {
		t.Fatal(err)
	}
	return paused
}

func TestPeersShowAfterPairing(t *testing.T) {
	t.Parallel()
	homeA, homeB, envA, envB, safety := pairedHomes(t)
	keyA, _ := identity.LoadDeviceKey(homeA)
	keyB, _ := identity.LoadDeviceKey(homeB)

	out, stderr, err := omni(t, envA, "peers", "show", "sam-laptop")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	t.Log(out)
	for _, want := range []string{"name: sam-laptop\n", "calls itself: sam-laptop", "never used to match", "fingerprint: " + keyB.Fingerprint() + "\n",
		"safety number: " + safety + "\n", "state: live until ", "paired: ", "history:\n", ": paired: "} {
		if !strings.Contains(out, want) {
			t.Errorf("show on A lacks %q:\n%s", want, out)
		}
	}
	outB, _, err := omni(t, envB, "peers", "show", "priya")
	if err != nil {
		t.Fatal(err)
	}
	if m := safetyLine.FindStringSubmatch(outB); m == nil || m[1] != safety {
		t.Errorf("B's safety number differs: %q vs %q", outB, safety)
	}
	if !strings.Contains(outB, "calls itself: priya-mac") || !strings.Contains(outB, "fingerprint: "+keyA.Fingerprint()) {
		t.Errorf("show on B: %s", outB)
	}

	// By fingerprint.
	if byFP, _, err := omni(t, envA, "peers", "show", keyB.Fingerprint()); err != nil || !strings.Contains(byFP, "name: sam-laptop\n") {
		t.Errorf("show by fingerprint: %v %q", err, byFP)
	}

	jout, _, err := omni(t, envA, "peers", "show", "sam-laptop", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var j struct {
		Name, Device, Fingerprint, State string
		SafetyNumber                     string `json:"safety_number"`
		PairedAt                         time.Time
		GrantUntil                       time.Time `json:"grant_until"`
		VouchedBy                        string    `json:"vouched_by"`
		VoucherRevoked, Paused           bool      `json:"-"`
		Events                           []struct{ Kind string }
	}
	if err := json.Unmarshal([]byte(jout), &j); err != nil {
		t.Fatalf("%v: %s", err, jout)
	}
	var raw map[string]any
	json.Unmarshal([]byte(jout), &raw)
	for _, k := range []string{"voucher_revoked", "paused", "events", "paired_at", "grant_until"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("json lacks %q: %s", k, jout)
		}
	}
	if j.Name != "sam-laptop" || j.Device != "sam-laptop" || j.Fingerprint != keyB.Fingerprint() || j.SafetyNumber != safety || j.State != "live" ||
		len(j.Events) == 0 || j.Events[0].Kind != "paired" {
		t.Errorf("json: %+v", j)
	}

	if _, stderr, err := omni(t, envA, "peers", "show", "nobody"); err == nil || !strings.Contains(stderr, "no paired device") {
		t.Errorf("show of nobody: %v %s", err, stderr)
	}

	// Rename, then the new name answers and the old one does not.
	out, _, err = omni(t, envA, "peers", "rename", "sam-laptop", "sam")
	if err != nil || !strings.HasPrefix(out, "renamed: sam-laptop -> sam ("+keyB.Fingerprint()+")") ||
		!strings.Contains(out, `Policy rules written for "sam-laptop" no longer match it; rules by key still do.`) {
		t.Fatalf("rename: %v %q", err, out)
	}
	t.Log(out)
	out, _, err = omni(t, envA, "peers", "show", "sam")
	if err != nil || !strings.Contains(out, "name: sam\n") || !strings.Contains(out, "renamed: sam-laptop -> sam") {
		t.Errorf("show after rename: %v %s", err, out)
	}
	if _, _, err := omni(t, envA, "peers", "show", "sam-laptop"); err == nil {
		t.Error("the old name still answers")
	}
	if _, _, err := omni(t, envA, "peers", "rename", "sam", "Bad Name"); exitCode(t, err) != exitUsage {
		t.Errorf("rename to a bad name: %v", err)
	}
}

func TestPeersShowWithoutThisDevicesKey(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	pin(t, openPeers(t, home), "sam", "sam-laptop", newKey(t), "", nil)
	out, stderr, err := omni(t, env, "peers", "show", "sam")
	if err != nil || !strings.Contains(out, "safety number: not shown") {
		t.Fatalf("%v %q %s", err, out, stderr)
	}
	if _, err := identity.LoadDeviceKey(home); !errors.Is(err, identity.ErrNoKey) {
		t.Errorf("show made a key: %v", err)
	}
}

func TestPeersShowHistory(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	s := openPeers(t, home)
	old, next, stranger := newKey(t), newKey(t), newKey(t)
	pin(t, s, "sam", "sam-laptop", old, "", nil)
	if err := s.Succeed(identity.NewSuccession(old, next, time.Now())); err != nil {
		t.Fatal(err)
	}
	// Another key for the device, with no statement: refused and recorded.
	_, err := s.PinPaired(peerproto.NewPin{Name: "sam", Device: "sam-laptop", Identity: stranger.Public()})
	var kc *peerproto.KeyChangeError
	if !errors.As(err, &kc) {
		t.Fatalf("want a refusal, got %v", err)
	}
	out, stderr, err := omni(t, env, "peers", "show", "sam")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	t.Log(out)
	if !strings.Contains(out, "key rotated") || !strings.Contains(out, "WARNING ") || !strings.Contains(out, stranger.Fingerprint()) {
		t.Errorf("history lacks the rotation or the refusal:\n%s", out)
	}
	out, _, _ = omni(t, env, "peers", "show", "sam")
	if !strings.Contains(out, "fingerprint: "+next.Fingerprint()) {
		t.Errorf("show is not of the current key: %s", out)
	}
	if _, _, err := omni(t, env, "peers", "pause"); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := omni(t, env, "peers", "show", "sam"); !strings.Contains(out, "Inbound traffic is paused") {
		t.Errorf("show while paused: %s", out)
	}
}

func TestPeersRevokeVoucher(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := []string{config.HomeEnvVar + "=" + home}
	s := openPeers(t, home)
	l, p := newKey(t), newKey(t)
	pin(t, s, "laptop", "dev-l", l, "", nil)
	pin(t, s, "phone", "dev-p", p, "laptop", l)

	out, _, err := omni(t, env, "peers", "show", "phone")
	if err != nil || !strings.Contains(out, "vouched for by: laptop ("+l.Fingerprint()+")\n") {
		t.Fatalf("show vouched: %v %s", err, out)
	}
	out, stderr, err := omni(t, env, "peers", "revoke", "laptop")
	if err != nil || !strings.Contains(out, "revoked: laptop") ||
		!strings.Contains(out, "It vouched for: phone. They are still trusted. Revoke them too with: omni peers revoke laptop --vouched") {
		t.Fatalf("revoke: %v %q %s", err, out, stderr)
	}
	t.Log(out)
	if ph, _, _ := s.ByName("phone"); ph.Revoked {
		t.Fatal("phone was revoked without --vouched")
	}
	out, _, _ = omni(t, env, "peers", "show", "phone")
	if !strings.Contains(out, "which was revoked") {
		t.Errorf("show of the vouched one: %s", out)
	}
	out, _, err = omni(t, env, "peers", "revoke", "laptop", "--vouched")
	if err != nil || !strings.Contains(out, "Revoked with it, because it vouched for them: phone") {
		t.Fatalf("revoke --vouched: %v %q", err, out)
	}
	t.Log(out)
	for _, n := range []string{"laptop", "phone"} {
		if x, _, _ := s.ByName(n); !x.Revoked {
			t.Errorf("%s is still live", n)
		}
	}
}

// With no --name and no terminal there is no one to name the device, so pair and
// accept refuse before they touch the network or the store.
func TestPeersNeedAName(t *testing.T) {
	t.Parallel()
	env := []string{config.HomeEnvVar + "=" + t.TempDir()}
	for _, args := range [][]string{{"peers", "pair", "--relay", "ws://127.0.0.1:1"}, {"peers", "accept", "abc"}} {
		_, stderr, err := omni(t, env, args...)
		if exitCode(t, err) != exitUsage || !strings.Contains(stderr, args[1]+" needs --name: you name your peers; what a device calls itself is never used here") {
			t.Errorf("%v: %v %s", args, err, stderr)
		}
	}
}

func TestPeersChooseName(t *testing.T) {
	saveTerm, saveIn := nameIsTerminal, nameInput
	t.Cleanup(func() { nameIsTerminal, nameInput = saveTerm, saveIn })

	nameIsTerminal = func() bool { return false }
	if _, err := chooseName("pair", ""); err == nil || !strings.Contains(err.Error(), "pair needs --name") {
		t.Errorf("no terminal: %v", err)
	}
	if got, err := chooseName("pair", "sam"); err != nil || got != "sam" {
		t.Errorf("given: %q %v", got, err)
	}
	if _, err := chooseName("pair", "Sam Laptop"); err == nil {
		t.Error("an invalid --name passed")
	}

	nameIsTerminal = func() bool { return true }
	nameInput = strings.NewReader("sam-laptop\n")
	if got, err := chooseName("accept", ""); err != nil || got != "sam-laptop" {
		t.Errorf("asked: %q %v", got, err)
	}
	nameInput = strings.NewReader("Bad Name\nsam\n")
	if got, err := chooseName("pair", ""); err != nil || got != "sam" {
		t.Errorf("re-asked once: %q %v", got, err)
	}
	nameInput = strings.NewReader("Bad Name\nstill bad\nsam\n")
	if _, err := chooseName("pair", ""); err == nil {
		t.Error("a second bad name passed")
	}
	nameInput = strings.NewReader("")
	if _, err := chooseName("pair", ""); err == nil {
		t.Error("no input passed")
	}
}
