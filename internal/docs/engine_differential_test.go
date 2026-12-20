package docs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
)

// The workbook operations and the docx/pptx page renders run on the
// raw packages; these compare them, through the whole Go pipeline, with the same
// requests on the agents-only engine kept in testdata/engine_agents.mjs.
//
// They skip when no document engine bundle is installed, so a plain local make check
// runs none of them; CI sets OMNI_REQUIRE_BUNDLES=1, which makes a missing bundle a
// failure. Run them here with OMNI_REQUIRE_BUNDLES=1 go test ./internal/docs/. What
// each saves and each PNG must match byte for byte; pixels are compared as well, to
// say where a PNG differs.

var agentsOnce sync.Map

// agentsEngine makes the staged engine run testdata/engine_agents.mjs, the document
// engine as it was when every format went through @betteroffice/agents, in place of
// the production script. It is the reference the ported paths are compared against.
func agentsEngine(o docs.Options) docs.Options {
	return docs.WithEngine(o, func(staged, call string) ([]string, []string) {
		if staged == "" {
			return nil, nil // a call that needs no engine
		}
		once, _ := agentsOnce.LoadOrStore(staged, new(sync.Once))
		once.(*sync.Once).Do(func() {
			data, err := os.ReadFile(filepath.Join("testdata", "engine_agents.mjs"))
			if err != nil {
				panic(err)
			}
			if err := os.WriteFile(filepath.Join(staged, "omni-agents-engine.mjs"), data, 0o444); err != nil {
				panic(err)
			}
		})
		argv := []string{
			filepath.Join(staged, filepath.FromSlash(documentengine.NodePath)),
			"--permission", "--allow-fs-read=" + staged, "--allow-fs-read=" + call,
			"--allow-fs-write=" + filepath.Join(call, "out"), "--allow-addons",
			"--max-old-space-size=" + strconv.Itoa(1024), "--disallow-code-generation-from-strings", "--no-experimental-fetch",
			filepath.Join(staged, "omni-agents-engine.mjs"),
		}
		return argv, []string{"HOME=" + filepath.Join(call, "home"), "TMPDIR=" + filepath.Join(call, "tmp"), "LANG=C.UTF-8", "TZ=UTC"}
	})
}

