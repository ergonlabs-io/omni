package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

const (
	childEnv = "OMNI_RELAY_TEST_CHILD"
	dataEnv  = "OMNI_RELAY_TEST_DATA"
	dumpEnv  = "OMNI_RELAY_TEST_DUMP"
)

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		os.Exit(runChildRelay())
	}
	os.Exit(m.Run())
}

// runChildRelay is a relay in a process of its own, so that a dump of its memory
// holds only what the relay itself was given. It prints its origin, writes a heap
// dump each time it reads "dump", and exits when stdin closes.
func runChildRelay() int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cfg := DefaultConfig()
	cfg.Listen, cfg.Origin, cfg.InsecureWS = ln.Addr().String(), "ws://"+ln.Addr().String(), true
	cfg.DataDir = os.Getenv(dataEnv)
	cfg.RequireAllowLists = false // this is about what is on disk, not who may send
	srv, err := New(cfg, WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	fmt.Printf("origin %s\n", cfg.Origin)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if in.Text() != "dump" {
			continue
		}
		f, err := os.OpenFile(os.Getenv(dumpEnv), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		debug.WriteHeapDump(f.Fd())
		f.Close()
		fmt.Println("dumped")
	}
	cancel()
	if err := <-done; err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// TestRelayNeverSeesPlaintext sends a sealed envelope with a marker in its
// plaintext through a relay in another process, and looks for the marker in that
// process's memory, its store and its log. As a check that the search would find
// something there, it also leaves a canary in a pairing mailbox, which the relay
// holds in memory as it came; the canary must be found in the dump.
func TestRelayNeverSeesPlaintext(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a relay process")
	}
	tmp := t.TempDir()
	data := filepath.Join(tmp, "data")
	dump := filepath.Join(tmp, "heap.dump")
	logPath := filepath.Join(tmp, "relay.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), childEnv+"=1", dataEnv+"="+data, dumpEnv+"="+dump)
	cmd.Stderr = logFile
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		cmd.Wait()
	})
	lines := bufio.NewScanner(stdout)
	readLine := func() string {
		t.Helper()
		got := make(chan string, 1)
		go func() {
			if lines.Scan() {
				got <- lines.Text()
			} else {
				got <- ""
			}
		}()
		select {
		case l := <-got:
			if l == "" {
				logs, _ := os.ReadFile(logPath)
				t.Fatalf("relay process ended:\n%s", logs)
			}
			return l
		case <-time.After(30 * time.Second):
			t.Fatal("relay process said nothing")
		}
		return ""
	}
	origin, ok := strings.CutPrefix(readLine(), "origin ")
	if !ok {
		t.Fatal("relay process didn't print its origin")
	}

	marker := "PLAINTEXT-MARKER-" + rand.Text()
	canary := "MAILBOX-CANARY-" + rand.Text()
	alice, bob := newDevice(t), newDevice(t)
	dial := func(d *device) *Client {
		c, err := Dial(ctx5(t), origin, d, DialOptions{AllowInsecure: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a := dial(alice)

	plaintext := []byte("a message for bob: " + marker + " (end)")
	queued, queuedRID := seal(t, bob, plaintext, time.Now().Add(time.Hour))
	delivered, deliveredRID := seal(t, bob, plaintext, time.Now().Add(time.Hour))
	for _, env := range [][]byte{queued, delivered} {
		if err := a.Send(ctx5(t), env); err != nil {
			t.Fatal(err)
		}
	}
	var box ID
	rand.Read(box[:])
	if _, err := a.MailboxPut(ctx5(t), box, []byte(canary)); err != nil {
		t.Fatal(err)
	}

	// Bob gets both, opens them, and acks one; the other stays in the store.
	b := dial(bob)
	for range 2 {
		env := receive(t, b)
		if pt := open(t, bob, env); !bytes.Contains(pt, []byte(marker)) {
			t.Fatal("the envelope didn't carry the marker, so the test proves nothing")
		}
	}
	if err := b.Ack(deliveredRID); err != nil {
		t.Fatal(err)
	}
	if err := b.Ping(ctx5(t)); err != nil {
		t.Fatal(err)
	}

	if _, err := fmt.Fprintln(stdin, "dump"); err != nil {
		t.Fatal(err)
	}
	if l := readLine(); l != "dumped" {
		t.Fatalf("relay process said %q", l)
	}

	forms := func(s []byte) [][]byte {
		return [][]byte{s, []byte(hex.EncodeToString(s)), []byte(base64.StdEncoding.EncodeToString(s)), []byte(base64.RawURLEncoding.EncodeToString(s))}
	}
	containsAny := func(hay []byte, needles [][]byte) bool {
		for _, n := range needles {
			if bytes.Contains(hay, n) {
				return true
			}
		}
		return false
	}

	heap, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(heap, []byte(canary)) {
		t.Fatalf("the heap dump (%d bytes) doesn't hold the mailbox canary, so it can't show the marker's absence", len(heap))
	}
	if containsAny(heap, forms([]byte(marker))) {
		t.Error("the relay's memory holds the plaintext marker")
	}

	var stored []byte
	err = filepath.WalkDir(data, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		stored = append(stored, b...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	qh, _ := ParseHeader(queued)
	if !bytes.Contains(stored, queued[qh.Len():]) {
		t.Fatal("the store doesn't hold the queued envelope's ciphertext, so it isn't the store being searched")
	}
	if containsAny(stored, forms([]byte(marker))) {
		t.Error("the relay's store holds the plaintext marker")
	}

	stdin.Close()
	cmd.Wait()
	logs, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(logs, []byte(queuedRID.String())) {
		t.Fatalf("the log doesn't name the envelope, so it isn't the relay's log:\n%s", logs)
	}
	if containsAny(logs, forms([]byte(marker))) {
		t.Error("the relay's log holds the plaintext marker")
	}
	for _, env := range [][]byte{queued, delivered} {
		h, _ := ParseHeader(env)
		ct := env[h.Len() : h.Len()+MinCiphertext]
		if containsAny(logs, forms(ct)) || containsAny(logs, forms(h.Enc[:32])) || containsAny(logs, forms(h.Enc[len(h.Enc)-32:])) {
			t.Error("the relay's log holds ciphertext")
		}
	}
	if bytes.Contains(logs, []byte(canary)) {
		t.Error("the relay's log holds a mailbox message")
	}
}
