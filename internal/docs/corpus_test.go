package docs_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// TestAnchoredEditsOnACorpus makes anchored replaces across the documents under
// OMNI_DOC_CORPUS (DOC-01's, which are public or redacted and pinned by hash),
// through the real engine, and counts where each landed. One that lands anywhere
// but its anchor fails the test; one the engine refuses as a different place is
// counted, since refusing is what it should do when the numberings part ways.
// It skips unless OMNI_DOC_CORPUS is set, and needs the engine.
func TestAnchoredEditsOnACorpus(t *testing.T) {
	corpus := os.Getenv("OMNI_DOC_CORPUS")
	if corpus == "" {
		t.Skip("set OMNI_DOC_CORPUS to edit a corpus")
	}
	var files []string
	filepath.WalkDir(corpus, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && (strings.HasSuffix(p, ".docx") || strings.HasSuffix(p, ".pptx")) {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	r := newRig(t)
	svc, s := newService(t, r, true)
	word := regexp.MustCompile(`[\p{L}]{4,}`)
	counts := map[string]int{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		name := "c" + filepath.Ext(f)
		path := put(t, r.project, name, data)
		v := view(t, svc, s, path)
		before := texts(v)
		var anchors []string
		for _, it := range v.Items {
			if (it.Kind == "paragraph" && strings.HasPrefix(it.Anchor, "p")) || it.Kind == "shape" {
				anchors = append(anchors, it.Anchor)
			}
		}
		// Up to eight places spread through the document.
		step := max(1, len(anchors)/8)
		for i := 0; i < len(anchors); i += step {
			at := anchors[i]
			var find string
			for _, w := range word.FindAllString(before[at], -1) {
				if strings.Count(before[at], w) == 1 {
					find = w
					break
				}
			}
			if find == "" {
				continue
			}
			put(t, r.project, name, data)
			edit, _ := json.Marshal(map[string]string{"op": "replace", "at": at, "find": find, "with": "Zq" + find})
			reply := call(t, svc, s, docwire.CLIRequest{Verb: "edit", Files: []string{name}, Hash: v.Hash, Edits: []json.RawMessage{edit}})
			switch {
			case reply.Exit != 0 && strings.Contains(reply.Error, "differently from the view"):
				counts["refused: a different place to the engine"]++
				continue
			case reply.Exit != 0:
				counts["refused: "+reply.Error]++
				continue
			}
			after := texts(view(t, svc, s, path))
			if !strings.Contains(after[at], "Zq"+find) {
				t.Errorf("%s %s: the edit isn't at its anchor: %q", filepath.Base(filepath.Dir(f)), at, after[at])
				counts["wrong place"]++
				continue
			}
			for a, text := range before {
				if a != at && after[a] != text {
					t.Errorf("%s %s: %s changed too: %q to %q", filepath.Base(filepath.Dir(f)), at, a, text, after[a])
					counts["changed elsewhere"]++
				}
			}
			counts["landed"]++
		}
	}
	t.Logf("%d files: %v", len(files), counts)
}
