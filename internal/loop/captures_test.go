package loop

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const plantedPage = "PLANTED-page-90b3"

// A request built from a capture just before the sweep removed it, and stored just
// after, would keep the page past its time: the sweep's removal of the stored
// requests has already happened. The session notices the capture has gone and
// removes them again.
func TestARequestStoredAfterItsCaptureWentGoesToo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	meta := event.SessionMeta{ID: "ses_page", Kind: "native"}
	dir, err := sessionlog.Dir(root, meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	page, err := (&tools.CaptureStore{Root: root, Session: meta.ID}).Keep([]byte(`"Your balance is ` + plantedPage + `"`))
	if err != nil {
		t.Fatal(err)
	}
	store := sessionlog.OpenRequests(dir)
	defer store.Close()
	s := &Session{cfg: Config{Meta: meta, ImageRoot: root, Requests: store}}

	store1 := func(seen shown, body string) event.BlobRef {
		t.Helper()
		ref, err := store.PutRequest("main", []byte(body))
		if err == nil {
			err = store.Sync(ref)
		}
		if err == nil {
			err = s.outlived(seen)
		}
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// While the capture is kept, its request stays.
	var seen shown
	_, load := s.loaders(&seen)
	text, ok := load(page)
	if !ok || len(seen) != 1 {
		t.Fatalf("loaded %v, seen %v", ok, seen)
	}
	kept := store1(seen, `{"tool":`+string(text)+`}`)
	if _, err := sessionlog.NewRequestReader(dir).Get(kept); err != nil {
		t.Fatalf("a request whose page is still kept: %v", err)
	}

	// Read for the next request; then the sweep removes the capture and the stored
	// requests; then the request is stored.
	seen = nil
	_, load = s.loaders(&seen)
	text, _ = load(page)
	if err := os.Remove(filepath.Join(dir, tools.CapturesDir, page.SHA256)); err != nil {
		t.Fatal(err)
	}
	if err := sessionlog.RemoveRequests(dir, tools.CaptureRequestsGone); err != nil {
		t.Fatal(err)
	}
	late := store1(seen, `{"tool":`+string(text)+`,"more":1}`)

	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if data, _ := os.ReadFile(p); bytes.Contains(data, []byte(plantedPage)) {
				t.Errorf("%s still holds the page", p)
			}
		}
		return nil
	})
	if _, err := sessionlog.NewRequestReader(dir).Get(late); !errors.Is(err, sessionlog.ErrRequestRemoved) {
		t.Errorf("the late request: %v", err)
	}
}
