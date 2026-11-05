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
)

// TestMeasureViewsOfACorpus reads every document under OMNI_DOC_CORPUS through
// the sandboxed worker, and writes each whole view to
// OMNI_DOC_MEASURE_OUT with a line of figures in views.jsonl, to compare with
// the raw XML. It skips unless both are set: the corpus is DOC-01's, pinned by
// hash and kept outside the repository.
func TestMeasureViewsOfACorpus(t *testing.T) {
	corpus, out := os.Getenv("OMNI_DOC_CORPUS"), os.Getenv("OMNI_DOC_MEASURE_OUT")
	if corpus == "" || out == "" {
		t.Skip("set OMNI_DOC_CORPUS and OMNI_DOC_MEASURE_OUT to measure views of a corpus")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	c := docs.New(docs.WithEngine(docs.Options{
		Home: home, OmniHome: filepath.Join(home, ".omni"), Self: self,
		Folders: func() []event.Folder { return []event.Folder{{Path: corpus, Access: event.AccessRO}} },
	}, func(_, call string) ([]string, []string) { return []string{self, fakeEngineArg}, nil }))
	defer c.Close()
	var files []string
	filepath.WalkDir(corpus, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if _, ok := docs.FormatOf(p); ok {
				files = append(files, p)
			}
		}
		return nil
	})
	sort.Strings(files)
	lines, err := os.Create(filepath.Join(out, "views.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer lines.Close()
	enc := json.NewEncoder(lines)
	for i, f := range files {
		type row struct {
			File     string  `json:"file"`
			View     string  `json:"view,omitempty"`
			Pages    int     `json:"pages"`
			Items    int     `json:"items"`
			Labelled int     `json:"labelled"`
			Page1    int     `json:"page1Chars"`
			Seconds  float64 `json:"seconds"`
			Error    string  `json:"error,omitempty"`
		}
		r := row{File: f}
		var text strings.Builder
		// The first page comes from the sandboxed worker, as a model would get
		// it, and is timed. The rest come from the same code in this process,
		// from one parse: each page through the worker parses the file again.
		start := time.Now()
		res, err := c.Do(context.Background(), docs.Request{Op: docs.OpView, Input: f})
		r.Seconds = time.Since(start).Seconds()
		if err != nil {
			r.Error = err.Error()
		} else {
			res.RemoveOutput()
			r.Items, r.Labelled, r.Page1 = res.View.Total, res.View.Labelled, len([]rune(res.View.Text))
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			pages, err := docs.ViewPages(data, f)
			if err != nil {
				t.Fatalf("%s: the worker read it but this process didn't: %v", f, err)
			}
			if pages[0].Text != res.View.Text {
				t.Fatalf("%s: page 1 differs between the worker and this process", f)
			}
			r.Pages = len(pages)
			for _, p := range pages {
				text.WriteString(p.Text)
			}
		}
		if r.Error == "" {
			r.View = filepath.Join(out, "views", strings.TrimPrefix(f, corpus)+".txt")
			os.MkdirAll(filepath.Dir(r.View), 0o700)
			if err := os.WriteFile(r.View, []byte(text.String()), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		enc.Encode(r)
		if i%25 == 0 {
			t.Logf("%d of %d", i+1, len(files))
		}
	}
}