// TestWorkbookMatchesTheAgentsEngine runs workbook requests through the agents-only engine
// and through the production one, and compares what each says: the replies, the errors,
// and what each saved, read back by agents as it is.
func TestWorkbookMatchesTheAgentsEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	ported := realClient(t, r)
	b := installEngine(t, filepath.Join(r.omniHome, "servers"))
	cur := docs.New(agentsEngine(docs.Options{Engine: b, Home: r.home, OmniHome: r.omniHome, Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRW}} }}))
	t.Cleanup(func() { cur.Close() })
	ctx := context.Background()

	type outcome struct {
		Err    string `json:"err,omitempty"`
		Result any    `json:"result,omitempty"`
		saved  []byte
		took   time.Duration
	}
	run := func(c *docs.Client, req docs.Request) outcome {
		if req.Op == docs.OpEdit && req.Hash == "" {
			req.Hash = fileHash(t, req.Input)
		}
		start := time.Now()
		res, err := c.Do(ctx, req)
		o := outcome{took: time.Since(start)}
		if err != nil {
			var e *docs.Error
			if errors.As(err, &e) {
				o.Err = fmt.Sprintf("%s %s: %s", e.Kind, e.Code, e.Sentence)
			} else {
				o.Err = err.Error()
			}
			return o
		}
		o.Result = map[string]any{"sheets": res.Sheets, "cells": res.Cells, "applied": res.Applied, "truncated": res.Truncated, "check": res.Check}
		if res.Saved != "" {
			o.saved = mustRead(t, res.Saved)
		}
		return o
	}
	// What a workbook holds, as the engine as it is reads it back.
	contents := func(c *docs.Client, name string, data []byte) string {
		path := r.write(t, name, data)
		res, err := c.Do(ctx, docs.Request{Op: docs.OpRead, Input: path})
		if err != nil {
			return "unreadable: " + err.Error()
		}
		var b strings.Builder
		for _, sh := range res.Sheets {
			fmt.Fprintf(&b, "%s %s\n", sh.Name, sh.Range)
			if sh.Range == "" {
				continue
			}
			cells, err := c.Do(ctx, docs.Request{Op: docs.OpRead, Input: path, Sheet: sh.Name, Range: sh.Range})
			if err != nil {
				return "cells: " + err.Error()
			}
			j, _ := json.Marshal(cells.Cells)
			b.Write(j)
		}
		return b.String()
	}

	long := lettersOf("", 1500)
	longFormula := `IF(A1="` + lettersOf("", 600) + `",1,0)`
	var many []string
	manyCells := map[string]string{}
	for i := range 30 {
		name := fmt.Sprintf("Sheet number %03d with a long name", i+1)[:31]
		many = append(many, name)
		manyCells[name+"!A1"] = "x"
		manyCells[name+"!A2"] = "=1+" + fmt.Sprint(i)
	}
	big := map[string]string{}
	for i := 1; i <= 2500; i++ {
		big[fmt.Sprintf("Sheet1!A%d", i)] = fmt.Sprint("row ", i)
	}
	pr := richWorkbook(`<row r="1"><c r="A1"><v>2</v></c><c r="B1"><v>3</v></c></row><row r="2"><c r="A2"><f>A1+B1</f><v>99</v></c><c r="B2"><f>A1*10</f></c><c r="C2"><f>NOSUCHFN(A1)</f><v>7</v></c></row>`, true)
	set := func(sheet, rng string, v [][]any) docs.Edit {
		return docs.Edit{Op: docs.SetCells, Sheet: sheet, Range: rng, Values: v}
	}
	setF := func(sheet, rng string, f [][]string) docs.Edit {
		return docs.Edit{Op: docs.SetCells, Sheet: sheet, Range: rng, Formulas: f}
	}
	wide := make([][]any, 33)
	for i := range wide {
		wide[i] = make([]any, 32)
	}

	cases := []struct {
		name string
		doc  pkg
		ext  string
		req  docs.Request
	}{
		{"read cells", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Sheet1", Range: "A1:A3"}},
		{"read a wide range of empties", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Sheet1", Range: "A1:C4"}},
		{"read no cells", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRead}},
		{"read an unknown sheet", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Nope", Range: "A1"}},
		{"read a bad range", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Sheet1", Range: "A1:ZZZZ99"}},
		{"read a range with a sheet prefix", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Sheet1", Range: "Sheet1!A1"}},
		{"read a lowercase range", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Sheet1", Range: "a1:a2"}},
		{"read 30 sheets", xlsxBook(many, manyCells), "xlsx", docs.Request{Op: docs.OpRead}},
		{"read a long cell and formula", xlsxBook([]string{"Sheet1"}, map[string]string{"Sheet1!A1": long, "Sheet1!B2": "=" + longFormula}), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Sheet1", Range: "A1:B2"}},
		{"read 2500 cells", xlsxBook([]string{"Sheet1"}, big), "xlsx", docs.Request{Op: docs.OpRead, Sheet: "Sheet1", Range: "A1:A2500"}},
		{"recalculate a cell", base("xlsx"), "xlsx", docs.Request{Op: docs.OpRecalculate, Cells: []docs.CellRange{{Sheet: "Sheet1", Range: "A3"}}}},
		{"recalculate in the last of 30 sheets", xlsxBook(many, manyCells), "xlsx", docs.Request{Op: docs.OpRecalculate, Cells: []docs.CellRange{{Sheet: many[29], Range: "A2"}}}},
		{"set values", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A2:B3", [][]any{{21, "text"}, {true, nil}})}}},
		{"set a formula", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{setF("Sheet1", "B1", [][]string{{"=A2+1"}})}}},
		{"set then recalculate", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A2", [][]any{{21}}), {Op: docs.Recalculate}}}},
		{"recalculate keeps a long formula", xlsxBook([]string{"Sheet1"}, map[string]string{"Sheet1!A1": long, "Sheet1!B2": "=" + longFormula}), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{{Op: docs.Recalculate}}}},
		{"recalculate every sheet", xlsxBook(many, manyCells), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{{Op: docs.Recalculate}}}},
		{"set on an unknown sheet", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Nope", "A1", [][]any{{1}})}}},
		{"set a bad range", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "ZZZ99999999", [][]any{{1}})}}},
		{"set with the wrong matrix", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1:B2", [][]any{{1, 2}})}}},
		{"set more than 1024 cells", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1:AF33", wide)}}},
		{"set text of 16001 characters", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1", [][]any{{strings.Repeat("x", 16001)}})}}},
		{"set text of 16000 characters", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1", [][]any{{strings.Repeat("x", 16000)}})}}},
		{"set an empty formula", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{setF("Sheet1", "A1", [][]string{{""}})}}},
		{"set a control character", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1", [][]any{{"a\x01b"}})}}},
		{"set on a protected sheet", pr, "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1", [][]any{{5}})}}},
		{"set 5 cells of 15000 characters", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1:E1", [][]any{{strings.Repeat("a", 15000), strings.Repeat("b", 15000), strings.Repeat("c", 15000), strings.Repeat("d", 15000), strings.Repeat("e", 15000)}})}}},
		{"set 5 cells of 12000 characters", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{set("Sheet1", "A1:E1", [][]any{{strings.Repeat("a", 12000), strings.Repeat("b", 12000), strings.Repeat("c", 12000), strings.Repeat("d", 12000), strings.Repeat("e", 12000)}})}}},
		{"recalculate 2500 cells", xlsxBook([]string{"Sheet1"}, big), "xlsx", docs.Request{Op: docs.OpRecalculate, Cells: []docs.CellRange{{Sheet: "Sheet1", Range: "A1:A2500"}}}},
		{"recalculate on a used range out to XFD2000", xlsxBook([]string{"Sheet1"}, map[string]string{"Sheet1!A1": "=1+1", "Sheet1!XFD2000": "x"}), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{{Op: docs.Recalculate}}}},
		{"set a bad formula", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{setF("Sheet1", "A1", [][]string{{"=SUM((("}})}}},
		{"an unsupported op", base("xlsx"), "xlsx", docs.Request{Op: docs.OpEdit, Edits: []docs.Edit{{Op: docs.DeleteSlide, Slide: 1}}}},
		{"save", base("xlsx"), "xlsx", docs.Request{Op: docs.OpSave}},
		{"check a workbook", pr, "xlsx", docs.Request{Op: docs.OpCheck}},
		{"check a plain workbook", base("xlsx"), "xlsx", docs.Request{Op: docs.OpCheck}},
		{"check 30 sheets", xlsxBook(many, manyCells), "xlsx", docs.Request{Op: docs.OpCheck}},
	}
	same, differ := 0, 0
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data := c.doc.zip(t)
			req := c.req
			req.Input = r.write(t, "case."+c.ext, data)
			a, b := run(cur, req), run(ported, req)
			ja, _ := json.Marshal(a)
			jb, _ := json.Marshal(b)
			t.Logf("agents %s, production %s", a.took.Round(time.Millisecond), b.took.Round(time.Millisecond))
			if strings.HasSuffix(c.name, "2500 cells") {
				// The agents engine stops at the end of the page that passes 2000 (a page
				// ends at 16,000 serialized characters, so the count moves with the text);
				// production stops at 2000. Both say they stopped, and agree to there.
				// A recalculate cut at the cap said nothing in agents; production says "cells".
				agentsSays := "cells"
				if strings.HasPrefix(c.name, "recalculate") {
					agentsSays = ""
				}
				// A read that failed (say, one engine timing out on a loaded machine) has no
				// result to compare: say what it said instead of panicking on the missing map.
				ra, okA := a.Result.(map[string]any)
				rb, okB := b.Result.(map[string]any)
				if !okA || !okB {
					differ++
					t.Fatalf("a read of 2500 cells failed: agents %q, production %q", a.Err, b.Err)
				}
				ca, cb := ra["cells"].([]docs.Cell), rb["cells"].([]docs.Cell)
				t.Logf("cells: %d by agents, %d by production; truncated %q / %q", len(ca), len(cb), ra["truncated"], rb["truncated"])
				if len(cb) != 2000 || ra["truncated"] != agentsSays || rb["truncated"] != "cells" || string(mustMarshal(t, ca[:2000])) != string(mustMarshal(t, cb)) {
					differ++
					t.Errorf("reads of 2500 cells disagree")
				} else {
					same++
				}
				return
			}
			if !bytes.Equal(ja, jb) {
				differ++
				t.Errorf("replies differ\n agents:     %.300s ... %s\n production: %.300s ... %s", ja, ja[max(0, len(ja)-200):], jb, jb[max(0, len(jb)-200):])
			}
			if a.saved != nil || b.saved != nil {
				ca, cb := contents(cur, "a.xlsx", a.saved), contents(cur, "b.xlsx", b.saved)
				t.Logf("saved: %d bytes by agents, %d by production; identical bytes %v", len(a.saved), len(b.saved), bytes.Equal(a.saved, b.saved))
				if !bytes.Equal(a.saved, b.saved) {
					differ++
					t.Errorf("what was saved differs byte for byte: %d bytes by agents, %d by production", len(a.saved), len(b.saved))
				}
				if ca != cb {
					differ++
					t.Errorf("what was saved differs\n agents:     %.500s\n production: %.500s", ca, cb)
				}
			}
			if !t.Failed() {
				same++
			}
		})
	}
	t.Logf("%d cases the same, %d different", same, differ)
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestRenderMatchesTheAgentsEngine renders Word documents and decks through the
// agents-only engine and through the production one on the raw packages, and compares
// page counts, sizes, warnings and the pixels.
func TestRenderMatchesTheAgentsEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	ported := realClient(t, r)
	b := installEngine(t, filepath.Join(r.omniHome, "servers"))
	cur := docs.New(agentsEngine(docs.Options{Engine: b, Home: r.home, OmniHome: r.omniHome, Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRW}} }}))
	t.Cleanup(func() { cur.Close() })
	ctx := context.Background()

	var twelve strings.Builder
	for i := range 12 {
		if i > 0 {
			twelve.WriteString(`<w:p><w:r><w:br w:type="page"/></w:r></w:p>`)
		}
		for range 30 {
			twelve.WriteString(wpara(strings.Repeat("Lorem ipsum dolor sit amet, consectetur adipiscing elit. ", 4)))
		}
	}
	var manyBoxes string
	for i := range 150 {
		manyBoxes += box(i+2, fmt.Sprintf("Box %d", i), apara(fmt.Sprintf("Shape number %d", i)))
	}
	mixed := pptxShapes(box(2, "Title", apara("A deck title")) + box(3, "Body", apara("Some body text, in two paragraphs"), apara("and a second one")) + table(4, "T", "cell one", "cell two"))
	cases := []struct {
		name string
		doc  pkg
		ext  string
		req  docs.Request
	}{
		{"docx one page", base("docx"), "docx", docs.Request{Op: docs.OpRender}},
		{"docx 12 pages", docxBody(twelve.String()), "docx", docs.Request{Op: docs.OpRender}},
		{"docx pages 3 and 5", docxBody(twelve.String()), "docx", docs.Request{Op: docs.OpRender, Pages: []int{3, 5}}},
		{"docx page beyond the end", base("docx"), "docx", docs.Request{Op: docs.OpRender, Pages: []int{40}}},
		{"docx page 0", base("docx"), "docx", docs.Request{Op: docs.OpRender, Pages: []int{0}}},
		{"docx page 100001", base("docx"), "docx", docs.Request{Op: docs.OpRender, Pages: []int{100001}}},
		{"docx with tracked changes", docxBody(`<w:p><w:r><w:t xml:space="preserve">Kept, </w:t></w:r><w:ins w:id="91" w:author="A" w:date="2026-01-01T00:00:00Z"><w:r><w:t>inserted</w:t></w:r></w:ins><w:del w:id="92" w:author="B" w:date="2026-01-02T00:00:00Z"><w:r><w:delText>deleted</w:delText></w:r></w:del></w:p>` + wpara("after")), "docx", docs.Request{Op: docs.OpRender}},
		{"docx long text", docxBody(wpara(lettersOf("", 3000)) + wpara("😀 emoji and 日本語 text")), "docx", docs.Request{Op: docs.OpRender}},
		{"pptx a slide of 150 shapes", pptxShapes(manyBoxes), "pptx", docs.Request{Op: docs.OpRender}},
		{"pptx two slides", base("pptx"), "pptx", docs.Request{Op: docs.OpRender}},
		{"pptx with a table", mixed, "pptx", docs.Request{Op: docs.OpRender}},
		{"pptx slide 2 only", base("pptx"), "pptx", docs.Request{Op: docs.OpRender, Pages: []int{2}}},
		// A slide past the end isn't compared: agents drew nothing and said nothing,
		// and production refuses it as it does a docx page (TestRealEngine).
	}
	load := func(dir, file string) image.Image {
		f, err := os.Open(filepath.Join(dir, "out", file))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		img, err := png.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := c.req
			req.Input = r.write(t, "case."+c.ext, c.doc.zip(t))
			start := time.Now()
			a, errA := cur.Do(ctx, req)
			ta := time.Since(start)
			start = time.Now()
			p, errP := ported.Do(ctx, req)
			tp := time.Since(start)
			if (errA == nil) != (errP == nil) || (errA != nil && errA.Error() != errP.Error()) {
				t.Fatalf("agents: %v; production: %v", errA, errP)
			}
			if errA != nil {
				t.Logf("both refuse: %v", errA)
				return
			}
			defer os.RemoveAll(a.Dir)
			defer os.RemoveAll(p.Dir)
			if a.PageCount != p.PageCount || len(a.Pages) != len(p.Pages) {
				t.Fatalf("pages: agents %d of %d, production %d of %d", len(a.Pages), a.PageCount, len(p.Pages), p.PageCount)
			}
			for i := range a.Pages {
				x, y := a.Pages[i], p.Pages[i]
				if x.Page != y.Page || x.Width != y.Width || x.Height != y.Height || fmt.Sprint(x.Warnings) != fmt.Sprint(y.Warnings) {
					t.Errorf("page %d: agents %dx%d %v, production %dx%d %v", x.Page, x.Width, x.Height, x.Warnings, y.Width, y.Height, y.Warnings)
					continue
				}
				ia, ib := load(a.Dir, x.File), load(p.Dir, y.File)
				differ := 0
				bnd := ia.Bounds()
				for py := bnd.Min.Y; py < bnd.Max.Y; py++ {
					for px := bnd.Min.X; px < bnd.Max.X; px++ {
						ar, ag, ab, aa := ia.At(px, py).RGBA()
						br, bg, bb, ba := ib.At(px, py).RGBA()
						if ar != br || ag != bg || ab != bb || aa != ba {
							differ++
						}
					}
				}
				same := bytes.Equal(mustRead(t, filepath.Join(a.Dir, "out", x.File)), mustRead(t, filepath.Join(p.Dir, "out", y.File)))
				if !same {
					t.Errorf("page %d: the PNG files differ byte for byte", x.Page)
				}
				t.Logf("page %d: %dx%d, %d of %d pixels differ (%.4f%%), identical files %v", x.Page, x.Width, x.Height, differ, bnd.Dx()*bnd.Dy(), 100*float64(differ)/float64(bnd.Dx()*bnd.Dy()), same)
				if differ != 0 {
					t.Errorf("page %d differs in %d pixels", x.Page, differ)
				}
			}
			t.Logf("agents %s, production %s", ta.Round(time.Millisecond), tp.Round(time.Millisecond))
		})
	}
}

