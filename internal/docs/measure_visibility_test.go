package docs

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// TestMeasureVisibilityOfACorpus reads every PDF under OMNI_VIS_CORPUS, up
// to OMNI_VIS_PAGES pages each (12 if unset), with an engine in this
// process, and writes a line for each to OMNI_VIS_OUT/visibility.jsonl: what
// the rules labelled, why, and how long it took, with the page text when
// OMNI_VIS_TEXT is set. It skips unless both are set: corpora are pinned by
// hash and kept outside the repository.
func TestMeasureVisibilityOfACorpus(t *testing.T) {
	corpus, out := os.Getenv("OMNI_VIS_CORPUS"), os.Getenv("OMNI_VIS_OUT")
	if corpus == "" || out == "" {
		t.Skip("set OMNI_VIS_CORPUS and OMNI_VIS_OUT to measure visibility labels on a PDF corpus")
	}
	maxPages := 12
	if n, err := json.Number(os.Getenv("OMNI_VIS_PAGES")).Int64(); err == nil && n > 0 {
		maxPages = int(n)
	}
	withText := os.Getenv("OMNI_VIS_TEXT") != ""
	var files []string
	filepath.WalkDir(corpus, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".pdf") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	f, err := os.Create(filepath.Join(out, "visibility.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	type span struct {
		Page   int      `json:"page"`
		Text   string   `json:"text"`
		Hidden []string `json:"hidden"`
	}
	type row struct {
		File      string         `json:"file"`
		Pages     int            `json:"pages"`
		Read      int            `json:"read"`
		Chars     int            `json:"chars"`
		Hidden    int            `json:"hidden"`
		Possibly  int            `json:"possibly"`
		Unchecked int            `json:"unchecked"`
		Why       map[string]int `json:"why,omitempty"`
		Spans     []span         `json:"spans,omitempty"`
		Text      []string       `json:"text,omitempty"`
		Seconds   float64        `json:"seconds"`
		Error     string         `json:"error,omitempty"`
	}
	cfg := pdfium.Config{CacheDir: filepath.Join(out, "cache"), MemoryMiB: 1024}
	for i, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(corpus, path)
		r := row{File: rel, Why: map[string]int{}}
		start := time.Now()
		s := &pdfSession{cfg: cfg, data: data, name: filepath.Base(path)}
		if err := s.start(); err != nil {
			r.Error = err.Error()
		} else {
			r.Pages = s.doc.Pages
			for p := 1; p <= min(r.Pages, maxPages); p++ {
				pg, err := s.readPage(p)
				if err != nil {
					r.Error = err.Error()
					continue
				}
				r.Read++
				r.Chars += pg.Chars
				r.Hidden += pg.Hidden
				r.Possibly += pg.Possibly
				r.Unchecked += pg.Unchecked
				for _, c := range pg.HiddenWhy {
					r.Why[c]++
				}
				for _, sp := range pdfItem(pg, nil).Spans {
					if len(sp.Hidden) > 0 || len(sp.Labels) > 0 && strings.HasPrefix(sp.Labels[0], "possibly hidden") {
						r.Spans = append(r.Spans, span{Page: p, Text: sp.Text, Hidden: sp.Hidden})
					}
				}
				if withText {
					r.Text = append(r.Text, pg.Text)
				}
			}
		}
		s.close()
		r.Seconds = time.Since(start).Seconds()
		enc.Encode(r)
		if i%100 == 0 {
			t.Logf("%d of %d", i, len(files))
		}
	}
}
