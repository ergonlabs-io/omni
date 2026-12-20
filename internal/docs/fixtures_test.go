package docs_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"fmt"
	"hash/crc32"
	"io"
	"regexp"
	"strings"
	"testing"
)

// Every document here is made by these functions from nothing: no real person's
// file, and nothing downloaded.

const (
	nsRel   = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	nsPkg   = "http://schemas.openxmlformats.org/package/2006/relationships"
	nsCT    = "http://schemas.openxmlformats.org/package/2006/content-types"
	xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
)

type part struct {
	name string
	data []byte
}

type pkg []part

func (p pkg) get(name string) []byte {
	for _, x := range p {
		if x.name == name {
			return x.data
		}
	}
	return nil
}

func (p pkg) set(name string, data []byte) pkg {
	out := append(pkg(nil), p...)
	for i, x := range out {
		if x.name == name {
			out[i].data = data
			return out
		}
	}
	return append(out, part{name, data})
}

func (p pkg) zip(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, x := range p {
		w, err := z.Create(x.name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(x.data)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func rels(items ...string) []byte {
	return []byte(xmlHead + `<Relationships xmlns="` + nsPkg + `">` + strings.Join(items, "") + `</Relationships>`)
}

func rel(id, typ, target string) string {
	return fmt.Sprintf(`<Relationship Id="%s" Type="%s/%s" Target="%s"/>`, id, nsRel, typ, target)
}

func types(overrides ...string) []byte {
	s := xmlHead + `<Types xmlns="` + nsCT + `">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>`
	for i := 0; i+1 < len(overrides); i += 2 {
		s += fmt.Sprintf(`<Override PartName="/%s" ContentType="%s"/>`, overrides[i], overrides[i+1])
	}
	return []byte(s + `</Types>`)
}

const probeText = "PROBE body text"

func docxParts() pkg {
	return pkg{
		{"[Content_Types].xml", types("word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml",
			"word/settings.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.settings+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "word/document.xml"))},
		{"word/_rels/document.xml.rels", rels(rel("rId1", "settings", "settings.xml"))},
		{"word/settings.xml", []byte(xmlHead + `<w:settings xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:zoom w:percent="100"/></w:settings>`)},
		{"word/document.xml", []byte(xmlHead + `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="` + nsRel + `"><w:body>` +
			`<w:p><w:r><w:t>` + probeText + `</w:t></w:r></w:p>` +
			`<w:p><w:r><w:t>Second paragraph.</w:t></w:r></w:p>` +
			`<w:sectPr><w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="720" w:footer="720" w:gutter="0"/></w:sectPr>` +
			`</w:body></w:document>`)},
	}
}

func xlsxParts() pkg {
	return pkg{
		{"[Content_Types].xml", types("xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml",
			"xl/worksheets/sheet1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml",
			"xl/styles.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "xl/workbook.xml"))},
		{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "worksheets/sheet1.xml"), rel("rId2", "styles", "styles.xml"))},
		{"xl/workbook.xml", []byte(xmlHead + `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="` + nsRel + `"><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`)},
		{"xl/styles.xml", []byte(xmlHead + `<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts><fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills><borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders><cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs><cellXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/></cellXfs></styleSheet>`)},
		{"xl/worksheets/sheet1.xml", []byte(xmlHead + `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>` +
			`<row r="1"><c r="A1" t="inlineStr"><is><t>PROBE</t></is></c></row>` +
			`<row r="2"><c r="A2"><v>2</v></c></row>` +
			`<row r="3"><c r="A3"><f>A2*2</f></c></row>` +
			`</sheetData></worksheet>`)},
	}
}

func pptxParts() pkg {
	const p = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="` + nsRel + `" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`
	const tree = `<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>`
	theme := xmlHead + `<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="T"><a:themeElements>` +
		`<a:clrScheme name="C"><a:dk1><a:srgbClr val="000000"/></a:dk1><a:lt1><a:srgbClr val="FFFFFF"/></a:lt1><a:dk2><a:srgbClr val="1F497D"/></a:dk2><a:lt2><a:srgbClr val="EEECE1"/></a:lt2>` +
		`<a:accent1><a:srgbClr val="4F81BD"/></a:accent1><a:accent2><a:srgbClr val="C0504D"/></a:accent2><a:accent3><a:srgbClr val="9BBB59"/></a:accent3><a:accent4><a:srgbClr val="8064A2"/></a:accent4>` +
		`<a:accent5><a:srgbClr val="4BACC6"/></a:accent5><a:accent6><a:srgbClr val="F79646"/></a:accent6><a:hlink><a:srgbClr val="0000FF"/></a:hlink><a:folHlink><a:srgbClr val="800080"/></a:folHlink></a:clrScheme>` +
		`<a:fontScheme name="F"><a:majorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont><a:minorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme>` +
		`<a:fmtScheme name="M"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst>` +
		`<a:lnStyleLst><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="9525"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst>` +
		`<a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst>` +
		`<a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst></a:fmtScheme>` +
		`</a:themeElements></a:theme>`
	slide := func(title string) []byte {
		return []byte(xmlHead + `<p:sld ` + p + `><p:cSld><p:spTree>` + tree +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title 1"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="274638"/><a:ext cx="8229600" cy="1143000"/></a:xfrm></p:spPr>` +
			`<p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US"/><a:t>` + title + `</a:t></a:r></a:p></p:txBody></p:sp>` +
			`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	}
	return pkg{
		{"[Content_Types].xml", types(
			"ppt/presentation.xml", "application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml",
			"ppt/slides/slide1.xml", "application/vnd.openxmlformats-officedocument.presentationml.slide+xml",
			"ppt/slides/slide2.xml", "application/vnd.openxmlformats-officedocument.presentationml.slide+xml",
			"ppt/slideLayouts/slideLayout1.xml", "application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml",
			"ppt/slideMasters/slideMaster1.xml", "application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml",
			"ppt/theme/theme1.xml", "application/vnd.openxmlformats-officedocument.theme+xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "ppt/presentation.xml"))},
		{"ppt/presentation.xml", []byte(xmlHead + `<p:presentation ` + p + `><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst>` +
			`<p:sldIdLst><p:sldId id="256" r:id="rId2"/><p:sldId id="257" r:id="rId4"/></p:sldIdLst><p:sldSz cx="9144000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`)},
		{"ppt/_rels/presentation.xml.rels", rels(rel("rId1", "slideMaster", "slideMasters/slideMaster1.xml"), rel("rId2", "slide", "slides/slide1.xml"),
			rel("rId3", "theme", "theme/theme1.xml"), rel("rId4", "slide", "slides/slide2.xml"))},
		{"ppt/slides/slide1.xml", slide("PROBE title")},
		{"ppt/slides/_rels/slide1.xml.rels", rels(rel("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"))},
		{"ppt/slides/slide2.xml", slide("Second slide")},
		{"ppt/slides/_rels/slide2.xml.rels", rels(rel("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"))},
		{"ppt/slideLayouts/slideLayout1.xml", []byte(xmlHead + `<p:sldLayout ` + p + ` type="title"><p:cSld name="Title"><p:spTree>` + tree +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title 1"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
			`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`)},
		{"ppt/slideLayouts/_rels/slideLayout1.xml.rels", rels(rel("rId1", "slideMaster", "../slideMasters/slideMaster1.xml"))},
		{"ppt/slideMasters/slideMaster1.xml", []byte(xmlHead + `<p:sldMaster ` + p + `><p:cSld><p:spTree>` + tree +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title 1"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="274638"/><a:ext cx="8229600" cy="1143000"/></a:xfrm></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p/></p:txBody></p:sp>` +
			`</p:spTree></p:cSld><p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>` +
			`<p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst><p:txStyles><p:titleStyle/><p:bodyStyle/><p:otherStyle/></p:txStyles></p:sldMaster>`)},
		{"ppt/slideMasters/_rels/slideMaster1.xml.rels", rels(rel("rId1", "slideLayout", "../slideLayouts/slideLayout1.xml"), rel("rId2", "theme", "../theme/theme1.xml"))},
		{"ppt/theme/theme1.xml", []byte(theme)},
	}
}

func base(format string) pkg {
	switch format {
	case "docx":
		return docxParts()
	case "xlsx":
		return xlsxParts()
	}
	return pptxParts()
}

var mainPart = map[string]string{"docx": "word/document.xml", "xlsx": "xl/worksheets/sheet1.xml", "pptx": "ppt/slides/slide1.xml"}

// withDoctype puts a DTD on the main part and an entity reference where the
// probe text was.
func withDoctype(format string, p pkg, dtd, ref string) pkg {
	name := mainPart[format]
	d := string(p.get(name))
	d = strings.TrimPrefix(d, xmlHead)
	root := regexp.MustCompile(`<([\w:]+)`).FindStringSubmatch(d)[1]
	switch format {
	case "xlsx":
		d = strings.Replace(d, `<is><t>PROBE</t></is>`, `<is><t>`+ref+`</t></is>`, 1)
	case "docx":
		d = strings.Replace(d, probeText, ref, 1)
	default:
		d = strings.Replace(d, "PROBE title", ref, 1)
	}
	return p.set(name, []byte(`<?xml version="1.0"?>`+"\n"+`<!DOCTYPE `+root+` [`+dtd+`]>`+d))
}

// withExternal adds relationships that point off the package, at url: an
// image, a Word template, and a spreadsheet formula that fetches.
func withExternal(format string, p pkg, url string) pkg {
	ext := fmt.Sprintf(`<Relationship Id="rIdX9" Type="%s/image" Target="%s" TargetMode="External"/>`, nsRel, url)
	add := func(p pkg, name, item string) pkg {
		r := p.get(name)
		if r == nil {
			r = rels()
		}
		return p.set(name, bytes.Replace(r, []byte("</Relationships>"), []byte(item+"</Relationships>"), 1))
	}
	switch format {
	case "docx":
		p = add(p, "word/_rels/document.xml.rels", ext)
		pic := `<w:p><w:r><w:pict><v:shape xmlns:v="urn:schemas-microsoft-com:vml" style="width:10pt;height:10pt"><v:imagedata xmlns:r="` + nsRel + `" r:id="rIdX9"/></v:shape></w:pict></w:r></w:p>`
		p = p.set("word/document.xml", bytes.Replace(p.get("word/document.xml"), []byte("<w:sectPr"), []byte(pic+"<w:sectPr"), 1))
		p = add(p, "word/_rels/settings.xml.rels", fmt.Sprintf(`<Relationship Id="rIdT" Type="%s/attachedTemplate" Target="%s-template.dotm" TargetMode="External"/>`, nsRel, url))
		p = p.set("word/settings.xml", bytes.Replace(p.get("word/settings.xml"), []byte("<w:zoom"), []byte(`<w:attachedTemplate xmlns:r="`+nsRel+`" r:id="rIdT"/><w:zoom`), 1))
	case "pptx":
		p = add(p, "ppt/slides/_rels/slide1.xml.rels", ext)
		pic := `<p:pic><p:nvPicPr><p:cNvPr id="99" name="ext"/><p:cNvPicPr/><p:nvPr/></p:nvPicPr><p:blipFill><a:blip r:link="rIdX9"/><a:stretch><a:fillRect/></a:stretch></p:blipFill>` +
			`<p:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="914400" cy="914400"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr></p:pic>`
		p = p.set("ppt/slides/slide1.xml", bytes.Replace(p.get("ppt/slides/slide1.xml"), []byte("</p:spTree>"), []byte(pic+"</p:spTree>"), 1))
	case "xlsx":
		p = add(p, "xl/_rels/workbook.xml.rels", ext)
		p = p.set("xl/worksheets/sheet1.xml", bytes.Replace(p.get("xl/worksheets/sheet1.xml"), []byte("<f>A2*2</f>"), []byte(`<f>WEBSERVICE("`+url+`-ws")</f>`), 1))
	}
	return p
}

// withMacros adds a vbaProject.bin of random bytes and makes the main part
// macro-enabled. It returns the bytes, to compare after a save.
func withMacros(format string, p pkg, vba []byte) pkg {
	where := map[string]string{"docx": "word", "xlsx": "xl", "pptx": "ppt"}[format]
	main := map[string]string{"docx": "word/document.xml", "xlsx": "xl/workbook.xml", "pptx": "ppt/presentation.xml"}[format]
	mainCT := map[string]string{"docx": "application/vnd.ms-word.document.macroEnabled.main+xml",
		"xlsx": "application/vnd.ms-excel.sheet.macroEnabled.main+xml",
		"pptx": "application/vnd.ms-powerpoint.presentation.macroEnabled.main+xml"}[format]
	p = p.set(where+"/vbaProject.bin", vba)
	ct := string(p.get("[Content_Types].xml"))
	ct = regexp.MustCompile(`(PartName="/`+regexp.QuoteMeta(main)+`" ContentType=")[^"]+`).ReplaceAllString(ct, "${1}"+mainCT)
	ct = strings.Replace(ct, "</Types>", `<Default Extension="bin" ContentType="application/vnd.ms-office.vbaProject"/></Types>`, 1)
	p = p.set("[Content_Types].xml", []byte(ct))
	r := map[string]string{"docx": "word/_rels/document.xml.rels", "xlsx": "xl/_rels/workbook.xml.rels", "pptx": "ppt/_rels/presentation.xml.rels"}[format]
	return p.set(r, bytes.Replace(p.get(r), []byte("</Relationships>"), []byte(`<Relationship Id="rIdVBA" Type="http://schemas.microsoft.com/office/2006/relationships/vbaProject" Target="vbaProject.bin"/></Relationships>`), 1))
}

// bomb is the package with one more entry of size zeros, as an unreferenced
// part. With lie set, the central directory says the entry inflates to 1 KiB,
// so only inflating finds out.
func bomb(t testing.TB, p pkg, size int64, lie bool) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, x := range p {
		w, _ := z.Create(x.name)
		w.Write(x.data)
	}
	deflated, crc := spaces(t, size)
	w, err := z.CreateRaw(&zip.FileHeader{
		Name: "customXml/item9.xml", Method: zip.Deflate,
		CRC32: crc, CompressedSize64: uint64(len(deflated)), UncompressedSize64: uint64(size),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(deflated); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if !lie {
		return b.Bytes()
	}
	return lieAbout(t, b.Bytes(), "customXml/item9.xml", 1024)
}

// spaces is size bytes of spaces as a deflate stream, and their CRC-32. Compressing
// that much takes a race-built test about a minute, so one chunk is compressed and
// its compressed form repeated: every chunk after the first is only references to
// the spaces before it, which are spaces wherever they came from.
func spaces(t testing.TB, size int64) ([]byte, uint32) {
	t.Helper()
	const chunk = 1 << 20
	whole, rest := size/chunk, size%chunk
	if whole < 2 {
		t.Fatalf("a bomb of %d bytes is too small to repeat", size)
	}
	var b bytes.Buffer
	fw, err := flate.NewWriter(&b, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	block := bytes.Repeat([]byte{' '}, chunk)
	var ends [3]int
	for i := range ends {
		fw.Write(block)
		if err := fw.Flush(); err != nil {
			t.Fatal(err)
		}
		ends[i] = b.Len()
	}
	// The third chunk is the first with all of the window before it spaces.
	steady := bytes.Clone(b.Bytes()[ends[1]:ends[2]])
	fw.Write(block[:rest])
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	out := bytes.Clone(b.Bytes()[:ends[1]])
	for range whole - 2 {
		out = append(out, steady...)
	}
	out = append(out, b.Bytes()[ends[2]:]...)
	crc := uint32(0)
	for range whole {
		crc = crc32.Update(crc, crc32.IEEETable, block)
	}
	return out, crc32.Update(crc, crc32.IEEETable, block[:rest])
}

// lieAbout rewrites an entry's inflated size in the central directory. Its
// compressed bytes, and its data descriptor, stay as they are.
func lieAbout(t testing.TB, data []byte, name string, size uint32) []byte {
	t.Helper()
	out := bytes.Clone(data)
	cd := []byte{'P', 'K', 1, 2}
	for i := bytes.Index(out, cd); i >= 0; {
		nameLen := int(le16(out[i+28:]))
		if string(out[i+46:i+46+nameLen]) == name {
			put32(out[i+24:], size)
			return out
		}
		j := bytes.Index(out[i+4:], cd)
		if j < 0 {
			break
		}
		i += 4 + j
	}
	t.Fatalf("no entry %s", name)
	return nil
}

func le16(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 }
func put32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

func readZip(t testing.TB, data []byte) map[string][]byte {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name], err = io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}
