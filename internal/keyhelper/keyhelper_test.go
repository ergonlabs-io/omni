package keyhelper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// secret is what every fake helper prints. Nothing real goes near these tests.
const secret = "fake-helper-key-0123456789"

// wait bounds what should be quick. A helper here that hangs sleeps far longer.
const wait = 10 * time.Second

type logged struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logged) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", args...)
}

func (l *logged) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// script writes a fake helper. Each run of it adds a line to the file it returns.
func script(t *testing.T, body string) (path, runs string) {
	t.Helper()
	dir := t.TempDir()
	path, runs = filepath.Join(dir, "helper"), filepath.Join(dir, "runs")
	text := "#!/bin/sh\necho run >> " + runs + "\n" + body + "\n"
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, runs
}

func runsOf(t *testing.T, file string) int {
	t.Helper()
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

func newSet(t *testing.T, o Options) (*Set, *logged) {
	t.Helper()
	l := &logged{}
	o.Logf = l.printf
	o.Timeout = max(o.Timeout, time.Second)
	s := New(o)
	t.Cleanup(s.Close)
	return s, l
}

// clock is a clock the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)} }
func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func quickly(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	t.Cleanup(cancel)
	return ctx
}

func TestAKeyIsPrintedOnceAndKept(t *testing.T) {
	path, runs := script(t, "echo "+secret)
	s, _ := newSet(t, Options{})
	h := s.For("b", []string{path})
	for range 3 {
		key, err := h.Key(quickly(t))
		if err != nil || key != secret {
			t.Fatalf("%q %v", key, err)
		}
	}
	if n := runsOf(t, runs); n != 1 {
		t.Fatalf("ran %d times", n)
	}
	if s.For("b", []string{path}) != h {
		t.Fatal("a session's next run lost the key")
	}
}

func TestEveryKeyIsSeenBeforeItIsUsed(t *testing.T) {
	path, _ := script(t, "echo "+secret)
	var seen []string
	s, _ := newSet(t, Options{Seen: func(key string) { seen = append(seen, key) }})
	if key, err := s.For("b", []string{path}).Key(quickly(t)); err != nil || key != secret {
		t.Fatalf("%q %v", key, err)
	}
	if len(seen) != 1 || seen[0] != secret {
		t.Fatalf("seen: %d keys", len(seen))
	}
}

func TestANewCommandForgetsTheKey(t *testing.T) {
	path, _ := script(t, "echo "+secret)
	other, _ := script(t, "echo another-key")
	s, _ := newSet(t, Options{})
	if _, err := s.For("b", []string{path}).Key(quickly(t)); err != nil {
		t.Fatal(err)
	}
	key, err := s.For("b", []string{other}).Key(quickly(t))
	if err != nil || key != "another-key" {
		t.Fatalf("%q %v", key, err)
	}
}

// Whatever goes wrong, a request gets no key, the reason, and nothing of the output.
func TestAFailedRunRepeatsNothingItPrinted(t *testing.T) {
	flood := "while :; do echo " + secret + "; done"
	for name, c := range map[string]struct{ body, want string }{
		"exits non-zero having printed it": {"echo " + secret + "\nexit 3", "exit status 3"},
		"prints it to stderr and fails":    {"echo " + secret + " >&2\nexit 1", "exit status 1"},
		"prints it to stderr only":         {"echo " + secret + " >&2", "printed nothing"},
		"prints nothing":                   {":", "printed nothing"},
		"prints it among other lines":      {"echo warning\necho " + secret, "other than one key"},
		"prints it with a word":            {"echo key: " + secret, "other than one key"},
		"prints a control character":       {"printf '" + secret + "\\001\\n'", "other than one key"},
		"prints too much":                  {"head -c 200000 /dev/zero | tr '\\0' x", "more than 65536 bytes"},
		"never stops printing":             {flood, "more than 65536 bytes"},
		"hangs having printed it":          {"echo " + secret + "\nsleep 300", "gave no key within"},
		"hangs printing nothing":           {"sleep 300", "gave no key within"},
		"kills itself":                     {"echo " + secret + "\nkill -9 $$", "signal: killed"},
		"leaves a child with its output":   {"echo " + secret + "\nsleep 300 &", "holds its output"},
	} {
		t.Run(name, func(t *testing.T) {
			path, _ := script(t, c.body)
			s, l := newSet(t, Options{Timeout: time.Second})
			key, err := s.For("b", []string{path, "--token=" + secret}).Key(quickly(t))
			if err == nil || key != "" {
				t.Fatalf("%q %v", key, err)
			}
			if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "backend b: api_key_helper") {
				t.Errorf("doesn't say why: %v", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the key is in the error: %v", err)
			}
			if got := l.String(); !strings.Contains(got, c.want) || strings.Contains(got, secret) {
				t.Errorf("log: %q", got)
			}
		})
	}
}

// Too much output stops it there and then, rather than when its time runs out.
func TestAFloodIsStoppedAtOnce(t *testing.T) {
	path, _ := script(t, "while :; do echo "+secret+"; done")
	s, _ := newSet(t, Options{Timeout: time.Minute})
	if _, err := s.For("b", []string{path}).Key(quickly(t)); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("%v", err)
	}
}

