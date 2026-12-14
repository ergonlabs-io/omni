package docs

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// `omni doc new` writes an empty document itself. Without it a model that is asked
// for a new spreadsheet zips one together by hand, leaving its tries in the
// person's folder. It needs no document engine: the parts are fixed text.

const (
	xmlDecl  = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	pkgNS    = "http://schemas.openxmlformats.org/package/2006/"
	officeNS = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	sheetNS  = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	wordNS   = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	mainType = "application/vnd.openxmlformats-officedocument."
)

type part struct{ name, body string }

// packageOf is an Office package: the parts that say what the others are, then
// main, the document itself, and the others it points at.
func packageOf(main, mainKind string, others map[string]string, order ...part) ([]byte, error) {
	types := `<Types xmlns="` + pkgNS + `content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/` + main + `" ContentType="` + mainType + mainKind + `+xml"/>`
	for _, p := range order {
		if kind := others[p.name]; kind != "" {
			types += `<Override PartName="/` + p.name + `" ContentType="` + mainType + kind + `+xml"/>`
		}
	}
	parts := append([]part{
		{"[Content_Types].xml", types + `</Types>`},
		{"_rels/.rels", relationships([2]string{"officeDocument", main})},
	}, order...)
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, p := range parts {
		f, err := w.Create(p.name)
		if err != nil {
			return nil, err
		}
		if _, err := f.Write([]byte(xmlDecl + p.body)); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// relationships is a .rels part: each a type and a target, numbered from rId1.
func relationships(rels ...[2]string) string {
	s := `<Relationships xmlns="` + pkgNS + `relationships">`
	for i, r := range rels {
		s += `<Relationship Id="rId` + strconv.Itoa(i+1) + `" Type="` + officeNS + "/" + r[0] + `" Target="` + r[1] + `"/>`
	}
	return s + `</Relationships>`
}

// blankWorkbook has one sheet, Sheet1, with nothing in it.
func blankWorkbook() ([]byte, error) {
	return packageOf("xl/workbook.xml", "spreadsheetml.sheet.main",
		map[string]string{"xl/worksheets/sheet1.xml": "spreadsheetml.worksheet", "xl/styles.xml": "spreadsheetml.styles"},
		part{"xl/workbook.xml", `<workbook xmlns="` + sheetNS + `" xmlns:r="` + officeNS + `"><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`},
		part{"xl/_rels/workbook.xml.rels", relationships([2]string{"worksheet", "worksheets/sheet1.xml"}, [2]string{"styles", "styles.xml"})},
		part{"xl/styles.xml", `<styleSheet xmlns="` + sheetNS + `"><fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts>` +
			`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>` +
			`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
			`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
			`<cellXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/></cellXfs>` +
			`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles></styleSheet>`},
		part{"xl/worksheets/sheet1.xml", `<worksheet xmlns="` + sheetNS + `"><sheetData/></worksheet>`},
	)
}

// blankWordDocument has one empty paragraph, and the styles a new document's
// headings are written with.
func blankWordDocument() ([]byte, error) {
	styles := `<w:styles xmlns:w="` + wordNS + `">` +
		`<w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri"/><w:sz w:val="22"/></w:rPr></w:rPrDefault>` +
		`<w:pPrDefault><w:pPr><w:spacing w:after="160"/></w:pPr></w:pPrDefault></w:docDefaults>` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/></w:style>`
	for _, h := range []struct {
		id, name, size string
		level          int
	}{{"Title", "Title", "40", -1}, {"Heading1", "heading 1", "32", 0}, {"Heading2", "heading 2", "28", 1}, {"Heading3", "heading 3", "24", 2}} {
		outline := ""
		if h.level >= 0 {
			outline = `<w:outlineLvl w:val="` + strconv.Itoa(h.level) + `"/>`
		}
		styles += `<w:style w:type="paragraph" w:styleId="` + h.id + `"><w:name w:val="` + h.name + `"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/>` +
			`<w:pPr><w:keepNext/>` + outline + `</w:pPr><w:rPr><w:b/><w:sz w:val="` + h.size + `"/></w:rPr></w:style>`
	}
	return packageOf("word/document.xml", "wordprocessingml.document.main",
		map[string]string{"word/styles.xml": "wordprocessingml.styles"},
		part{"word/document.xml", `<w:document xmlns:w="` + wordNS + `"><w:body><w:p/><w:sectPr><w:pgSz w:w="11906" w:h="16838"/>` +
			`<w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="708" w:footer="708" w:gutter="0"/></w:sectPr></w:body></w:document>`},
		part{"word/_rels/document.xml.rels", relationships([2]string{"styles", "styles.xml"})},
		part{"word/styles.xml", styles + `</w:styles>`},
	)
}

type newAnswer struct {
	Saved string `json:"saved"`
	Hash  string `json:"hash"`
}

// create makes a new, empty workbook or Word document where nothing is yet.
func (s *Service) create(ctx context.Context, req docwire.CLIRequest, env tools.Env) (string, error) {
	if len(req.Files) != 1 {
		return "", usage("omni doc new takes one document")
	}
	target, err := s.place(req.Cwd, req.Files[0], env)
	if err != nil {
		return "", err
	}
	name := filepath.Base(target)
	var data []byte
	switch strings.ToLower(filepath.Ext(target)) {
	case ".xlsx":
		data, err = blankWorkbook()
	case ".docx":
		data, err = blankWordDocument()
	default:
		return "", usage("omni doc new makes an empty .xlsx workbook or .docx document, not %s", quote(name, 60))
	}
	if err != nil {
		return "", errorf(Failed, "%s couldn't be made.", name)
	}
	if err := env.Sandbox.CheckWrite(target); err != nil {
		return "", errorf(Invalid, "%s isn't somewhere this session can write.", req.Files[0])
	}
	d, err := openFolder(filepath.Dir(target))
	if err != nil {
		return "", errorf(Failed, "%s couldn't be made: its folder couldn't be opened. Make the folder first.", name)
	}
	defer d.Close()
	// Asked again of the folder that was really opened.
	if err := env.Sandbox.CheckWrite(filepath.Join(d.path, name)); err != nil {
		return "", errorf(Invalid, "%s isn't somewhere this session can write.", req.Files[0])
	}
	if err := ctx.Err(); err != nil {
		return "", errorf(Failed, "%s wasn't made: the call ended first.", name)
	}
	f, err := d.create(name, 0o644)
	if err != nil {
		if _, there, ierr := d.identity(name); errors.Is(err, fs.ErrExist) || (ierr == nil && there) {
			return "", usage("%s is already there. omni doc new never replaces a file: name a new one, or read and edit this one", req.Files[0])
		}
		return "", errorf(Failed, "%s couldn't be written.", name)
	}
	_, werr := f.Write(data)
	if err := f.Close(); werr == nil {
		werr = err
	}
	if werr != nil {
		if err := d.remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", errorf(Failed, "%s was only partly written, and couldn't be removed.", name)
		}
		return "", errorf(Failed, "%s couldn't be written.", name)
	}
	hash := HashOf(data)
	if req.JSON {
		return jsonText("new", newAnswer{Saved: target, Hash: hash})
	}
	what := "an empty workbook with one sheet, Sheet1"
	if strings.EqualFold(filepath.Ext(target), ".docx") {
		what = "an empty document with one empty paragraph, p1, and the styles Title and Heading1 to Heading3"
	}
	return "Made " + name + ", " + what + ". Its hash is " + hash + ": fill it with omni doc edit.\n", nil
}
