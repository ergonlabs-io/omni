package docs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// TestMeasureLayoutOnREADoc scores reading order on READoc's ground truth as
// DOC-13 did: one minus the normalised edit distance between the Markdown
// truth and a file's text, both stripped of Markdown and spaces collapsed,
// for the engine's own order and for omni's layout, the first 40 pages of
// each file. OMNI_READOC is a folder with pdf/ and gt/ (DOC-13's sample),
// OMNI_LAYOUT_OUT where the texts and scores go. It skips unless both are
// set: the corpus is pinned by hash and kept outside the repository.
func TestMeasureLayoutOnREADoc(t *testing.T) {
	corpus, out := os.Getenv("OMNI_READOC"), os.Getenv("OMNI_LAYOUT_OUT")
	if corpus == "" || out == "" {
		t.Skip("set OMNI_READOC and OMNI_LAYOUT_OUT to measure reading order on READoc")
	}
	gts, _ := filepath.Glob(filepath.Join(corpus, "gt", "*.md"))
	sort.Strings(gts)
	if only := os.Getenv("OMNI_READOC_ONLY"); only != "" {
		gts = []string{filepath.Join(corpus, "gt", only+".md")}
	}
	for _, d := range []string{"engine", "layout"} {
		os.MkdirAll(filepath.Join(out, d), 0o700)
	}
	type row struct {
		Doc         string  `json:"doc"`
		Pages       int     `json:"pages"`
		Engine      float64 `json:"engine"`
		Layout      float64 `json:"layout"`
		Tree        int     `json:"treePages"`
		Tables      int     `json:"tables"`
		Furniture   int     `json:"furnitureParts"`
		EngineRunes int     `json:"engineRunes"`
		LayoutRunes int     `json:"layoutRunes"`
		Error       string  `json:"error,omitempty"`
	}
	cache := t.TempDir()
	jobs := make(chan string)
	rows := make(chan row)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for gt := range jobs {
				name := strings.TrimSuffix(filepath.Base(gt), ".md")
				r := row{Doc: name}
				data, err := os.ReadFile(filepath.Join(corpus, "pdf", name+".pdf"))
				truth, err2 := os.ReadFile(gt)
				if err != nil || err2 != nil {
					r.Error = fmt.Sprint(err, err2)
					rows <- r
					continue
				}
				s := &pdfSession{cfg: pdfium.Config{CacheDir: cache, MemoryMiB: 1024}, data: data, name: name}
				if err := s.start(); err != nil {
					r.Error = err.Error()
					rows <- r
					continue
				}
				var engine, laid []string
				for p := 1; p <= min(s.doc.Pages, 40); p++ {
					pg, err := s.readPage(p)
					if err != nil {
						continue
					}
					r.Pages++
					e, _ := pdfText(pg.chars)
					engine = append(engine, e)
					var parts []string
					for _, sp := range pdfSpans(pg, nil) {
						parts = append(parts, sp.Text)
					}
					laid = append(laid, strings.Join(parts, "\n"))
					if pg.tree {
						r.Tree++
					}
					for _, pt := range pg.parts {
						switch pt.Kind {
						case partTable:
							r.Tables++
						case partHeader, partFooter, partPageNum:
							r.Furniture++
						}
					}
				}
				s.close()
				gold := stripMD(string(truth))
				ge, gl := stripMD(strings.Join(engine, " ")), stripMD(strings.Join(laid, " "))
				r.Engine, r.Layout = orderSim(gold, ge), orderSim(gold, gl)
				r.EngineRunes, r.LayoutRunes = len([]rune(ge)), len([]rune(gl))
				os.WriteFile(filepath.Join(out, "engine", name+".txt"), []byte(strings.Join(engine, "\n\f\n")), 0o600)
				os.WriteFile(filepath.Join(out, "layout", name+".txt"), []byte(strings.Join(laid, "\n\f\n")), 0o600)
				rows <- r
			}
		}()
	}
	go func() {
		for _, g := range gts {
			jobs <- g
		}
		close(jobs)
		wg.Wait()
		close(rows)
	}()
	var all []row
	for r := range rows {
		all = append(all, r)
	}
	sort.Slice(all, func(a, b int) bool { return all[a].Doc < all[b].Doc })
	f, err := os.Create(filepath.Join(out, "layout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	var es, ls []float64
	better, worse, tree, tables, furn := 0, 0, 0, 0, 0
	for _, r := range all {
		enc.Encode(r)
		if r.Error != "" {
			continue
		}
		es, ls = append(es, r.Engine), append(ls, r.Layout)
		switch {
		case r.Layout > r.Engine+0.005:
			better++
		case r.Layout < r.Engine-0.005:
			worse++
		}
		tree += r.Tree
		tables += r.Tables
		furn += r.Furniture
	}
	f.Close()
	t.Logf("%d files: order similarity engine mean %.3f median %.3f; layout mean %.3f median %.3f; layout better on %d, worse on %d; %d tree pages, %d tables, %d furniture parts",
		len(es), mean(es), median(es), mean(ls), median(ls), better, worse, tree, tables, furn)
}

func mean(xs []float64) float64 {
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(max(len(xs), 1))
}

var (
	mdFence = regexp.MustCompile("(?s)```.*?```")
	mdImage = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	mdLink  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdTag   = regexp.MustCompile(`<[^>]+>`)
	mdMarks = regexp.MustCompile("[#*_`>|\\-]+")
	mdSpace = regexp.MustCompile(`[\s\p{Z}]+`)
)

// stripMD is DOC-13's strip_md: code fences, images, link targets, tags and
// Markdown's marks out, spaces collapsed.
func stripMD(s string) string {
	s = mdFence.ReplaceAllString(s, " ")
	s = mdImage.ReplaceAllString(s, " ")
	s = mdLink.ReplaceAllString(s, "$1")
	s = mdTag.ReplaceAllString(s, " ")
	s = mdMarks.ReplaceAllString(s, " ")
	return strings.TrimSpace(mdSpace.ReplaceAllString(s, " "))
}

// orderSim is one minus the edit distance over the longer length, by runes.
func orderSim(a, b string) float64 {
	x, y := []rune(a), []rune(b)
	if len(x) == 0 && len(y) == 0 {
		return 1
	}
	prev := make([]int32, len(y)+1)
	cur := make([]int32, len(y)+1)
	for j := range prev {
		prev[j] = int32(j)
	}
	for i := 1; i <= len(x); i++ {
		cur[0] = int32(i)
		for j := 1; j <= len(y); j++ {
			c := prev[j-1]
			if x[i-1] != y[j-1] {
				c++
			}
			c = min(c, prev[j]+1, cur[j-1]+1)
			cur[j] = c
		}
		prev, cur = cur, prev
	}
	return 1 - float64(prev[len(y)])/float64(max(len(x), len(y)))
}

// TestMeasureLayoutOnOmniDocBench scores reading order on OmniDocBench's
// annotated pages: the truth is a page's text blocks in the annotators'
// order (titles, paragraphs, captions, footnotes, lists, code, and tables as
// their cells' text), leaving out what is the page's furniture and
// equations, which the PDF holds as glyphs, not LaTeX. The engine's text is
// scored whole; the layout's is its body, furniture set apart. It also says
// how many of the annotated headers, footers and page numbers the layout
// kept out of the body: those with 80% of their words in its furniture. OMNI_ODB is a folder with OmniDocBench.json and
// pdf/; pages with no text layer, or one the view marks unreliable, are
// left out. The data is for research only: it is used here to measure and
// is never in the repository.
func TestMeasureLayoutOnOmniDocBench(t *testing.T) {
	dir, out := os.Getenv("OMNI_ODB"), os.Getenv("OMNI_LAYOUT_OUT")
	if dir == "" || out == "" {
		t.Skip("set OMNI_ODB and OMNI_LAYOUT_OUT to measure reading order on OmniDocBench")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "OmniDocBench.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pages []struct {
		Dets []struct {
			Kind  string `json:"category_type"`
			Order any    `json:"order"`
			Text  string `json:"text"`
			HTML  string `json:"html"`
		} `json:"layout_dets"`
		Info struct {
			Image string         `json:"image_path"`
			Attr  map[string]any `json:"page_attribute"`
		} `json:"page_info"`
	}
	if err := json.Unmarshal(raw, &pages); err != nil {
		t.Fatal(err)
	}
	furnitureKinds := map[string]bool{"header": true, "footer": true, "page_number": true}
	bodyKinds := map[string]bool{"text_block": true, "title": true, "figure_caption": true, "table_caption": true, "table_footnote": true,
		"figure_footnote": true, "equation_caption": true, "reference": true, "list_group": true, "code_txt": true, "page_footnote": true, "table": true}
	tag := regexp.MustCompile(`<[^>]+>`)
	type row struct {
		Page      string            `json:"page"`
		Source    string            `json:"source"`
		Layout    string            `json:"layout"`
		Engine    float64           `json:"engine"`
		Laid      float64           `json:"laid"`
		Tree      bool              `json:"tree"`
		Tables    int               `json:"tables"`
		Furniture int               `json:"furnitureRunes"`
		KeptOut   int               `json:"furnitureKeptOut"`
		Kinds     map[string][2]int `json:"furnitureByKind,omitempty"`
		Marked    int               `json:"markedWords"`
		GoldTabs  int               `json:"goldTables"`
		TabShape  int               `json:"tablesSameShape"`
		TabWords  float64           `json:"tableWordsFound"`
		MarkedOK  int               `json:"markedWordsFurniture"`
		Skipped   string            `json:"skipped,omitempty"`
	}
	cache := t.TempDir()
	var rows []row
	var mu sync.Mutex
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				pg := pages[i]
				name := strings.TrimSuffix(pg.Info.Image, filepath.Ext(pg.Info.Image))
				data, err := os.ReadFile(filepath.Join(dir, "pdf", name+".pdf"))
				if err != nil {
					continue
				}
				r := row{Page: name, Source: fmt.Sprint(pg.Info.Attr["data_source"]), Layout: fmt.Sprint(pg.Info.Attr["layout"])}
				dets := slices.Clone(pg.Dets)
				order := func(v any) float64 {
					switch x := v.(type) {
					case float64:
						return x
					case string:
						var f float64
						if _, err := fmt.Sscan(x, &f); err == nil {
							return f
						}
					}
					return 1e9
				}
				sort.SliceStable(dets, func(a, b int) bool { return order(dets[a].Order) < order(dets[b].Order) })
				var gold, furn, furnKind []string
				type shape struct {
					rows, cols int
					text       string
				}
				var goldTabs []shape
				for _, d := range dets {
					text := d.Text
					if d.Kind == "table" {
						text = tag.ReplaceAllString(d.HTML, " ")
						sh := shape{rows: strings.Count(d.HTML, "<tr"), text: text}
						for _, tr := range strings.Split(d.HTML, "<tr")[1:] {
							cols := 0
							for _, td := range regexp.MustCompile(`<t[dh]([^>]*)>`).FindAllStringSubmatch(tr, -1) {
								n := 1
								if m := regexp.MustCompile(`colspan="?(\d+)`).FindStringSubmatch(td[1]); m != nil {
									fmt.Sscan(m[1], &n)
								}
								cols += n
							}
							sh.cols = max(sh.cols, cols)
						}
						goldTabs = append(goldTabs, sh)
					}
					switch {
					case furnitureKinds[d.Kind]:
						furn = append(furn, text)
						furnKind = append(furnKind, d.Kind)
					case bodyKinds[d.Kind]:
						gold = append(gold, text)
					}
				}
				s := &pdfSession{cfg: pdfium.Config{CacheDir: cache, MemoryMiB: 1024}, data: data, name: name}
				if err := s.start(); err != nil {
					continue
				}
				p, err := s.readPage(1)
				s.close()
				switch {
				case err != nil:
					r.Skipped = err.Error()
				case p.Chars == 0:
					r.Skipped = "no text layer"
				case len(p.Unreliable) > 0:
					r.Skipped = strings.Join(p.Unreliable, ",")
				}
				if r.Skipped == "" {
					engine, _ := pdfText(p.chars)
					var body, apart strings.Builder
					var found []pdfPart
					runes := []rune(p.Text)
					for _, pt := range p.parts {
						switch pt.Kind {
						case partBody:
							body.WriteString(string(runes[pt.Start:pt.End]))
						case partHeader, partFooter, partPageNum:
							apart.WriteString(string(runes[pt.Start:pt.End]) + " ")
						case partTable:
							r.Tables++
							found = append(found, pt)
						}
					}
					g := stripMD(strings.Join(gold, " "))
					r.Engine, r.Laid, r.Tree = orderSim(g, stripMD(engine)), orderSim(g, stripMD(body.String())), p.tree
					sep := stripMD(apart.String())
					r.GoldTabs = len(goldTabs)
					var words []float64
					for _, g := range goldTabs {
						best := 0.0
						for _, pt := range found {
							if pt.Rows == g.rows && pt.Cols == g.cols {
								r.TabShape++
								break
							}
						}
						for _, pt := range found {
							best = max(best, wordsIn(stripMD(g.text), stripMD(string(runes[pt.Start:pt.End]))))
						}
						words = append(words, best)
					}
					r.TabWords = mean(words)
					r.Marked = len(strings.Fields(sep))
					r.MarkedOK = int(wordsIn(sep, stripMD(strings.Join(furn, " ")))*float64(r.Marked) + 0.5)
					r.Kinds = map[string][2]int{}
					for fi, f := range furn {
						f = stripMD(f)
						k := r.Kinds[furnKind[fi]]
						k[0]++
						r.Furniture += len([]rune(f))
						if wordsIn(f, sep) >= 0.8 {
							r.KeptOut += len([]rune(f))
							k[1]++
						}
						r.Kinds[furnKind[fi]] = k
					}
				}
				mu.Lock()
				rows = append(rows, r)
				mu.Unlock()
			}
		}()
	}
	for i := range pages {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	sort.Slice(rows, func(a, b int) bool { return rows[a].Page < rows[b].Page })
	f, err := os.Create(filepath.Join(out, "omnidocbench.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	groups := map[string][2][]float64{}
	byKind := map[string][2]int{}
	furn, kept, skipped, tree, tables, marked, markedOK := 0, 0, 0, 0, 0, 0, 0
	goldTabs, sameShape, tabPages := 0, 0, 0
	var tabWords []float64
	for _, r := range rows {
		enc.Encode(r)
		if r.Skipped != "" {
			skipped++
			continue
		}
		for _, k := range []string{"all", r.Layout, r.Source} {
			g := groups[k]
			g[0], g[1] = append(g[0], r.Engine), append(g[1], r.Laid)
			groups[k] = g
		}
		furn, kept = furn+r.Furniture, kept+r.KeptOut
		marked, markedOK = marked+r.Marked, markedOK+r.MarkedOK
		goldTabs, sameShape = goldTabs+r.GoldTabs, sameShape+r.TabShape
		if r.GoldTabs > 0 {
			tabPages++
			tabWords = append(tabWords, r.TabWords)
		}
		for k, v := range r.Kinds {
			b := byKind[k]
			byKind[k] = [2]int{b[0] + v[0], b[1] + v[1]}
		}
		if r.Tree {
			tree++
		}
		tables += r.Tables
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		g := groups[k]
		t.Logf("%-22s %3d pages: engine mean %.3f median %.3f; layout mean %.3f median %.3f", k, len(g[0]), mean(g[0]), median(g[0]), mean(g[1]), median(g[1]))
	}
	t.Logf("%d pages skipped (no text layer or unreliable); %d tree pages; %d tables; furniture kept out of the body: %d of %d runes (%.0f%%)",
		skipped, tree, tables, kept, furn, 100*float64(kept)/float64(max(furn, 1)))
	t.Logf("annotated tables: %d on %d pages; the layout found one of the same rows and columns for %d; of their cells' words, a median %.0f%% are in a table it found (mean %.0f%%)",
		goldTabs, tabPages, sameShape, 100*median(tabWords), 100*mean(tabWords))
	t.Logf("of the words the layout set apart as furniture, %d of %d (%.0f%%) are the page's annotated furniture", markedOK, marked, 100*float64(markedOK)/float64(max(marked, 1)))
	for _, k := range []string{"header", "footer", "page_number"} {
		t.Logf("%s: %d of %d kept out of the body", k, byKind[k][1], byKind[k][0])
	}
}

// wordsIn is the share of a's words that are among b's.
func wordsIn(a, b string) float64 {
	have := map[string]int{}
	for _, w := range strings.Fields(b) {
		have[w]++
	}
	words := strings.Fields(a)
	if len(words) == 0 {
		return 0
	}
	n := 0
	for _, w := range words {
		if have[w] > 0 {
			have[w]--
			n++
		}
	}
	return float64(n) / float64(len(words))
}