func TestAProgramThatCantBeTrustedDoesntRun(t *testing.T) {
	path, runs := script(t, "echo "+secret)
	writable := func(t *testing.T) string {
		if err := os.Chmod(path, 0o777); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, c := range map[string]struct {
		path func(*testing.T) string
		want string
	}{
		"missing":          {func(*testing.T) string { return "/nonexistent/helper" }, "can't be run"},
		"a directory":      {func(*testing.T) string { return t.TempDir() }, "isn't a file"},
		"others can write": {writable, "others can write"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newSet(t, Options{})
			if key, err := s.For("b", []string{c.path(t)}).Key(quickly(t)); err == nil || key != "" || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%q %v", key, err)
			}
		})
	}
	if n := runsOf(t, runs); n != 0 {
		t.Fatalf("ran %d times", n)
	}
}

// It runs in /, with nothing on stdin, and arguments that no shell has seen.
func TestWhereAHelperRuns(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	seen := filepath.Join(t.TempDir(), "seen")
	path, _ := script(t, `{ pwd; id -u; printf '%s\n' "$1"; cat | wc -c; } > `+seen+`
echo `+secret)
	touched := filepath.Join(dir, "touched")
	s, _ := newSet(t, Options{})
	if _, err := s.For("b", []string{path, "$(touch " + touched + ")"}).Key(quickly(t)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(string(b))
	if len(got) < 3 || got[0] != "/" || got[1] != strconv.Itoa(os.Getuid()) || got[len(got)-1] != "0" {
		t.Fatalf("%q", b)
	}
	if _, err := os.Stat(touched); err == nil {
		t.Fatal("a shell read the arguments")
	}
}

func TestItLeavesTheEnvironmentAlone(t *testing.T) {
	path, _ := script(t, "echo "+secret)
	s, _ := newSet(t, Options{})
	if _, err := s.For("b", []string{path}).Key(quickly(t)); err != nil {
		t.Fatal(err)
	}
	for _, kv := range os.Environ() {
		if strings.Contains(kv, secret) {
			t.Fatalf("the key is in the daemon's environment, which children inherit: %s", kv)
		}
	}
}

// A timed-out helper's children go too, wherever they got to in its process group.
func TestAStoppedHelperLeavesNothingRunning(t *testing.T) {
	pids := filepath.Join(t.TempDir(), "pid")
	path, _ := script(t, "sleep 300 &\necho $! > "+pids+"\nwait")
	s, _ := newSet(t, Options{Timeout: time.Second})
	if _, err := s.For("b", []string{path}).Key(quickly(t)); err == nil {
		t.Fatal("no error")
	}
	b, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(wait)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("%d is still running", pid)
		}
		time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}

