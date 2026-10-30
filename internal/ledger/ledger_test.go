package ledger_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/record"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// sessions lists the fixture recordings, which are all synthetic.
func sessions(t *testing.T) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join("testdata", "recordings", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	return dirs
}

func encodeRows(t *testing.T, rows []ledger.Row) []byte {
	t.Helper()
	var buf bytes.Buffer
	for _, row := range rows {
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}

func decodeRows(t *testing.T, data []byte) []ledger.Row {
	t.Helper()
	var rows []ledger.Row
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var row ledger.Row
		if err := dec.Decode(&row); err == io.EOF {
			return rows
		} else if err != nil {
			t.Fatalf("decoding rows: %v", err)
		}
		rows = append(rows, row)
	}
}

// TestFromRecordingGolden pins the row for every shape of exchange in the
// fixtures. Run with -update after changing the row format, then read the diff.
func TestFromRecordingGolden(t *testing.T) {
	for _, dir := range sessions(t) {
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			rows, err := ledger.FromRecording(dir)
			if err != nil {
				t.Fatal(err)
			}
			got := encodeRows(t, rows)
			golden := filepath.Join("testdata", "golden", name+".jsonl")
			if *update {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("rows differ from %s\n got:\n%s\nwant:\n%s", golden, got, want)
			}
		})
	}
}

// exchangeLine is the part of an index line a replay needs.
type exchangeLine struct {
	Seq      int         `json:"seq"`
	Type     string      `json:"type"`
	Method   string      `json:"method"`
	URL      string      `json:"url"`
	Status   int         `json:"status"`
	Header   http.Header `json:"header"`
	BodyFile string      `json:"body_file"`
}

// TestRecorderWritesGoldenRows runs each fixture back through a real Recorder,
// cut into small writes as a stream would be, and expects the same rows as the
// golden file. So what's written live and what's rebuilt can't drift apart.
func TestRecorderWritesGoldenRows(t *testing.T) {
	for _, dir := range sessions(t) {
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			rec, err := record.New(t.TempDir(), "replay", "test")
			if err != nil {
				t.Fatal(err)
			}
			answered := replay(t, dir, rec)
			if err := rec.Close(); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(filepath.Join(rec.Dir(), ledger.RowsFile))
			if err != nil {
				t.Fatal(err)
			}
			got := decodeRows(t, data)
			slices.SortFunc(got, func(a, b ledger.Row) int { return a.Seq - b.Seq })
			for i := range got {
				if got[i].LatencyMs == nil {
					t.Errorf("seq %d: a live row should know its latency", got[i].Seq)
				}
				if got[i].Session != filepath.Base(rec.Dir()) || got[i].Agent != "replay" {
					t.Errorf("seq %d: session %q, agent %q", got[i].Seq, got[i].Session, got[i].Agent)
				}
			}

			want, err := os.ReadFile(filepath.Join("testdata", "golden", name+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			wantRows := slices.DeleteFunc(decodeRows(t, want), func(r ledger.Row) bool { return !answered[r.Seq] })
			if g, w := comparable(got), comparable(wantRows); g != w {
				t.Errorf("live rows differ from golden\n got:\n%s\nwant:\n%s", g, w)
			}
		})
	}
}

// replay plays a recording into rec and returns the exchanges it answered. An
// exchange whose response is missing can't happen live, so it's skipped.
func replay(t *testing.T, dir string, rec *record.Recorder) map[int]bool {
	t.Helper()
	index, err := os.ReadFile(filepath.Join(dir, "exchanges.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	answered := map[int]bool{}
	var open *record.Exchange
	for line := range strings.Lines(string(index)) {
		var ev exchangeLine
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		body, _ := os.ReadFile(filepath.Join(dir, ev.BodyFile))
		if ev.Type == "request" {
			open = rec.Begin(ev.Method, ev.URL, http.Header{}, body)
			continue
		}
		if !fileExists(filepath.Join(dir, ev.BodyFile)) {
			continue
		}
		w := open.ResponseWriter(ev.Status, ev.Header)
		for chunk := range slices.Chunk(body, 256) {
			w.Write(chunk)
		}
		w.Close()
		answered[ev.Seq] = true
	}
	return answered
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// comparable renders rows without the fields that depend on the replay.
func comparable(rows []ledger.Row) string {
	var b strings.Builder
	for _, r := range rows {
		r.Session, r.Agent, r.Time, r.TTFBMs, r.LatencyMs = "", "", time.Time{}, 0, nil
		line, _ := json.Marshal(r)
		fmt.Fprintf(&b, "%s\n", line)
	}
	return b.String()
}

func TestProviderFor(t *testing.T) {
	tests := []struct{ method, url, want string }{
		{"POST", "/v1/messages", ledger.ProviderAnthropic},
		{"POST", "/v1/messages?beta=true", ledger.ProviderAnthropic},
		{"POST", "https://api.example.com/anthropic/v1/messages", ledger.ProviderAnthropic},
		{"POST", "/responses", ledger.ProviderOpenAI},
		{"POST", "/backend-api/codex/responses", ledger.ProviderOpenAI},
		{"POST", "/responses/compact", ledger.ProviderOpenAI},
		{"POST", "/v1/chat/completions", ledger.ProviderOpenAI},
		{"POST", "/v1/messages/count_tokens", ""},
		{"HEAD", "/api/hello", ""},
		{"GET", "/models", ""},
		{"GET", "/v1/messages", ""},
		{"POST", "/somewhere?next=/v1/messages", ""},
	}
	for _, tt := range tests {
		if got := ledger.ProviderFor(tt.method, tt.url); got != tt.want {
			t.Errorf("ProviderFor(%s, %s) = %q, want %q", tt.method, tt.url, got, tt.want)
		}
	}
}

func TestFromRecordingWithoutAnIndex(t *testing.T) {
	if _, err := ledger.FromRecording(t.TempDir()); err == nil {
		t.Fatal("want an error for a directory that isn't a recording")
	}
}
