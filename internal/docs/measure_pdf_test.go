package docs_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
)

// TestMeasurePDFViewsOfACorpus reads every PDF under OMNI_PDF_CORPUS through
// the sandboxed worker, every view of it in turn and its raw text, and writes
// both to OMNI_DOC_MEASURE_OUT with a line of figures in pdf-views.jsonl, to
// count their tokens. It skips unless both are set: the corpus is pinned by
// hash and kept outside the repository.
func TestMeasurePDFViewsOfACorpus(t *testing.T) {
	corpus, out := os.Getenv("OMNI_PDF_CORPUS"), os.Getenv("OMNI_DOC_MEASURE_OUT")
	if corpus == "" || out == "" {
		t.Skip("set OMNI_PDF_CORPUS and OMNI_DOC_MEASURE_OUT to measure views of a PDF corpus")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	stage := docs.NewStage(documentengine.Bundle{}, filepath.Join(home, ".omni"))
	defer stage.Close()
	c := docs.New(docs.Options{
		Home: home, OmniHome: filepath.Join(home, ".omni"), Self: self, Stage: stage,
		Folders: func() []event.Folder { return []event.Folder{{Path: corpus, Access: event.AccessRO}} },
	})
	defer c.Close()
	var files []string
	filepath.WalkDir(corpus, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".pdf") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	lines, err := os.Create(filepath.Join(out, "pdf-views.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer lines.Close()
	enc := json.NewEncoder(lines)
	for _, dir := range []string{"views", "raw"} {
		os.MkdirAll(filepath.Join(out, dir), 0o700)
	}
	for i, f := range files {
		type row struct {
			File       string  `json:"file"`
			Pages      int     `json:"pages"`
			Views      int     `json:"views"`
			Unreliable int     `json:"unreliablePages"`
			Seconds    float64 `json:"seconds"`
			Error      string  `json:"error,omitempty"`
		}
		r := row{File: filepath.Base(f)}
		var view, raw strings.Builder
		start := time.Now()
		var pages []int
		offset := 0
		for r.Error == "" {
			res, err := c.Do(context.Background(), docs.Request{Op: docs.OpView, Input: f, Pages: pages, Offset: offset})
			if err != nil {
				r.Error = err.Error()
				break
			}
			res.RemoveOutput()
			r.Views++
			view.WriteString(res.View.Text)
			for _, p := range res.View.PageFacts {
				if len(p.Unreliable) > 0 {
					r.Unreliable++
				}
			}
			if len(res.View.NextPages) == 0 {
				break
			}
			pages, offset = res.View.NextPages, res.View.Next
		}
		r.Seconds = time.Since(start).Seconds()
		if r.Error == "" {
			r.Pages = readRaw(c, f, &raw)
		}
		if r.Error == "" {
			os.WriteFile(filepath.Join(out, "views", r.File+".txt"), []byte(view.String()), 0o600)
			os.WriteFile(filepath.Join(out, "raw", r.File+".txt"), []byte(raw.String()), 0o600)
		}
		enc.Encode(r)
		if i%25 == 0 {
			t.Logf("%d of %d", i+1, len(files))
		}
	}
}

// readRaw is a PDF's whole text layer, a call's worth of pages at a time,
// and its page count, or 0 if it can't be read.
func readRaw(c *docs.Client, f string, raw *strings.Builder) int {
	res, err := c.Do(context.Background(), docs.Request{Op: docs.OpRead, Input: f, Pages: []int{1}})
	if err != nil {
		return 0
	}
	count := res.PageCount
	for first := 1; first <= count; first += 100 {
		var want []int
		for p := first; p < first+100 && p <= count; p++ {
			want = append(want, p)
		}
		res, err := c.Do(context.Background(), docs.Request{Op: docs.OpRead, Input: f, Pages: want})
		if err != nil {
			return 0
		}
		for _, p := range res.Text {
			raw.WriteString(p.Text)
			raw.WriteByte('\n')
		}
	}
	return count
}