// Past Fresh a request goes out on the key it has, and the slow run happens behind it.
func TestASlowRefreshHoldsUpNobodyWithAKey(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "second")
	path, runs := script(t, "[ -e "+flag+" ] && sleep 300\necho "+secret)
	clk := newClock()
	s, _ := newSet(t, Options{Fresh: time.Minute, Timeout: 30 * time.Second, Now: clk.now})
	h := s.For("b", []string{path})
	if _, err := h.Key(quickly(t)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	clk.advance(2 * time.Minute) // the key is past Fresh
	began := time.Now()
	for range 5 {
		if key, err := h.Key(quickly(t)); err != nil || key != secret {
			t.Fatalf("%q %v", key, err)
		}
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("took %s", took)
	}
	deadline := time.Now().Add(wait)
	for runsOf(t, runs) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("nothing asked for a new key")
		}
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	if n := runsOf(t, runs); n != 2 {
		t.Fatalf("%d runs at once", n)
	}
}

func TestANewKeyReplacesAnOldOne(t *testing.T) {
	path, _ := script(t, `echo "key-$(wc -l < "$0" | tr -d ' ')-$$"`)
	s, _ := newSet(t, Options{Fresh: time.Millisecond})
	h := s.For("b", []string{path})
	first, err := h.Key(quickly(t))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(wait)
	for {
		time.Sleep(2 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
		key, err := h.Key(quickly(t))
		if err != nil {
			t.Fatal(err)
		}
		if key != first {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the key never changed")
		}
	}
}

// A failing refresh leaves the old key in use, and says so in the log.
func TestAFailedRefreshKeepsTheKey(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "second")
	path, runs := script(t, "[ -e "+flag+" ] && exit 7\necho "+secret)
	clk := newClock()
	s, l := newSet(t, Options{Fresh: time.Minute, Hold: time.Hour, Now: clk.now})
	h := s.For("b", []string{path})
	if _, err := h.Key(quickly(t)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	clk.advance(2 * time.Minute) // the key is past Fresh
	deadline := time.Now().Add(wait)
	for !strings.Contains(l.String(), "exit status 7") {
		if time.Now().After(deadline) {
			t.Fatal("nothing logged")
		}
		if key, err := h.Key(quickly(t)); err != nil || key != secret {
			t.Fatalf("%q %v", key, err)
		}
		time.Sleep(time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	if key, err := h.Key(quickly(t)); err != nil || key != secret {
		t.Fatalf("%q %v", key, err)
	}
	if n := runsOf(t, runs); n != 2 {
		t.Fatalf("a failure didn't stand: %d runs", n)
	}
}

// With no key at all a request has to wait, but only as long as its session does, and
// nobody waiting for this backend is in the way of another.
func TestAHungHelperHoldsUpOnlyThoseWaitingForIt(t *testing.T) {
	path, runs := script(t, "sleep 300")
	good, _ := script(t, "echo "+secret)
	s, _ := newSet(t, Options{Timeout: time.Minute})
	h := s.For("hung", []string{path})

	var waiting sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 8 {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			if _, err := h.Key(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("%v", err)
			}
		}()
	}
	deadline := time.Now().Add(wait)
	for runsOf(t, runs) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("it never ran")
		}
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}

	if key, err := s.For("other", []string{good}).Key(quickly(t)); err != nil || key != secret {
		t.Fatalf("%q %v", key, err)
	}
	cancel()
	done := make(chan struct{})
	go func() { waiting.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("a session that gave up is still waiting")
	}
	if n := runsOf(t, runs); n != 1 {
		t.Fatalf("%d runs for one key", n)
	}
}

func TestSessionsShareOneRun(t *testing.T) {
	path, runs := script(t, "sleep 0.2\necho "+secret)
	s, _ := newSet(t, Options{})
	h := s.For("b", []string{path})
	var all sync.WaitGroup
	for range 16 {
		all.Add(1)
		go func() {
			defer all.Done()
			if key, err := h.Key(quickly(t)); err != nil || key != secret {
				t.Errorf("%q %v", key, err)
			}
		}()
	}
	all.Wait()
	if n := runsOf(t, runs); n != 1 {
		t.Fatalf("%d runs", n)
	}
}

