package docs_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
)

// engineArchive is the built document engine for this platform, which `make
// document-engine` leaves in dist. Without one these tests skip: they are what
// shows the real engines behind the interface, in the real sandbox.
func engineArchive(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("OMNI_DOCUMENT_ENGINE_ARCHIVE"); p != "" {
		return p
	}
	p := filepath.Join("..", "..", "dist", "document-engine", "document-engine-"+documentengine.Platform()+".tar.gz")
	if _, err := os.Stat(p); err != nil {
		// CI builds the engine and sets this, so a missing one fails there.
		if os.Getenv("OMNI_REQUIRE_BUNDLES") == "1" {
			t.Fatalf("no document engine built for %s, and OMNI_REQUIRE_BUNDLES is set: %v", documentengine.Platform(), err)
		}
		t.Skipf("no document engine built for %s: run make document-engine", documentengine.Platform())
	}
	return p
}

// installEngine installs the engine and the Node runtime it runs on in an omni home's
// servers, from the archives beside engineArchive, as a release's first start does:
// each checked against its pinned archive hash, then its manifest.
func installEngine(t *testing.T, servers string) documentengine.Bundle {
	t.Helper()
	archive := engineArchive(t)
	b, err := documentengine.ForThisBuild(servers)
	if err != nil {
		if os.Getenv("OMNI_REQUIRE_BUNDLES") == "1" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	start := time.Now()
	var logged []string
	item := bundles.Item{Name: "document engine", Word: "documents", Bundle: b.Shared()}
	bundles.Settle([]bundles.Item{item}, filepath.Dir(archive), start, func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
	if err := b.Verify(); err != nil {
		t.Fatalf("%v: %q", err, logged)
	}
	t.Logf("installed the engine in %s", time.Since(start).Round(time.Millisecond))
	return b
}

// realClient installs the engine in the rig's omni home and returns a client on it.
func realClient(t *testing.T, r *rig) *docs.Client {
	t.Helper()
	b := installEngine(t, filepath.Join(r.omniHome, "servers"))
	c := docs.New(docs.Options{
		Engine: b, Home: r.home, OmniHome: r.omniHome,
		Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRW}} },
	})
	t.Cleanup(func() { c.Close() })
	return c
}

