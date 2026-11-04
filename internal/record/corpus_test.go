package record

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// corpusEnv points at a directory of extra recordings, such as ~/.omni/sessions,
// for a one-off check. They hold real traffic, so they stay out of the repo and
// this test prints only counts.
const corpusEnv = "OMNI_TEST_CORPUS"

// TestCorpusRebuildsByteForByte plays every recording it can find back through a
// Recorder, with the original headers, and requires each request back exactly, less the identifiers a
// redacted session replaces.
func TestCorpusRebuildsByteForByte(t *testing.T) {
	var dirs []string
	for _, pattern := range []string{"../ledger/testdata/recordings/*", "../replaybackend/testdata/*"} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, found...)
	}
	if root := os.Getenv(corpusEnv); root != "" {
		found, err := filepath.Glob(filepath.Join(root, "*"))
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, found...)
	}

	sessions, requests := 0, 0
	var original, stored int64
	kinds := map[event.ThreadKind]int{}
	for _, dir := range dirs {
		index, err := os.Open(filepath.Join(dir, exchangeLogName))
		if err != nil {
			continue
		}
		func() {
			defer index.Close()
			r := newTestRecorder(t)
			type played struct {
				ref  event.BlobRef
				body []byte
			}
			var plays []played
			sc := bufio.NewScanner(index)
			sc.Buffer(nil, 1<<26)
			for sc.Scan() {
				var ev exchangeEvent
				if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "request" {
					continue
				}
				body, err := os.ReadFile(filepath.Join(dir, ev.BodyFile))
				if err != nil || len(body) == 0 {
					continue
				}
				ex := r.Begin(ev.Method, ev.URL, http.Header(ev.Header), body)
				if ex.provider != "" {
					kinds[ex.call.ThreadKind]++
				}
				ref := eventFor(t, r.Dir(), "request", ex.n).BodyRef
				plays = append(plays, played{ref, r.redactBody(body)})
				original += int64(len(body))
			}
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			reader := sessionlog.NewRequestReader(r.Dir())
			for _, p := range plays {
				got, err := reader.Get(p.ref)
				if err != nil {
					t.Fatalf("%s: %v", filepath.Base(dir), err)
				}
				if !bytes.Equal(got, p.body) {
					t.Fatalf("%s: %s: rebuilt request differs", filepath.Base(dir), p.ref)
				}
				requests++
			}
			files, _ := filepath.Glob(filepath.Join(r.Dir(), "requests", "*"))
			for _, f := range files {
				if info, err := os.Stat(f); err == nil {
					stored += info.Size()
				}
			}
			sessions++
		}()
	}
	if sessions == 0 || requests == 0 {
		t.Fatal("no recordings found: the corpus has moved")
	}
	t.Logf("%d requests in %d sessions rebuilt exactly; %d bytes stored for %d; model calls %v",
		requests, sessions, stored, original, kinds)
}
