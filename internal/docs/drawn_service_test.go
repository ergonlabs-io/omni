package docs

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCheckedTesseract(t *testing.T) {
	model := []byte("a checked English model")
	hash := fmt.Sprintf("%x", sha256.Sum256(model))
	allowed := map[string]bool{hash: true}
	for _, name := range []string{"match", "mismatch", "missing"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if name != "missing" {
				data := model
				if name == "mismatch" {
					data = []byte("another English model")
				}
				if err := os.WriteFile(filepath.Join(dir, "eng.traineddata"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("TESSDATA_PREFIX", t.TempDir())
			argv, why := checkedTesseract("/prefix/bin/tesseract", []string{dir}, allowed)
			switch name {
			case "match":
				if !slices.Equal(argv, []string{"/prefix/bin/tesseract", "--tessdata-dir", dir}) || why != "" {
					t.Fatalf("argv = %v, reason = %q", argv, why)
				}
			case "mismatch":
				other := fmt.Sprintf("%x", sha256.Sum256([]byte("another English model")))
				if argv != nil || !strings.Contains(why, "isn't one omni has checked (sha256:"+other[:12]+")") {
					t.Fatalf("argv = %v, reason = %q", argv, why)
				}
			case "missing":
				if argv != nil || !strings.Contains(why, "eng.traineddata) could not be found") {
					t.Fatalf("argv = %v, reason = %q", argv, why)
				}
			}
		})
	}
}

func TestEnglishModelHashCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "eng.traineddata")
	write := func(data string, mtime time.Time) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	}
	now := time.Now().Add(-time.Hour)
	first := write("first", now)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := englishModelHash(path)
			if err != nil || got != first {
				t.Errorf("hash = %q, error = %v", got, err)
			}
		})
	}
	wg.Wait()
	for _, change := range []struct {
		data  string
		mtime time.Time
	}{{"other", now.Add(time.Second)}, {"a larger model", now.Add(time.Second)}} {
		want := write(change.data, change.mtime)
		if got, err := englishModelHash(path); err != nil || got != want {
			t.Fatalf("hash after change = %q, want %q, error = %v", got, want, err)
		}
	}
}

func TestTesseractDataDirs(t *testing.T) {
	for _, layout := range []string{"share/tessdata", "share/tesseract-ocr/5/tessdata", "share/tesseract-ocr/tessdata"} {
		t.Run(layout, func(t *testing.T) {
			prefix := t.TempDir()
			dir := filepath.Join(prefix, layout)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(tesseractDataDirs(filepath.Join(prefix, "bin", "tesseract")), dir) {
				t.Fatalf("model directory %q wasn't found", dir)
			}
		})
	}
}