// selfAsWorker makes this test binary the worker: Self defaults to the running
// program, which here is the test binary, and TestMain runs Worker for docs.Arg.
func TestRealEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	c := realClient(t, r)
	ctx := context.Background()
	run := func(t *testing.T, req docs.Request) *docs.Result {
		t.Helper()
		if req.Op == docs.OpEdit && req.Hash == "" {
			req.Hash = fileHash(t, req.Input)
		}
		start := time.Now()
		res, err := do(t, c, req)
		if err != nil {
			var e *docs.Error
			errors.As(err, &e)
			t.Fatalf("%s %s: %v (code %q)", req.Op, filepath.Base(req.Input), err, e.Code)
		}
		t.Logf("%s %s: %s, peak RSS %d MiB", req.Op, filepath.Base(req.Input), time.Since(start).Round(time.Millisecond), res.PeakRSS>>20)
		return res
	}
	// The first call stages the engine; time it apart from the calls after.
	start := time.Now()
	run(t, docs.Request{Op: docs.OpRead, Input: r.write(t, "warm.docx", base("docx").zip(t))})
	t.Logf("first call, with staging: %s", time.Since(start).Round(time.Millisecond))
	var startup []time.Duration
	for range 3 {
		start := time.Now()
		run(t, docs.Request{Op: docs.OpRead, Input: r.write(t, "warm.docx", base("docx").zip(t))})
		startup = append(startup, time.Since(start))
	}
	slices.Sort(startup)
	t.Logf("a read of a one-page document, start to answer: median %s", startup[1].Round(time.Millisecond))

	t.Run("docx", func(t *testing.T) {
		doc := r.write(t, "a.docx", base("docx").zip(t))
		res := run(t, docs.Request{Op: docs.OpRead, Input: doc})
		if !slices.ContainsFunc(res.Paragraphs, func(p docs.TextItem) bool { return p.Text == probeText }) {
			t.Fatalf("read %+v", res.Paragraphs)
		}
		res = run(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{
			{Op: docs.ReplaceText, Find: "PROBE", Replace: "Edited"},
			{Op: docs.InsertParagraph, After: "Second paragraph.", Text: "Inserted by omni."},
		}})
		edited := r.write(t, "edited.docx", mustRead(t, res.Saved))
		res = run(t, docs.Request{Op: docs.OpRead, Input: edited})
		var texts []string
		for _, p := range res.Paragraphs {
			texts = append(texts, p.Text)
		}
		if !slices.Contains(texts, "Edited body text") || !slices.Contains(texts, "Inserted by omni.") {
			t.Fatalf("after the edit: %q", texts)
		}
		res = run(t, docs.Request{Op: docs.OpRender, Input: doc})
		pngs(t, res, 1)
	})

	// About 550 MB was measured on a 12-page render; this is the same length.
	t.Run("docx, 12 pages", func(t *testing.T) {
		p := base("docx")
		var body strings.Builder
		for i := range 12 {
			if i > 0 {
				body.WriteString(`<w:p><w:r><w:br w:type="page"/></w:r></w:p>`)
			}
			for range 30 {
				body.WriteString(`<w:p><w:r><w:t>` + strings.Repeat("Lorem ipsum dolor sit amet, consectetur adipiscing elit. ", 4) + `</w:t></w:r></w:p>`)
			}
		}
		doc := strings.Replace(string(p.get("word/document.xml")), "<w:sectPr", body.String()+"<w:sectPr", 1)
		res := run(t, docs.Request{Op: docs.OpRender, Input: r.write(t, "long.docx", p.set("word/document.xml", []byte(doc)).zip(t))})
		if len(res.Pages) != 12 {
			t.Fatalf("rendered %d pages of %d", len(res.Pages), res.PageCount)
		}
	})

	t.Run("docx-core", func(t *testing.T) {
		doc := r.write(t, "core.docx", base("docx").zip(t))
		res := run(t, docs.Request{Op: docs.OpEdit, Engine: docs.DocxCore, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, Find: "PROBE", Replace: "Core"}}})
		res = run(t, docs.Request{Op: docs.OpRead, Engine: docs.DocxCore, Input: r.write(t, "core-edited.docx", mustRead(t, res.Saved))})
		if !slices.ContainsFunc(res.Paragraphs, func(p docs.TextItem) bool { return p.Text == "Core body text" }) {
			t.Fatalf("read %+v", res.Paragraphs)
		}
	})

	t.Run("xlsx", func(t *testing.T) {
		doc := r.write(t, "a.xlsx", base("xlsx").zip(t))
		res := run(t, docs.Request{Op: docs.OpRead, Input: doc, Sheet: "Sheet1", Range: "A1:A3"})
		if len(res.Sheets) != 1 || res.Sheets[0].Name != "Sheet1" || len(res.Cells) != 3 {
			t.Fatalf("read %+v %+v", res.Sheets, res.Cells)
		}
		res = run(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.SetCells, Sheet: "Sheet1", Range: "A2", Values: [][]any{{21}}}}})
		edited := r.write(t, "edited.xlsx", mustRead(t, res.Saved))
		res = run(t, docs.Request{Op: docs.OpRecalculate, Input: edited, Cells: []docs.CellRange{{Sheet: "Sheet1", Range: "A3"}}})
		if len(res.Cells) != 1 || res.Cells[0].Value == nil || res.Cells[0].Value.Value != float64(42) {
			t.Fatalf("A3 after A2=21: %+v", res.Cells)
		}

		// A number format, on a value, a formula and an empty cell: the values and
		// the formula stay, and the engine shows each as its format says.
		res = run(t, docs.Request{Op: docs.OpEdit, Input: edited, Edits: []docs.Edit{
			{Op: docs.SetCells, Sheet: "Sheet1", Range: "B1:B2", Values: [][]any{{1234.5}, {45000}}},
			{Op: docs.SetNumberFormat, Sheet: "Sheet1", Range: "A2:A4", NumberFormat: "#,##0.00"},
			{Op: docs.SetNumberFormat, Sheet: "Sheet1", Range: "B2", NumberFormat: "yyyy-mm-dd"},
			{Op: docs.SetNumberFormat, Sheet: "Sheet1", Range: "B1", NumberFormat: "0"},
		}})
		if want := []int{1, 3, 1, 1}; len(res.Applied) != len(want) {
			t.Fatalf("applied %+v", res.Applied)
		} else {
			for i, a := range res.Applied {
				if a.Changes != want[i] {
					t.Errorf("edit %d changed %d cells, want %d", i+1, a.Changes, want[i])
				}
			}
		}
		formatted := r.write(t, "formatted.xlsx", mustRead(t, res.Saved))
		res = run(t, docs.Request{Op: docs.OpRead, Input: formatted, Sheet: "Sheet1", Range: "A1:B3"})
		got := map[string]string{}
		for _, c := range res.Cells {
			got[c.Cell] = c.Text + " " + c.Formula
		}
		for cell, want := range map[string]string{"A2": "21.00 ", "A3": "42.00 A2*2", "B1": "1235 ", "B2": "2023-03-15 "} {
			if got[cell] != want {
				t.Errorf("%s reads %q, want %q", cell, got[cell], want)
			}
		}
		// The same format again changes nothing; "General" is a cell's own format.
		res = run(t, docs.Request{Op: docs.OpEdit, Input: formatted, Edits: []docs.Edit{
			{Op: docs.SetNumberFormat, Sheet: "Sheet1", Range: "A2", NumberFormat: "#,##0.00"},
			{Op: docs.SetNumberFormat, Sheet: "Sheet1", Range: "B2", NumberFormat: "General"},
		}})
		if len(res.Applied) != 2 || res.Applied[0].Changes != 0 || res.Applied[1].Changes != 1 {
			t.Fatalf("applied %+v", res.Applied)
		}
		res = run(t, docs.Request{Op: docs.OpRead, Input: r.write(t, "general.xlsx", mustRead(t, res.Saved)), Sheet: "Sheet1", Range: "B2"})
		if len(res.Cells) != 1 || res.Cells[0].Text != "45000" {
			t.Fatalf("B2 in General: %+v", res.Cells)
		}

		// A protected sheet that doesn't allow formatting cells refuses a format,
		// and a range past the engine's limit is refused before it is tried.
		p := base("xlsx")
		locked := r.write(t, "locked.xlsx", p.set("xl/worksheets/sheet1.xml", []byte(strings.Replace(string(p.get("xl/worksheets/sheet1.xml")), "</sheetData>", `</sheetData><sheetProtection sheet="1"/>`, 1))).zip(t))
		_, err := c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: locked, Hash: fileHash(t, locked), Edits: []docs.Edit{{Op: docs.SetNumberFormat, Sheet: "Sheet1", Range: "A2", NumberFormat: "0.00"}}})
		wantCode(t, err, docs.Invalid, "LOCKED_TARGET")
		_, err = c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: doc, Hash: fileHash(t, doc), Edits: []docs.Edit{{Op: docs.SetNumberFormat, Sheet: "Sheet1", Range: "A1:B50001", NumberFormat: "0.00"}}})
		wantCode(t, err, docs.Limit, "RANGE_LIMIT")

		// Sheets added last, first and after another, and filled in the same call:
		// the cells a set names on a new sheet are there, and a formula on it reads
		// the sheet it came from.
		res = run(t, docs.Request{Op: docs.OpEdit, Input: edited, Edits: []docs.Edit{
			{Op: docs.AddSheet, Sheet: "Summary"},
			{Op: docs.AddSheet, Sheet: "Cover", First: true},
			{Op: docs.AddSheet, Sheet: "Notes", After: "Sheet1"},
			{Op: docs.SetCells, Sheet: "Summary", Range: "A1:B1", Values: [][]any{{"Total", nil}}},
			{Op: docs.SetCells, Sheet: "Summary", Range: "B1", Formulas: [][]string{{"=Sheet1!A3*10"}}},
		}})
		if len(res.Applied) != 5 || res.Applied[0].Changes != 1 || res.Applied[1].Changes != 1 || res.Applied[2].Changes != 1 {
			t.Fatalf("applied %+v", res.Applied)
		}
		added := r.write(t, "added.xlsx", mustRead(t, res.Saved))
		res = run(t, docs.Request{Op: docs.OpRead, Input: added, Sheet: "Summary", Range: "A1:B1"})
		var order []string
		for _, sh := range res.Sheets {
			order = append(order, sh.Name)
		}
		if strings.Join(order, ",") != "Cover,Sheet1,Notes,Summary" {
			t.Errorf("sheets %v", order)
		}
		if len(res.Cells) != 2 || res.Cells[0].Text != "Total" || res.Cells[1].Formula == "" || res.Cells[1].Value == nil || res.Cells[1].Value.Value != float64(420) {
			t.Errorf("Summary!A1:B1 %+v", res.Cells)
		}

		// A name the workbook has already, in any case, or a sheet to follow that
		// isn't there, changes nothing; nor does a workbook whose structure is locked.
		_, err = c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: added, Hash: fileHash(t, added), Edits: []docs.Edit{{Op: docs.AddSheet, Sheet: "SHEET1"}}})
		wantCode(t, err, docs.Invalid, "SHEET_EXISTS")
		_, err = c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: added, Hash: fileHash(t, added), Edits: []docs.Edit{{Op: docs.AddSheet, Sheet: "More", After: "Missing"}}})
		wantCode(t, err, docs.Invalid, "UNKNOWN_SHEET")
		wb := base("xlsx")
		structure := r.write(t, "structure.xlsx", wb.set("xl/workbook.xml", []byte(strings.Replace(string(wb.get("xl/workbook.xml")), "<sheets>", `<workbookProtection lockStructure="1"/><sheets>`, 1))).zip(t))
		_, err = c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: structure, Hash: fileHash(t, structure), Edits: []docs.Edit{{Op: docs.AddSheet, Sheet: "More"}}})
		wantCode(t, err, docs.Invalid, "LOCKED_TARGET")
	})

	t.Run("pptx", func(t *testing.T) {
		doc := r.write(t, "a.pptx", base("pptx").zip(t))
		res := run(t, docs.Request{Op: docs.OpRead, Input: doc})
		if len(res.Slides) != 2 || res.Slides[0].Title != "PROBE title" {
			t.Fatalf("read %+v", res.Slides)
		}
		res = run(t, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{
			{Op: docs.ReplaceText, Find: "PROBE", Replace: "Edited"},
			{Op: docs.MoveSlide, Slide: 1, To: 2},
		}})
		res = run(t, docs.Request{Op: docs.OpRead, Input: r.write(t, "edited.pptx", mustRead(t, res.Saved))})
		if len(res.Slides) != 2 || res.Slides[0].Title != "Second slide" || res.Slides[1].Title != "Edited title" {
			t.Fatalf("after the edit: %+v", res.Slides)
		}
		res = run(t, docs.Request{Op: docs.OpRender, Input: doc})
		pngs(t, res, 2)
	})

	// Macros are never run, and kept byte for byte by every engine that saves.
	t.Run("macros", func(t *testing.T) {
		for _, f := range formats {
			vba := make([]byte, 4096)
			rand.Read(vba)
			ext := strings.TrimSuffix(f, "x") + "m"
			doc := r.write(t, "macro."+ext, withMacros(f, base(f), vba).zip(t))
			engines := []docs.Engine{docs.BetterOffice}
			if f == "docx" {
				engines = append(engines, docs.DocxCore)
			}
			for _, e := range engines {
				res := run(t, docs.Request{Op: docs.OpSave, Engine: e, Input: doc})
				found := false
				for name, data := range readZip(t, mustRead(t, res.Saved)) {
					if strings.HasSuffix(name, "vbaProject.bin") {
						found = bytes.Equal(data, vba)
					}
				}
				if !found || len(res.Package.Macros) != 1 {
					t.Fatalf("%s %s: vbaProject.bin wasn't kept byte for byte", f, e)
				}
			}
		}
	})

	// Relationships to a server on this machine are kept, listed, and never fetched,
	// by a save or a render.
	t.Run("external relationships", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var hits atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				hits.Add(1)
				c.Close()
			}
		}()
		url := "http://" + ln.Addr().String() + "/ext"
		for _, f := range formats {
			doc := r.write(t, "ext."+f, withExternal(f, base(f), url).zip(t))
			res := run(t, docs.Request{Op: docs.OpSave, Input: doc})
			if !bytes.Contains(flatten(t, mustRead(t, res.Saved)), []byte(url)) {
				t.Errorf("%s: the save dropped the external relationship", f)
			}
			if f != "xlsx" {
				run(t, docs.Request{Op: docs.OpRender, Input: doc})
			}
			if len(res.Package.External) == 0 {
				t.Errorf("%s: not listed", f)
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("the engine fetched %d times", hits.Load())
		}
	})

	t.Run("errors are omni's sentences", func(t *testing.T) {
		doc := r.write(t, "e.pptx", base("pptx").zip(t))
		_, err := c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.DeleteSlide, Slide: 9}}, Hash: fileHash(t, doc)})
		wantKind(t, err, docs.Invalid, "isn't in the document")
		doc = r.write(t, "e.docx", base("docx").zip(t))
		_, err = c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: doc, Edits: []docs.Edit{{Op: docs.ReplaceText, Find: "not there at all", Replace: "x"}}, Hash: fileHash(t, doc)})
		wantKind(t, err, docs.Invalid, "The text to change isn't in the document.")
		_, err = c.Do(ctx, docs.Request{Op: docs.OpRender, Input: doc, Pages: []int{40}})
		wantKind(t, err, docs.Invalid, "isn't in the document")
		// A deck's slides are refused as a document's pages are.
		deck := r.write(t, "pages.pptx", base("pptx").zip(t))
		for _, f := range []string{doc, deck} {
			_, err = c.Do(ctx, docs.Request{Op: docs.OpRender, Input: f, Pages: []int{9}})
			wantCode(t, err, docs.Invalid, "PAGE_OUT_OF_RANGE")
			_, err = c.Do(ctx, docs.Request{Op: docs.OpRender, Input: f, Pages: []int{0}})
			wantCode(t, err, docs.Invalid, "INVALID_ARGUMENT")
		}
		// A slide past the end after one that is there ends the run.
		res, err := c.Do(ctx, docs.Request{Op: docs.OpRender, Input: deck, Pages: []int{2, 9}})
		if err != nil || len(res.Pages) != 1 || res.Pages[0].Page != 2 {
			t.Fatalf("slides 2 and 9: %v %+v", err, res)
		}
	})

	// A used range of A1:XFD5000 with nothing in it but its corners is refused in
	// seconds, by a recalculation and by the guard's check, not read for minutes.
	t.Run("a wide used range is refused in time", func(t *testing.T) {
		p := base("xlsx")
		sheet := strings.Replace(string(p.get("xl/worksheets/sheet1.xml")), "</sheetData>", `<row r="5000"><c r="XFD5000"><v>1</v></c></row></sheetData>`, 1)
		if !strings.Contains(sheet, "XFD5000") {
			t.Fatal("the fixture's sheet has no sheetData to add to")
		}
		wide := p.set("xl/worksheets/sheet1.xml", []byte(sheet))
		// The fixture's own formula is in the first rows, so a recalculation of it
		// stops there; with the formula gone the whole range is looked through.
		res := run(t, docs.Request{Op: docs.OpRead, Input: r.write(t, "wide.xlsx", wide.zip(t))})
		if len(res.Sheets) != 1 || !strings.HasSuffix(res.Sheets[0].Range, "XFD5000") {
			t.Fatalf("used range %+v", res.Sheets)
		}
		run(t, docs.Request{Op: docs.OpEdit, Input: r.write(t, "wide.xlsx", wide.zip(t)), Edits: []docs.Edit{{Op: docs.Recalculate}}})
		bare := strings.Replace(sheet, "<f>A2*2</f>", "<v>4</v>", 1)
		none := r.write(t, "none.xlsx", p.set("xl/worksheets/sheet1.xml", []byte(bare)).zip(t))
		start := time.Now()
		_, err := c.Do(ctx, docs.Request{Op: docs.OpEdit, Input: none, Edits: []docs.Edit{{Op: docs.Recalculate}}, Hash: fileHash(t, none)})
		t.Logf("recalculate of A1:XFD5000: %v after %s", err, time.Since(start).Round(time.Millisecond))
		wantCode(t, err, docs.Limit, "CELL_LIMIT")
		if took := time.Since(start); took > time.Minute {
			t.Fatalf("refused after %s", took)
		}
	})
}

func wantCode(t *testing.T, err error, kind docs.Kind, code string) {
	t.Helper()
	var e *docs.Error
	if !errors.As(err, &e) || e.Kind != kind || e.Code != code {
		t.Fatalf("got %v, want %s %s", err, kind, code)
	}
}

func pngs(t *testing.T, res *docs.Result, want int) {
	t.Helper()
	if len(res.Pages) != want || res.PageCount != want {
		t.Fatalf("pages %+v of %d", res.Pages, res.PageCount)
	}
	for _, p := range res.Pages {
		data := mustRead(t, filepath.Join(res.Dir, "out", p.File))
		if !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) || p.Width == 0 {
			t.Fatalf("page %d isn't a PNG", p.Page)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func flatten(t *testing.T, data []byte) []byte {
	var all []byte
	for _, d := range readZip(t, data) {
		all = append(all, d...)
	}
	return all
}

// fileHash is a file's hash as a view names it, for an edit to name.
func fileHash(t *testing.T, path string) string {
	t.Helper()
	return docs.HashOf(mustRead(t, path))
}
