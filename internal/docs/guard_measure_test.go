package docs_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
)

// TestMeasureTheGuard times the guard's check of each document, with the real
// engine, as a turn that changed it would. With OMNI_DOC_CORPUS set it checks
// every document there (DOC-01's corpus, kept outside the repository) against
// itself; with OMNI_DOC_MEASURE_GUARD=1 it checks documents made here at the
// corpus's sizes. Otherwise it skips: it is a measurement, not a test.
func TestMeasureTheGuard(t *testing.T) {
	corpus := os.Getenv("OMNI_DOC_CORPUS")
	if corpus == "" && os.Getenv("OMNI_DOC_MEASURE_GUARD") == "" {
		t.Skip("set OMNI_DOC_CORPUS, or OMNI_DOC_MEASURE_GUARD=1, to time the guard")
	}
	r := newRig(t)
	c := realClient(t, r)
	type doc struct {
		name, ext string
		data      []byte
	}
	var set []doc
	if corpus != "" {
		filepath.WalkDir(corpus, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if _, ok := docs.FormatOf(p); ok {
					if data, err := os.ReadFile(p); err == nil {
						set = append(set, doc{strings.TrimPrefix(p, corpus), filepath.Ext(p), data})
					}
				}
			}
			return nil
		})
	} else {
		for _, n := range []int{100, 1000, 10000, 50000} {
			set = append(set, doc{fmt.Sprintf("workbook, %d formulas", n), ".xlsx", formulaBook(t, n)})
		}
		for _, n := range []int{1, 12, 40} {
			set = append(set, doc{fmt.Sprintf("Word, %d pages", n), ".docx", wordPages(t, n)})
		}
		for _, n := range []int{2, 20, 60} {
			set = append(set, doc{fmt.Sprintf("deck, %d slides", n), ".pptx", deckSlides(t, n)})
		}
	}
	// The first call stages the engine; it isn't a turn's cost.
	guardCheck(t, c, r.write(t, "warm.docx", base("docx").zip(t)), "")
	byFormat := map[string][]time.Duration{}
	for i, d := range set {
		format, _ := docs.FormatOf(d.ext)
		name := fmt.Sprintf("m%d%s", i, d.ext)
		after := r.write(t, name, d.data)
		prior := before(t, name, d.data)
		start := time.Now()
		res, err := do(t, c, docs.Request{Op: docs.OpCheck, Input: after, Before: prior})
		took := time.Since(start)
		if err != nil {
			t.Logf("%s: %v", d.name, err)
			continue
		}
		byFormat[string(format)] = append(byFormat[string(format)], took)
		var kinds []string
		for _, f := range res.Check.Findings {
			kinds = append(kinds, string(f.Kind))
		}
		t.Logf("%-28s %6.2f s  peak %4d MiB  formulas %6d  %s", d.name, took.Seconds(), res.PeakRSS>>20, res.Check.Formulas, strings.Join(kinds, ","))
	}
	for format, ds := range byFormat {
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		t.Logf("%s: %d files, median %s, max %s", format, len(ds), ds[len(ds)/2].Round(10*time.Millisecond), ds[len(ds)-1].Round(10*time.Millisecond))
	}
}

// formulaBook is a workbook of n inputs and n formulas over them, each with the
// value Excel would have saved.
func formulaBook(t *testing.T, n int) []byte {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<row r="%d"><c r="A%d"><v>%d</v></c><c r="B%d"><f>A%d*2+SUM(A1:A%d)</f><v>%d</v></c></row>`, i, i, i, i, i, i%50+1, 2*i+(i%50+1)*(i%50+2)/2)
	}
	p := xlsxParts().set("xl/worksheets/sheet1.xml", []byte(xmlHead+`<worksheet `+sheetNS+`><sheetData>`+b.String()+`</sheetData></worksheet>`))
	return p.zip(t)
}

func wordPages(t *testing.T, pages int) []byte {
	p := base("docx")
	var body strings.Builder
	for i := range pages {
		if i > 0 {
			body.WriteString(`<w:p><w:r><w:br w:type="page"/></w:r></w:p>`)
		}
		for range 30 {
			body.WriteString(`<w:p><w:r><w:t>` + strings.Repeat("Lorem ipsum dolor sit amet, consectetur adipiscing elit. ", 4) + `</w:t></w:r></w:p>`)
		}
	}
	doc := strings.Replace(string(p.get("word/document.xml")), "<w:sectPr", body.String()+"<w:sectPr", 1)
	return p.set("word/document.xml", []byte(doc)).zip(t)
}

func deckSlides(t *testing.T, n int) []byte {
	p := pptxParts()
	slide := p.get("ppt/slides/slide1.xml")
	slideRels := p.get("ppt/slides/_rels/slide1.xml.rels")
	ct := string(p.get("[Content_Types].xml"))
	pres := string(p.get("ppt/presentation.xml"))
	prels := string(p.get("ppt/_rels/presentation.xml.rels"))
	var ids, rs strings.Builder
	for i := 3; i <= n; i++ {
		name := fmt.Sprintf("ppt/slides/slide%d.xml", i)
		p = p.set(name, slide).set(fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", i), slideRels)
		ct = strings.Replace(ct, "</Types>", fmt.Sprintf(`<Override PartName="/%s" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/></Types>`, name), 1)
		fmt.Fprintf(&ids, `<p:sldId id="%d" r:id="rS%d"/>`, 300+i, i)
		rs.WriteString(rel(fmt.Sprintf("rS%d", i), "slide", fmt.Sprintf("slides/slide%d.xml", i)))
	}
	pres = strings.Replace(pres, "</p:sldIdLst>", ids.String()+"</p:sldIdLst>", 1)
	prels = strings.Replace(prels, "</Relationships>", rs.String()+"</Relationships>", 1)
	return p.set("[Content_Types].xml", []byte(ct)).set("ppt/presentation.xml", []byte(pres)).set("ppt/_rels/presentation.xml.rels", []byte(prels)).zip(t)
}