func TestAFailureStands(t *testing.T) {
	path, runs := script(t, "exit 1")
	clk := newClock()
	s, _ := newSet(t, Options{Hold: 200 * time.Millisecond, Now: clk.now})
	h := s.For("b", []string{path})
	for range 5 {
		if _, err := h.Key(quickly(t)); err == nil {
			t.Fatal("no error")
		}
	}
	if n := runsOf(t, runs); n != 1 {
		t.Fatalf("%d runs", n)
	}
	clk.advance(250 * time.Millisecond) // the hold has run out
	if _, err := h.Key(quickly(t)); err == nil {
		t.Fatal("no error")
	}
	if n := runsOf(t, runs); n != 2 {
		t.Fatalf("%d runs after the hold", n)
	}
}

func TestARefusedKeyIsReplaced(t *testing.T) {
	path, _ := script(t, `echo "key-$$"`)
	s, _ := newSet(t, Options{})
	h := s.For("b", []string{path})
	first, err := h.Key(quickly(t))
	if err != nil {
		t.Fatal(err)
	}
	h.Reject(first)
	second, err := h.Key(quickly(t))
	if err != nil || second == first {
		t.Fatalf("%q %v", second, err)
	}
	h.Reject(first) // a request that went out with the old one, answered late
	if key, err := h.Key(quickly(t)); err != nil || key != second {
		t.Fatalf("a late refusal dropped the new key: %q %v", key, err)
	}
}

// A helper that only has the refused key gets one failure, and then a chance: the
// server may have been the one that was wrong.
func TestTheSameKeyAfterARefusal(t *testing.T) {
	path, _ := script(t, "echo "+secret)
	clk := newClock()
	s, _ := newSet(t, Options{Hold: 50 * time.Millisecond, Now: clk.now})
	h := s.For("b", []string{path})
	if _, err := h.Key(quickly(t)); err != nil {
		t.Fatal(err)
	}
	h.Reject(secret)
	_, err := h.Key(quickly(t))
	if err == nil || !strings.Contains(err.Error(), "just refused") || strings.Contains(err.Error(), secret) {
		t.Fatalf("%v", err)
	}
	clk.advance(60 * time.Millisecond) // the hold has run out
	if key, err := h.Key(quickly(t)); err != nil || key != secret {
		t.Fatalf("%q %v", key, err)
	}
}

func TestCloseStopsARun(t *testing.T) {
	path, runs := script(t, "sleep 300")
	s, _ := newSet(t, Options{Timeout: time.Minute})
	h := s.For("b", []string{path})
	got := make(chan error, 1)
	go func() {
		_, err := h.Key(context.Background())
		got <- err
	}()
	deadline := time.Now().Add(wait)
	for runsOf(t, runs) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("it never ran")
		}
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	s.Close()
	select {
	case err := <-got:
		if err == nil || !strings.Contains(err.Error(), "stopped with the daemon") {
			t.Fatalf("%v", err)
		}
	case <-time.After(wait):
		t.Fatal("still waiting")
	}
	if _, err := s.For("b", []string{path}).Key(quickly(t)); err == nil {
		t.Fatal("a closed Set gave a key")
	}
	if n := runsOf(t, runs); n != 1 {
		t.Fatalf("ran after Close: %d", n)
	}
}

// Asking while closing was once a deadlock in the making: run them together.
func TestCloseWhileAsking(t *testing.T) {
	path, _ := script(t, "echo "+secret)
	for range 20 {
		s := New(Options{})
		var all sync.WaitGroup
		for i := range 4 {
			all.Add(1)
			go func() {
				defer all.Done()
				s.For(strconv.Itoa(i), []string{path}).Key(context.Background())
			}()
		}
		s.Close()
		all.Wait()
	}
}

// gcloud takes a few seconds to start, and longer when it has to refresh a login. The
// run's time is generous for that, and a helper that takes a moment still gives its key.
func TestAHelperThatStartsSlowlyStillGivesItsToken(t *testing.T) {
	if Timeout < 20*time.Second {
		t.Fatalf("a run gets %s, which is not enough for gcloud auth print-access-token", Timeout)
	}
	path, _ := script(t, "sleep 2\necho "+secret)
	s, _ := newSet(t, Options{Timeout: Timeout})
	key, err := s.For("gcp", []string{path}).Key(quickly(t))
	if err != nil || key != secret {
		t.Fatalf("%q %v", key, err)
	}
}
