package drift

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func observe(t *testing.T, s Store, v string, f Fingerprint) string {
	t.Helper()
	w, err := s.Observe("claude", v, f)
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func TestStoreLifecycleAndPrivacy(t *testing.T) {
	s := Store{t.TempDir()}
	a := fingerprint(t, request("Synthetic private instructions"))
	b := fingerprint(t, request("Longer synthetic private instructions and nothing real"))
	if w := observe(t, s, "1.0.0", a); w != "" {
		t.Fatal(w)
	}
	want := observe(t, s, "2.0.0", b)
	if want == "" {
		t.Fatal("no drift")
	}
	// Same version cannot overwrite its first baseline or repeat the notice.
	if w := observe(t, s, "2.0.0", a); w != "" {
		t.Fatal(w)
	}
	got, ok := s.readFingerprint("claude", "2.0.0")
	if !ok || got.System != b.System {
		t.Fatal("first baseline overwritten")
	}
	warnings, err := s.TakeWarnings("claude")
	if err != nil || len(warnings) != 1 || warnings[0] != want {
		t.Fatalf("%v %v", warnings, err)
	}
	warnings, err = s.TakeWarnings("claude")
	if err != nil || len(warnings) != 0 {
		t.Fatalf("warning repeated: %v %v", warnings, err)
	}
	// Rollbacks compare the stored versions, rather than changing their baseline.
	if w := observe(t, s, "1.0.0", b); !strings.HasPrefix(w, "claude 2.0.0 → 1.0.0:") {
		t.Fatal(w)
	}
	entries, err := os.ReadDir(s.dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		path := filepath.Join(s.dir(), e.Name())
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("permissions %s: %v %v", path, info, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"Synthetic private", "Longer synthetic", "budget_tokens", "enabled", "ephemeral", "input_schema"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("stored request content %q", secret)
			}
		}
		if strings.HasPrefix(e.Name(), ".drift-") {
			t.Fatal("temporary file leaked")
		}
	}
}
func TestStoreCorruptOrMissing(t *testing.T) {
	for _, target := range []string{"head", "old", "current"} {
		for _, damage := range []string{"missing", "truncated", "empty object", "wrong format"} {
			t.Run(target+"/"+damage, func(t *testing.T) {
				s := Store{t.TempDir()}
				a, b := fingerprint(t, request("one")), fingerprint(t, request("a much longer prefix"))
				observe(t, s, "1.0.0", a)
				path := s.headPath("claude")
				v := "2.0.0"
				switch target {
				case "old":
					path = s.fingerprintPath("claude", "1.0.0")
				case "current":
					path = s.fingerprintPath("claude", "1.0.0")
					v = "1.0.0"
				}
				if damage == "missing" {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				} else {
					body := map[string]string{"truncated": "{", "empty object": "{}", "wrong format": `{"format":999}`}[damage]
					if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if w := observe(t, s, v, b); w != "" {
					t.Fatal(w)
				}
				// Reobserving a lost baseline repairs its version file too.
				if target == "old" {
					observe(t, s, "1.0.0", a)
				}
				if _, ok := s.readFingerprint("claude", v); !ok {
					t.Fatal("fingerprint not repaired")
				}
				if _, ok := s.readHead("claude"); !ok {
					t.Fatal("head not repaired")
				}
			})
		}
	}
	// A corrupt preexisting target version must not produce a guessed comparison.
	s := Store{t.TempDir()}
	observe(t, s, "1.0", fingerprint(t, request("one")))
	os.WriteFile(s.fingerprintPath("claude", "2.0"), []byte("bad"), 0o600)
	if w := observe(t, s, "2.0", fingerprint(t, request("two longer"))); w != "" {
		t.Fatal(w)
	}
}
func TestConcurrentStores(t *testing.T) {
	home := t.TempDir()
	a, b := fingerprint(t, request("one")), fingerprint(t, request("a new longer prefix"))
	observe(t, Store{home}, "1.0", a)
	const n = 24
	start := make(chan struct{})
	results := make(chan string, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			<-start
			w, err := (Store{home}).Observe("claude", "2.0", b)
			results <- w
			errs <- err
		})
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	count := 0
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for w := range results {
		if w != "" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d live notices", count)
	}
	count = 0
	wg = sync.WaitGroup{}
	mu := sync.Mutex{}
	for range 2 {
		wg.Go(func() {
			warnings, err := (Store{home}).TakeWarnings("claude")
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			count += len(warnings)
			mu.Unlock()
		})
	}
	wg.Wait()
	if count != 1 {
		t.Fatalf("%d terminal notices", count)
	}
}
func TestStoreProcess(t *testing.T) {
	home := os.Getenv("OMNI_DRIFT_TEST_CHILD")
	if home == "" {
		return
	}
	fmt.Println("ready")
	if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
		os.Exit(2)
	}
	b := fingerprint(t, request("a new longer prefix"))
	w, err := (Store{home}).Observe("claude", "2.0", b)
	if err != nil {
		t.Fatal(err)
	}
	if w != "" {
		fmt.Println("detected")
	}
}
func TestCrossProcessStore(t *testing.T) {
	home := t.TempDir()
	observe(t, Store{home}, "1.0", fingerprint(t, request("one")))
	type child struct {
		cmd *exec.Cmd
		in  io.WriteCloser
		out *bufio.Reader
	}
	var children []child
	for range 2 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStoreProcess$")
		cmd.Env = append(os.Environ(), "OMNI_DRIFT_TEST_CHILD="+home, "HOME="+home)
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children = append(children, child{cmd, in, bufio.NewReader(out)})
	}
	for _, c := range children {
		if line, err := c.out.ReadString('\n'); line != "ready\n" || err != nil {
			t.Fatalf("%q %v", line, err)
		}
	}
	for _, c := range children {
		c.in.Write([]byte{1})
		c.in.Close()
	}
	count := 0
	for _, c := range children {
		out, err := io.ReadAll(c.out)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		count += strings.Count(string(out), "detected")
	}
	if count != 1 {
		t.Fatalf("%d processes detected the transition", count)
	}
}
func TestStoreRejectsUnsafeIdentityAndInvalidData(t *testing.T) {
	s := Store{t.TempDir()}
	f := fingerprint(t, request("synthetic"))
	for _, name := range []string{"../outside", "claude\n", "other"} {
		if w, err := s.Observe(name, "1.0", f); w != "" || err != nil {
			t.Fatalf("%q %v", w, err)
		}
	}
	for _, version := range []string{"", "unknown", "../../bad", "1.0\n"} {
		if w, err := s.Observe("claude", version, f); w != "" || err != nil {
			t.Fatalf("%q %v", w, err)
		}
	}
	f.System.Hash = "invalid"
	if w, err := s.Observe("claude", "1.0", f); w != "" || err != nil {
		t.Fatalf("%q %v", w, err)
	}
	if _, err := os.Stat(s.dir()); !os.IsNotExist(err) {
		t.Fatal("invalid data created state")
	}
}
func TestNoChangeAcrossVersion(t *testing.T) {
	s := Store{t.TempDir()}
	f := fingerprint(t, request("synthetic"))
	observe(t, s, "1.0", f)
	if w := observe(t, s, "2.0", f); w != "" {
		t.Fatal(w)
	}
	warnings, err := s.TakeWarnings("claude")
	if err != nil || len(warnings) != 0 {
		t.Fatalf("%v %v", warnings, err)
	}
	h, ok := s.readHead("claude")
	if !ok || h.Version != "2.0" {
		t.Fatal("version not advanced")
	}
}
func TestAtomicReaders(t *testing.T) {
	s := Store{t.TempDir()}
	f := fingerprint(t, request("synthetic"))
	observe(t, s, "1.0", f)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		defer close(done)
		for i := range 20 {
			version := "1.0"
			if i%2 == 0 {
				version = "2.0"
			}
			observe(t, s, version, f)
		}
	})
	for {
		b, err := os.ReadFile(s.headPath("claude"))
		if err != nil || !json.Valid(b) {
			t.Fatalf("partial head: %q %v", b, err)
		}
		select {
		case <-done:
			wg.Wait()
			return
		default:
		}
	}
}

func TestRepairedBaselineCannotRevivePendingWarning(t *testing.T) {
	for _, missing := range []bool{false, true} {
		s := Store{t.TempDir()}
		a, b := fingerprint(t, request("one")), fingerprint(t, request("a longer prefix"))
		observe(t, s, "1.0", a)
		if w := observe(t, s, "2.0", b); w == "" {
			t.Fatal("no initial warning")
		}
		path := s.fingerprintPath("claude", "2.0")
		var err error
		if missing {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, []byte("bad"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if w := observe(t, s, "2.0", b); w != "" {
			t.Fatal(w)
		}
		warnings, err := s.TakeWarnings("claude")
		if err != nil || len(warnings) != 0 {
			t.Fatalf("repaired baseline revived warning: %v %v", warnings, err)
		}
	}
}
