package docs

import (
	"context"
	"encoding/json"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// TestMeasureDrawnOfACorpus compares up to OMNI_DRAWN_PAGES pages (3 if
// unset) of every PDF under OMNI_DRAWN_CORPUS whose name has
// OMNI_DRAWN_MATCH in it, at most OMNI_DRAWN_FILES files, with how
// tesseract reads their renders, and writes a line for each to
// OMNI_DRAWN_OUT/drawn.jsonl: what the drawn check labelled and how long
// each page took. It skips unless the corpus and the output are set, and
// tesseract is installed: corpora are pinned by hash and kept outside the
// repository.
func TestMeasureDrawnOfACorpus(t *testing.T) {
	corpus, out := os.Getenv("OMNI_DRAWN_CORPUS"), os.Getenv("OMNI_DRAWN_OUT")
	if corpus == "" || out == "" {
		t.Skip("set OMNI_DRAWN_CORPUS and OMNI_DRAWN_OUT to measure the drawn check on a PDF corpus")
	}
	ocr := realTesseract(t)
	num := func(name string, def int) int {
		if n, err := json.Number(os.Getenv(name)).Int64(); err == nil && n > 0 {
			return int(n)
		}
		return def
	}
	maxPages, maxFiles := num("OMNI_DRAWN_PAGES", 3), num("OMNI_DRAWN_FILES", 1<<30)
	match := os.Getenv("OMNI_DRAWN_MATCH")
	var files []string
	filepath.WalkDir(corpus, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".pdf") && strings.Contains(filepath.Base(p), match) {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	if len(files) > maxFiles {
		files = files[:maxFiles]
	}
	f, err := os.Create(filepath.Join(out, "drawn.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	type run struct {
		Page    int    `json:"page"`
		Kind    string `json:"kind"`
		Flagged bool   `json:"flagged"`
		Text    string `json:"text"`
		Reads   string `json:"reads,omitempty"`
	}
	type row struct {
		File     string  `json:"file"`
		Pages    int     `json:"pages"`
		Lines    int     `json:"lines"`
		Compared int     `json:"compared"`
		Words    int     `json:"words"`
		Unread   int     `json:"unread"`
		Millis   []int   `json:"millis"`
		Runs     []run   `json:"runs,omitempty"`
		Failed   string  `json:"failed,omitempty"`
		Seconds  float64 `json:"seconds"`
	}
	e, err := pdfium.Start(pdfium.Config{CacheDir: t.TempDir(), MemoryMiB: 512})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	rnd := rand.New(rand.NewPCG(7, 7))
	for _, path := range files {
		r := row{File: strings.TrimPrefix(path, corpus+"/")}
		start := time.Now()
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		doc, err := e.Open(data, "")
		if err != nil {
			r.Failed = err.Error()
			enc.Encode(r)
			if e.Broken() {
				e.Close()
				if e, err = pdfium.Start(pdfium.Config{CacheDir: t.TempDir(), MemoryMiB: 512}); err != nil {
					t.Fatal(err)
				}
			}
			continue
		}
		s := &pdfSession{data: data, name: filepath.Base(path), eng: e, doc: doc}
		for p := 1; p <= min(doc.Pages, maxPages); p++ {
			chk := s.drawn(context.Background(), p, ocr, rnd)
			r.Pages++
			r.Lines += chk.Lines
			r.Compared += chk.Compared
			r.Words += chk.Words
			r.Unread += chk.Unread
			r.Millis = append(r.Millis, chk.Millis)
			if chk.Failed != "" {
				r.Failed = chk.Failed
			}
			pg, err := s.readPage(p)
			if err != nil {
				continue
			}
			for _, k := range chk.Runs {
				var b strings.Builder
				flagged := false
				for i := k.From; i < k.To && i < len(pg.chars); i++ {
					b.WriteRune(pg.chars[i].Unicode)
					flagged = flagged || pg.why[i] != 0
				}
				r.Runs = append(r.Runs, run{Page: p, Kind: k.Kind, Flagged: flagged, Text: clipRunes(b.String(), 200), Reads: k.Reads})
			}
		}
		// A page that trapped the engine left the session a fresh one.
		if s.eng == e {
			doc.Close()
		} else {
			s.doc.Close()
			e = s.eng
		}
		r.Seconds = time.Since(start).Seconds()
		enc.Encode(r)
	}
}
