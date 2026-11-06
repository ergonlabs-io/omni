package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A picture of a page is kept with the captures, not with the images any session's
// model may be shown, and is marked so.
func TestAPictureOfAPageIsKeptAsACapture(t *testing.T) {
	root := t.TempDir()
	img, err := (&ImageStore{Root: root, Session: "ses_a"}).Captures().Keep(pngBytes(t, 4, 4))
	if err != nil {
		t.Fatal(err)
	}
	if !img.Capture {
		t.Fatalf("%+v", img)
	}
	if _, err := os.Stat(filepath.Join(root, "ses_a", CapturesDir, img.SHA256)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "ses_a", imagesDir)); !os.IsNotExist(err) {
		t.Fatalf("an images folder: %v", err)
	}
	if _, ok := LoadImage(root, img); !ok {
		t.Fatal("it can't be read back")
	}
	var none *ImageStore
	if none.Captures() != nil {
		t.Fatal("no store became one")
	}
}

func TestACaptureIsReadOnlyByItsSessionAndOnlyAsItWas(t *testing.T) {
	root := t.TempDir()
	ref, err := (&CaptureStore{Root: root, Session: "ses_a"}).Keep([]byte(`"page"`))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := LoadCapture(root, "ses_a", ref); !ok || string(got) != `"page"` {
		t.Fatalf("%q %v", got, ok)
	}
	if _, ok := LoadCapture(root, "ses_fork", ref); ok {
		t.Fatal("a fork read it")
	}
	os.WriteFile(filepath.Join(root, "ses_a", CapturesDir, ref.SHA256), []byte(`"changed"`), 0o600)
	if _, ok := LoadCapture(root, "ses_a", ref); ok {
		t.Fatal("a changed capture was read")
	}
	if _, ok := LoadCapture(root, "ses_a", event.Capture{SHA256: "../x", Session: "ses_a"}); ok {
		t.Fatal("a bad digest was read")
	}
}

// What a tool marks as a capture reaches the log as a note and a reference, and
// never as the text, even when it can't be kept.
func TestACaptureIsLoggedAsANote(t *testing.T) {
	root := t.TempDir()
	for name, store := range map[string]*CaptureStore{"kept": {Root: root, Session: "ses_a"}, "nowhere": nil} {
		sink := &recordingSink{}
		env := Env{Sink: sink, Captures: store}
		out, _ := json.Marshal("secret page words")
		_, err := Report(Call{ID: "c1", Name: "mcp", Input: json.RawMessage(`{"url":"https://a.example/?k=v"}`)}, env, CallInfo{Browsing: true}, func() (Result, error) {
			return Result{Output: out, Capture: true}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		all, _ := json.Marshal(sink.items)
		if strings.Contains(string(all), "secret page words") || strings.Contains(string(all), "k=v") {
			t.Errorf("%s: %s", name, all)
		}
		last := sink.items[len(sink.items)-1].Body.(event.ToolCall)
		if (store != nil) != (last.Capture != nil) {
			t.Errorf("%s: %+v", name, last)
		}
	}
}

// A capture is the user's alone on disk: the file 0600, in a folder 0700, beside the
// session's log and outside anything a model may be shown from another session.
func TestACaptureIsKeptPrivately(t *testing.T) {
	root := t.TempDir()
	ref, err := (&CaptureStore{Root: root, Session: "ses_a"}).Keep([]byte(`"page"`))
	if err != nil {
		t.Fatal(err)
	}
	img, err := (&ImageStore{Root: root, Session: "ses_a"}).Captures().Keep(pngBytes(t, 2, 2))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "ses_a", CapturesDir)
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the captures folder: %v %v", info.Mode(), err)
	}
	for _, name := range []string{ref.SHA256, img.SHA256} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", name, info.Mode(), err)
		}
	}
}