// A picture that can't be decoded is a fixed sentence in the reply, never the decoder's own
// words (which can carry bytes or a path). Not a comparison with agents: its deck render
// passed the decoder's message through.
func TestRenderSaysAFixedSentenceForAnImageItCannotDecode(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	c := realClient(t, r)
	p := pptxParts()
	// Bytes the size reader refuses, so the failure is the reader's own message. (A PNG cut
	// off after its header isn't used: the canvas decoder crashes the process on one, in
	// agents' render as well, which is a follow-up.)
	png := []byte("this is not an image, and the reader says so in its own words")
	relsName := "ppt/slides/_rels/slide1.xml.rels"
	rels := p.get(relsName)
	if rels == nil {
		rels = []byte(xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"></Relationships>`)
	}
	rels = bytes.Replace(rels, []byte("</Relationships>"), []byte(`<Relationship Id="rIdImg" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="../media/image1.png"/></Relationships>`), 1)
	pic := `<p:pic><p:nvPicPr><p:cNvPr id="98" name="pic"/><p:cNvPicPr/><p:nvPr/></p:nvPicPr><p:blipFill><a:blip r:embed="rIdImg"/><a:stretch><a:fillRect/></a:stretch></p:blipFill>` +
		`<p:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="914400" cy="914400"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr></p:pic>`
	p = p.set(relsName, rels).set("ppt/media/image1.png", png)
	p = p.set("ppt/slides/slide1.xml", bytes.Replace(p.get("ppt/slides/slide1.xml"), []byte("</p:spTree>"), []byte(pic+"</p:spTree>"), 1))
	if ct := string(p.get("[Content_Types].xml")); !strings.Contains(ct, `Extension="png"`) {
		p = p.set("[Content_Types].xml", []byte(strings.Replace(ct, "</Types>", `<Default Extension="png" ContentType="image/png"/></Types>`, 1)))
	}
	res, err := c.Do(context.Background(), docs.Request{Op: docs.OpRender, Input: r.write(t, "pic.pptx", p.zip(t)), Pages: []int{1}})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(res.Dir)
	if len(res.Pages) != 1 {
		t.Fatalf("pages %+v", res.Pages)
	}
	want := []string{"Preview uses the presentation engine and bundled substitute fonts.", "Image could not be decoded.", "Shadow effects are omitted in server previews."}
	if fmt.Sprint(res.Pages[0].Warnings) != fmt.Sprint(want) {
		t.Fatalf("warnings %q, want %q", res.Pages[0].Warnings, want)
	}
}
