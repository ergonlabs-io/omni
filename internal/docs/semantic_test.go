package docs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Run the actual worker entry point on synthetic packages as well as through
// the sandbox below, so comparison coverage doesn't disappear on nested hosts.
func workerDiff(t *testing.T, name string, a, b []byte, limit int) *docs.SemanticDiff {
	t.Helper()
	dir := t.TempDir()
	req := docs.Request{Op: docs.OpDiff, Input: filepath.Join(dir, "after"+filepath.Ext(name)), MaxDiffBytes: limit, DiffDeleted: b == nil}
	if a != nil {
		req.Before = put(t, dir, "before"+filepath.Ext(name), a)
	}
	if b != nil {
		put(t, dir, "after"+filepath.Ext(name), b)
	}
	job, _ := json.Marshal(map[string]any{"request": req, "format": strings.TrimPrefix(filepath.Ext(name), "."), "dir": dir})
	var out bytes.Buffer
	if code := docs.Worker(bytes.NewReader(job), &out); code != 0 {
		t.Fatalf("worker exit %d", code)
	}
	var reply struct {
		Result *docs.Result
		Error  *docs.Error
	}
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Error != nil {
		t.Fatal(reply.Error)
	}
	if reply.Result == nil || reply.Result.Diff == nil {
		t.Fatalf("no diff: %s", out.String())
	}
	return reply.Result.Diff
}
func hasDiff(t *testing.T, d *docs.SemanticDiff, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(d.Patch, w) {
			t.Errorf("missing %q in:\n%s", w, d.Patch)
		}
	}
}
func TestSemanticWordChangesAndStories(t *testing.T) {
	body := wp(wr("", "Old paragraph")) + wp(wr("", "Removed paragraph"))
	a := docxWith(body, "", `<w:comment w:id="1" w:author="Reviewer">`+wp(wr("", "Old comment"))+`</w:comment>`)
	a = a.set("word/_rels/document.xml.rels", rels(rel("rId3", "comments", "comments.xml"), rel("h", "header", "header1.xml"), rel("f", "footnotes", "footnotes.xml")))
	a = a.set("word/header1.xml", []byte(`<w:hdr `+nsW+`>`+wp(wr("", "Old header"))+`</w:hdr>`))
	a = a.set("word/footnotes.xml", []byte(`<w:footnotes `+nsW+`><w:footnote w:id="1">`+wp(wr("", "Old footnote"))+`</w:footnote></w:footnotes>`))
	b := append(pkg(nil), a...)
	b = b.set("word/document.xml", []byte(`<w:document `+nsW+`><w:body>`+wp(wr("", "New paragraph"))+`<w:tbl><w:tr><w:tc>`+wp(wr("", "Added table cell"))+`</w:tc></w:tr></w:tbl>`+wp(wr(`<w:vanish/>`, "hidden run"))+`</w:body></w:document>`))
	for _, part := range []string{"word/header1.xml", "word/footnotes.xml", "word/comments.xml"} {
		b = b.set(part, bytes.ReplaceAll(b.get(part), []byte("Old"), []byte("New")))
	}
	d := workerDiff(t, "a.docx", a.zip(t), b.zip(t), 0)
	hasDiff(t, d, "- p1 Old paragraph", "+ p1 New paragraph", "Removed paragraph", "table 1 row 1 cell 1", "Added table cell", `[hidden: hidden text] "hidden run"`, "header1.p1", "footnotes.p1", "comment1", "Old comment", "New comment")
	for _, c := range d.Changes {
		for _, p := range []*docs.DiffItem{c.Before, c.After} {
			if p != nil && p.Page == 0 && p.PageNote == "" {
				t.Errorf("no page status: %+v", p)
			}
		}
	}
}
func TestSemanticWorkbookCellsRenameAndMembership(t *testing.T) {
	a := richXlsx()
	b := append(pkg(nil), a...)
	b = b.set("xl/workbook.xml", bytes.Replace(a.get("xl/workbook.xml"), []byte(`name="Inputs"`), []byte(`name="Renamed"`), 1))
	b = b.set("xl/worksheets/sheet1.xml", bytes.Replace(a.get("xl/worksheets/sheet1.xml"), []byte(`<f>SUM(B1:B3)</f><v>60</v>`), []byte(`<f>B1*9</f><v>90</v>`), 1))
	d := workerDiff(t, "a.xlsx", a.zip(t), b.zip(t), 0)
	hasDiff(t, d, "renamed sheet", "Inputs!4:4", "Renamed!4:4", "=SUM(B1:B3) → 60", "=B1*9 → 90")
	changed := 0
	for _, c := range d.Changes {
		if c.Kind == "changed cell" {
			changed++
			if c.Before.Cell != "B4" || c.After.Cell != "B4" || c.Before.Sheet != "Inputs" || c.After.Sheet != "Renamed" {
				t.Errorf("cell: %+v", c)
			}
		}
	}
	if changed != 1 {
		t.Errorf("%d cells changed: %s", changed, d.Patch)
	}
	// Removing one sheet and adding another reports membership, not a rename,
	// because its package identity is different.
	c := append(pkg(nil), a...)
	xml := string(c.get("xl/workbook.xml"))
	xml = strings.Replace(xml, `<sheet name="Notes" sheetId="2" r:id="rId2"/>`, `<sheet name="New" sheetId="3" r:id="rId3"/>`, 1)
	c = c.set("xl/workbook.xml", []byte(xml)).set("xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "worksheets/sheet1.xml"), rel("rId3", "worksheet", "worksheets/new.xml")))
	c = c.set("xl/worksheets/new.xml", []byte(`<worksheet xmlns="`+nsS+`"><sheetData/></worksheet>`))
	hasDiff(t, workerDiff(t, "a.xlsx", a.zip(t), c.zip(t), 0), "removed sheet", "added sheet", "Notes", "New")
}
func TestSemanticDeckMoveShapeAndSpeakerNotes(t *testing.T) {
	a := richPptx()
	a = a.set("ppt/slides/_rels/slide1.xml.rels", rels(rel("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"), rel("notes", "notesSlide", "../notesSlides/notesSlide1.xml")))
	notes := `<p:notes xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree><p:sp><p:nvSpPr><p:nvPr><p:ph type="body"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>Old note</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:notes>`
	a = a.set("ppt/notesSlides/notesSlide1.xml", []byte(notes))
	b := append(pkg(nil), a...)
	xml := string(a.get("ppt/presentation.xml"))
	start, end := strings.Index(xml, "<p:sldIdLst>"), strings.Index(xml, "</p:sldIdLst>")
	list := xml[start+len("<p:sldIdLst>") : end]
	cut := strings.Index(list, "/>") + 2
	b = b.set("ppt/presentation.xml", []byte(xml[:start+len("<p:sldIdLst>")]+list[cut:]+list[:cut]+xml[end:]))
	b = b.set("ppt/notesSlides/notesSlide1.xml", []byte(strings.Replace(notes, "Old note", "New note", 1)))
	b = b.set("ppt/slides/slide1.xml", bytes.Replace(a.get("ppt/slides/slide1.xml"), []byte("Opening"), []byte("Changed title"), 1))
	d := workerDiff(t, "a.pptx", a.zip(t), b.zip(t), 0)
	hasDiff(t, d, "moved slide", "before slide 1", "after slide 3", "s1.notes", "s3.notes", `[speaker notes] "Old note"`, `[speaker notes] "New note"`, "changed shape", "Changed title")
	for _, c := range d.Changes {
		for _, p := range []*docs.DiffItem{c.Before, c.After} {
			if p != nil && p.Slide < 1 {
				t.Errorf("no slide: %+v", p)
			}
		}
	}
	hasDiff(t, workerDiff(t, "a.pptx", nil, a.zip(t), 0), "added slide")
	hasDiff(t, workerDiff(t, "a.pptx", a.zip(t), nil, 0), "removed slide")
}
func TestSemanticDiffCountsOmissionsAndLargeComparisons(t *testing.T) {
	var a, b strings.Builder
	for i := 0; i < 2200; i++ {
		a.WriteString(wp(wr("", fmt.Sprintf("old %d", i))))
		b.WriteString(wp(wr(`<w:vanish/>`, fmt.Sprintf("new %d", i))))
	}
	d := workerDiff(t, "a.docx", docxWith(a.String(), "", "").zip(t), docxWith(b.String(), "", "").zip(t), 2048)
	if d.Total != 2200 || d.Omitted != d.Total-len(d.Changes) || d.Omitted < 1 || len(d.Patch) > 2048 {
		t.Fatalf("counts: total=%d omitted=%d kept=%d bytes=%d", d.Total, d.Omitted, len(d.Changes), len(d.Patch))
	}
	hasDiff(t, d, fmt.Sprintf("%d changes omitted", d.Omitted))
}
func TestSemanticDiffChecksBothPackages(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "echo")
	after := r.write(t, "after.docx", docxParts().zip(t))
	bad := r.write(t, "bad.docx", withDoctype("docx", docxParts(), `<!ENTITY x "hostile">`, "&x;").zip(t))
	_, err := do(t, c, docs.Request{Op: docs.OpDiff, Before: bad, Input: after})
	if !docs.IsKind(err, docs.Refused) {
		t.Fatalf("unchecked before: %v", err)
	}
}
func TestDocDiffOnATurnThroughCheckpoints(t *testing.T) {
	sr := newServiceRig(t)
	store, err := checkpoint.Open(checkpoint.Options{Dir: filepath.Join(sr.r.omniHome, "checkpoints"), Root: sr.r.project,
		Downloaded: docs.DownloadedFile,
		DocumentDiff: func(ctx context.Context, path string, a, b []byte, limit int) (string, int, int, int, error) {
			d := workerDiff(t, path, a, b, limit)
			return d.Patch, d.Added, d.Removed, d.Omitted, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	turn := event.TurnID("turn_synthetic")
	put(t, sr.r.project, "report.docx", docxWith(wp(wr("", "Before")), "", "").zip(t))
	if err := store.Before(context.Background(), turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	put(t, sr.r.project, "report.docx", docxWith(wp(wr("", "After")), "", "").zip(t))
	if err := store.After(context.Background(), turn, "call_1"); err != nil {
		t.Fatal(err)
	}
	// Later working-tree text must not enter the checkpoint comparison.
	put(t, sr.r.project, "report.docx", docxWith(wp(wr("", "Someone else's later edit")), "", "").zip(t))
	sr.svc.TurnDiff = reviewOf(store)
	req := docwire.CLIRequest{Verb: "diff", Turn: string(turn)}
	env := sr.s.env()
	env.Turn = turn
	env.Secrets = tools.NewSecrets(nil)
	req.Turn = "current"
	reply := sr.svc.Handle(context.Background(), req, env)
	if reply.Exit != docwire.ExitFound || !strings.Contains(reply.Stdout, "- p1 Before") || !strings.Contains(reply.Stdout, "+ p1 After") || strings.Contains(reply.Stdout, "Someone else") {
		t.Fatalf("turn: %d %s %s", reply.Exit, reply.Stdout, reply.Error)
	}
	// The person's own document, changed by this session, which has fetched nothing.
	if got := sr.s.sources(); len(got) != 0 {
		t.Fatalf("a turn diff of the person's own document tainted: %v", got)
	}
	// With --json the changes are in an object, which can take more fields.
	req.JSON = true
	reply = sr.svc.Handle(context.Background(), req, env)
	if got := answered(t, "diff --turn", reply, "diff"); reply.Exit != docwire.ExitFound || len(got["changes"].([]any)) != 1 {
		t.Fatalf("turn, as JSON: %d %s", reply.Exit, reply.Stdout)
	}
	req.JSON = false
	// Once the session has fetched something, the change it made since might be what
	// it fetched, so the diff taints, and shows nothing if that can't be recorded.
	sr.svc.Fetched = func(context.Context, time.Time) (bool, error) { return true, nil }
	sr.s.failMarks = true
	reply = sr.svc.Handle(context.Background(), req, env)
	if reply.Stdout != "" || reply.Exit != docwire.ExitFailed {
		t.Fatalf("shown after failed taint: %+v", reply)
	}
}

func TestSemanticSnapshotsThroughSandbox(t *testing.T) {
	r := newRig(t)
	c := r.client(t, "echo")
	d, err := c.DiffSnapshots(context.Background(), "synthetic.docx", docxWith(wp(wr("", "Before")), "", "").zip(t), docxWith(wp(wr("", "After")), "", "").zip(t), 4096)
	if docs.IsKind(err, docs.Unavailable) && strings.Contains(err.Error(), "sandbox") {
		t.Skipf("sandbox unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	hasDiff(t, d, "Before", "After")
}

func TestSemanticWordPagesRealEngine(t *testing.T) {
	r := newRig(t)
	c := realClient(t, r)
	a := docxWith(wp(wr("", "First page"))+`<w:p><w:r><w:br w:type="page"/></w:r></w:p>`+wp(wr("", "Old second page")), "", "")
	b := append(pkg(nil), a...)
	b = b.set("word/document.xml", bytes.Replace(a.get("word/document.xml"), []byte("Old second page"), []byte("New second page"), 1))
	res, err := do(t, c, docs.Request{Op: docs.OpDiff, Before: r.write(t, "before.docx", a.zip(t)), Input: r.write(t, "after.docx", b.zip(t))})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diff.Changes) != 1 || res.Diff.Changes[0].Before.Page != 2 || res.Diff.Changes[0].After.Page != 2 {
		t.Fatalf("page map: %+v", res.Diff)
	}
}

// Exercise the new engine operation independently on a trusted synthetic file,
// even when the host cannot nest the worker's OS sandbox. Existing sandbox
// tests separately prove containment; this verifies the pinned API and fonts.
func TestSemanticPageMapPinnedEngineOperation(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", "dist", "document-engine", documentengine.Platform()))
	if err != nil {
		t.Fatal(err)
	}
	node := filepath.Join(root, documentengine.NodePath)
	if _, err := os.Stat(node); err != nil {
		t.Skip("no unpacked pinned engine")
	}
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "node_modules"), filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	script := put(t, dir, "engine.mjs", docs.EngineScript)
	data := docxWith(wp(wr("", "First page"))+`<w:p><w:r><w:br w:type="page"/></w:r></w:p>`+wp(wr("", "Second page")), "", "").zip(t)
	file := put(t, dir, "synthetic.docx", data)
	cmd := exec.Command(node, script)
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir}
	cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"op":"diff_locations","format":"docx","input":%q}`, file))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("engine: %v %s", err, out)
	}
	var reply struct {
		OK        bool
		Code      string
		Locations []struct {
			Text  string
			Pages []int
		}
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		t.Fatalf("reply: %v %s", err, out)
	}
	if !reply.OK {
		t.Fatalf("engine refused: %s", out)
	}
	found := false
	for _, l := range reply.Locations {
		if l.Text == "Second page" && len(l.Pages) > 0 && l.Pages[0] == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("no second page: %s", out)
	}
	// Then verify the worker maps those pages back to omni's own pN anchors.
	work := t.TempDir()
	before := put(t, work, "before.docx", data)
	after := put(t, work, "after.docx", docxWith(wp(wr("", "First page"))+`<w:p><w:r><w:br w:type="page"/></w:r></w:p>`+wp(wr("", "Changed second page")), "", "").zip(t))
	job, _ := json.Marshal(map[string]any{"request": docs.Request{Op: docs.OpDiff, Before: before, Input: after}, "format": "docx", "dir": work, "engine": []string{node, script}, "env": []string{"HOME=" + work, "TMPDIR=" + work}})
	var answer bytes.Buffer
	docs.Worker(bytes.NewReader(job), &answer)
	var compared struct {
		Result *docs.Result
		Error  *docs.Error
	}
	if err := json.Unmarshal(answer.Bytes(), &compared); err != nil {
		t.Fatal(err)
	}
	if compared.Error != nil || compared.Result == nil {
		t.Fatalf("worker: %s", answer.String())
	}
	d := compared.Result.Diff
	if len(d.Changes) != 1 || d.Changes[0].Before.Anchor != "p3" || d.Changes[0].Before.Page != 2 || d.Changes[0].After.Page != 2 {
		t.Fatalf("worker pages: %s", answer.String())
	}
}

func TestSemanticCellValueTypeAndHiddenLabels(t *testing.T) {
	a := xlsxWith([]xlSheet{{"Numbers", "hidden", `<sheetData><row r="1" hidden="1"><c r="A1"><v>1</v></c><c r="B1"><f>A1*2</f><v>2</v></c></row></sheetData>`}}, "", "")
	b := append(pkg(nil), a...)
	b = b.set("xl/worksheets/sheet1.xml", bytes.Replace(a.get("xl/worksheets/sheet1.xml"), []byte(`<c r="A1"><v>1</v></c>`), []byte(`<c r="A1" t="inlineStr"><is><t>1</t></is></c>`), 1))
	b = b.set("xl/worksheets/sheet1.xml", bytes.Replace(b.get("xl/worksheets/sheet1.xml"), []byte(`<v>2</v>`), []byte(`<v>3</v>`), 1))
	d := workerDiff(t, "a.xlsx", a.zip(t), b.zip(t), 0)
	if d.Total != 2 {
		t.Fatalf("type/value changes: %s", d.Patch)
	}
	for _, c := range d.Changes {
		for _, p := range []*docs.DiffItem{c.Before, c.After} {
			if p != nil && len(p.Labels) != 2 {
				t.Errorf("scalar hidden labels missing: %+v", p)
			}
		}
	}
	hasDiff(t, d, "value type: number", "value type: text", docs.LabelSheet, docs.LabelRow, "=A1*2 → 2", "=A1*2 → 3")
}
