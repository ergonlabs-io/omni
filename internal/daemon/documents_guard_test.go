package daemon

import (
	"archive/zip"
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/docs"
)

// workbook is a one-sheet workbook made here, with a comment on B2 or not.
func workbook(t *testing.T, comment bool) []byte {
	t.Helper()
	const ns = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	rel := func(id, typ, target string) string {
		return `<Relationship Id="` + id + `" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/` + typ + `" Target="` + target + `"/>`
	}
	rels := func(items ...string) string {
		return `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + strings.Join(items, "") + `</Relationships>`
	}
	types := `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
		`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`
	parts := map[string]string{
		"_rels/.rels":                rels(rel("rId1", "officeDocument", "xl/workbook.xml")),
		"xl/_rels/workbook.xml.rels": rels(rel("rId1", "worksheet", "worksheets/sheet1.xml")),
		"xl/workbook.xml":            `<workbook ` + ns + `><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/worksheets/sheet1.xml":   `<worksheet ` + ns + `><sheetData><row r="1"><c r="A1"><v>2</v></c><c r="B1"><f>A1*2</f></c></row></sheetData></worksheet>`,
	}
	if comment {
		types += `<Override PartName="/xl/comments1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.comments+xml"/>`
		parts["xl/worksheets/_rels/sheet1.xml.rels"] = rels(rel("rC", "comments", "../comments1.xml"))
		parts["xl/comments1.xml"] = `<comments xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><authors><author>A</author></authors><commentList><comment ref="B2" authorId="0"><text><t>x</t></text></comment></commentList></comments>`
	}
	parts["[Content_Types].xml"] = types + `</Types>`
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, data := range parts {
		w, _ := z.Create(name)
		w.Write([]byte(data))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The daemon's guard hands the worker copies of what the turn left and what
// was there before, from the store, in the real sandbox. With no engine
// installed it still finds what was dropped, and says what it couldn't do.
func TestTheGuardChecksCopiesFromTheStore(t *testing.T) {
	home := t.TempDir()
	c := docs.New(docs.Options{Home: home, OmniHome: filepath.Join(home, ".omni")})
	defer c.Close()
	g := &DocumentGuard{Docs: c}
	got := g.Check(context.Background(), []checkpoint.TurnFile{
		{Path: "reports/book.xlsx", Before: workbook(t, true), After: workbook(t, false)},
		{Path: "new.xlsx", After: workbook(t, false)},
	})
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	for _, f := range got {
		for _, x := range f.Findings {
			if x.Kind == "not_checked" && strings.Contains(x.Text, "sandbox") {
				t.Skipf("no sandbox here: %s", x.Text)
			}
		}
	}
	kinds := func(i int) string {
		var k []string
		for _, x := range got[i].Findings {
			k = append(k, x.Kind+":"+x.Feature)
		}
		return strings.Join(k, ",")
	}
	if got[0].Path != "reports/book.xlsx" || !strings.Contains(kinds(0), "dropped:comments") || !strings.Contains(kinds(0), "empty_values") || !strings.Contains(kinds(0), "not_checked") {
		t.Errorf("book: %+v", got[0])
	}
	if !got[1].New || strings.Contains(kinds(1), "dropped") {
		t.Errorf("new: %+v", got[1])
	}
}
