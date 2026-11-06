package docs

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func zipOf(t *testing.T, parts map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range []string{"[Content_Types].xml", "word/document.xml", "word/footer1.xml", "xl/worksheets/sheet1.xml"} {
		if data, ok := parts[name]; ok {
			w, _ := z.Create(name)
			w.Write([]byte(data))
		}
	}
	z.Close()
	return b.Bytes()
}

const wDoc = `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`

// A deletion and an insertion that share an id, as BetterOffice writes them, get
// ids of their own; the first keeps its id, comments and bookmarks keep theirs,
// and every other part is copied as it was.
func TestUniqueRevisionsGivesEachTrackedChangeItsOwnID(t *testing.T) {
	doc := wDoc + `<w:p><w:bookmarkStart w:id="7" w:name="b"/><w:commentRangeStart w:id="2"/>` +
		`<w:del w:id="5" w:author="omni"><w:r><w:delText>old</w:delText></w:r></w:del>` +
		`<w:ins w:id="5" w:author="omni"><w:r><w:t>new</w:t></w:r></w:ins>` +
		`<w:ins w:id="7" w:author="x"><w:r><w:t>more</w:t></w:r></w:ins>` +
		`<w:commentRangeEnd w:id="2"/><w:bookmarkEnd w:id="7"/></w:p></w:body></w:document>`
	footer := `<w:ftr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:p><w:ins w:id="5"><w:r><w:t>f</w:t></w:r></w:ins></w:p></w:ftr>`
	file := filepath.Join(t.TempDir(), "d.docx")
	if err := os.WriteFile(file, zipOf(t, map[string]string{"[Content_Types].xml": "<Types/>", "word/document.xml": doc, "word/footer1.xml": footer}), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := uniqueRevisions(file)
	if err != nil || n != 3 {
		t.Fatalf("renumbered %d: %v", n, err)
	}
	z, err := zip.OpenReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	got := map[string]string{}
	for _, f := range z.File {
		r, _ := f.Open()
		var b bytes.Buffer
		b.ReadFrom(r)
		r.Close()
		got[f.Name] = b.String()
	}
	ids := regexp.MustCompile(`<w:(ins|del)\b[^>]*w:id="(\d+)"`).FindAllStringSubmatch(got["word/document.xml"]+got["word/footer1.xml"], -1)
	seen := map[string]bool{"7": true, "2": true} // the bookmark's and the comment's
	for i, m := range ids {
		if i == 0 && m[2] != "5" {
			t.Fatalf("the first revision lost its id: %v", ids)
		}
		if seen[m[2]] {
			t.Fatalf("id %s is used twice: %v", m[2], ids)
		}
		seen[m[2]] = true
	}
	for _, keep := range []string{`<w:bookmarkStart w:id="7"`, `<w:bookmarkEnd w:id="7"/>`, `<w:commentRangeStart w:id="2"/>`, `<w:commentRangeEnd w:id="2"/>`, `<w:delText>old</w:delText>`} {
		if !bytes.Contains([]byte(got["word/document.xml"]), []byte(keep)) {
			t.Fatalf("%s is gone: %s", keep, got["word/document.xml"])
		}
	}
	if got["[Content_Types].xml"] != "<Types/>" {
		t.Fatal("another part changed")
	}
	// Nothing to mend changes nothing.
	before, _ := os.ReadFile(file)
	if n, err := uniqueRevisions(file); n != 0 || err != nil {
		t.Fatalf("second pass renumbered %d: %v", n, err)
	}
	after, _ := os.ReadFile(file)
	if !bytes.Equal(before, after) {
		t.Fatal("a second pass rewrote the file")
	}
}

func TestUncachedFormulasFindsAFormulaWithNoValue(t *testing.T) {
	sheet := `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1">` +
		`<c r="A1"><f>1+1</f><v>2</v></c><c r="B1" t="str"><f>""</f><v></v></c><c r="C1"><f>A1*2</f></c><c r="D1"><v>3</v></c></row></sheetData></worksheet>`
	file := filepath.Join(t.TempDir(), "w.xlsx")
	os.WriteFile(file, zipOf(t, map[string]string{"xl/worksheets/sheet1.xml": sheet}), 0o600)
	n, first, err := uncachedFormulas(file)
	if err != nil || n != 1 || first != "sheet1.xml C1" {
		t.Fatalf("%d %q %v", n, first, err)
	}
}
