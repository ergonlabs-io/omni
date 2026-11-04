//go:build unix

package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/record"
)

// A recording store that stops answering must not hold up the request it is
// recording. The store here is a FIFO nobody reads, so the recorder's first
// touch of it waits for good. (That the exchange is recorded once a store
// recovers is TestStalledStoreRecordsLater in package record.)
func TestStalledRecordingStoreDoesNotStallTheRequest(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ok":true}`) }))
	defer up.Close()

	rec, err := record.New(t.TempDir(), "claude", "t")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rec.Dir(), "requests"), 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(rec.Dir(), "requests", "other.delta")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	// The recorder is left stalled, as the disk would be: a writer that opens
	// and goes lets the blocked open finish, which is all this needs at the end.
	t.Cleanup(func() {
		if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			f.Close()
		}
	})
	s := hardenedProxy(t, up.URL, rec, nil)

	cl := http.Client{Timeout: 5 * time.Second}
	for i := range 3 {
		start := time.Now()
		resp, err := cl.Post(s.URL()+"/v1/other", "application/json", strings.NewReader(`{"q":1}`))
		if err != nil {
			t.Fatalf("request %d, with the store stalled: %v", i, err)
		}
		if got, _ := io.ReadAll(resp.Body); string(got) != `{"ok":true}` {
			t.Errorf("request %d: body = %q", i, got)
		}
		resp.Body.Close()
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("request %d took %v", i, took)
		}
	}
}
