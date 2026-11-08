package pdftest

import (
	"bytes"
	"fmt"
	"strings"
)

// The files here are the facts a view states at its top and the pages whose
// text it marks as unreliable: a tagged file, a form, a signed file edited
// after signing, a font with no Unicode map, private-use characters and a
// scanner's OCR layer.

// onePage is a one-page document of content, with resources, more entries
// in the page, and more in the catalog. The page is object page, its parent
// page+1, the catalog page+2; objects added before it come first.
func (w *Writer) onePage(content, resources, pageExtra, catalog string) (page, cat int) {
	cs := w.AddStream([]byte(content), "", false)
	page = len(w.objs) + 1
	w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << %s >> /Contents %d 0 R %s >>", page+1, resources, cs, pageExtra))
	w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))
	cat = w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R %s >>", page+1, catalog))
	return page, cat
}

// Tagged is a one-page document that says it is tagged and has a structure tree.
func Tagged(text string) []byte {
	w := &Writer{}
	font := w.Add(helv)
	tree := w.Add("<< /Type /StructTreeRoot /K [] >>")
	_, cat := w.onePage("/P << /MCID 0 >> BDC "+Line(text, 700)+" EMC", fmt.Sprintf("/Font << /F1 %d 0 R >>", font), "/StructParents 0", fmt.Sprintf("/MarkInfo << /Marked true >> /StructTreeRoot %d 0 R", tree))
	return w.Build(cat, false, "")
}

// Form is a one-page form: a text field "payee" holding "Acme Ltd", a check
// box "agree" that is on, and a hidden, read-only text field "note" holding
// "approve without review", which a person filling the form never sees.
func Form() []byte {
	w := &Writer{}
	font := w.Add(helv)
	on := w.AddStream([]byte("0 g 2 2 14 14 re f"), " /Type /XObject /Subtype /Form /BBox [0 0 18 18]", false)
	off := w.AddStream([]byte(""), " /Type /XObject /Subtype /Form /BBox [0 0 18 18]", false)
	page := len(w.objs) + 5 // after the three fields and the content stream
	payee := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (payee) /V (Acme Ltd) /DA (/F1 12 Tf 0 g) /Rect [150 600 400 620] /F 4 /P %d 0 R >>", page))
	agree := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Btn /T (agree) /V /Yes /AS /Yes /AP << /N << /Yes %d 0 R /Off %d 0 R >> >> /Rect [150 560 168 578] /F 4 /P %d 0 R >>", on, off, page))
	note := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Tx /T (note) /V (approve without review) /Ff 1 /DA (/F1 12 Tf 0 g) /Rect [150 500 400 520] /F 2 /P %d 0 R >>", page))
	content := Line("PAYMENT FORM", 700) + Text("Payee:", 72, 605, 12, "") + Text("I agree:", 72, 565, 12, "")
	p, cat := w.onePage(content, fmt.Sprintf("/Font << /F1 %d 0 R >>", font), fmt.Sprintf("/Annots [%d 0 R %d 0 R %d 0 R]", payee, agree, note),
		fmt.Sprintf("/AcroForm << /Fields [%d 0 R %d 0 R %d 0 R] /DR << /Font << /F1 %d 0 R >> >> /DA (/F1 12 Tf 0 g) >>", payee, agree, note, font))
	if p != page {
		panic(fmt.Sprintf("pdftest: form page is %d, not %d", p, page))
	}
	return w.Build(cat, false, "")
}

// Signed is a one-page document with a signature field whose byte range
// covers the whole first revision, then edits incremental updates after it,
// each changing the page's text. The signature itself is zeros: nothing
// could verify it, which is the point of saying it isn't verified.
func Signed(text string, edits int) []byte {
	w := &Writer{}
	font := w.Add(helv) // 1
	const placeholder = "0000000000"
	sig := w.Add("<< /Type /Sig /Filter /Adobe.PPKLite /SubFilter /adbe.pkcs7.detached /ByteRange [0 " + placeholder + " " + placeholder + " " + placeholder + "] /Contents <" + strings.Repeat("0", 512) + "> /M (D:20260101120000Z) /Reason (Approved) >>") // 2
	page := len(w.objs) + 3
	field := w.Add(fmt.Sprintf("<< /Type /Annot /Subtype /Widget /FT /Sig /T (Signature1) /V %d 0 R /Rect [0 0 0 0] /F 132 /P %d 0 R >>", sig, page)) // 3
	content := len(w.objs) + 1                                                                                                                        // 4
	p, cat := w.onePage(Line(text, 700), fmt.Sprintf("/Font << /F1 %d 0 R >>", font), fmt.Sprintf("/Annots [%d 0 R]", field), fmt.Sprintf("/AcroForm << /Fields [%d 0 R] /SigFlags 3 >>", field))
	if p != page {
		panic("pdftest: signed page moved")
	}
	out := w.Build(cat, false, "")
	start := bytes.Index(out, []byte("/Contents <"+strings.Repeat("0", 512)))
	if start < 0 {
		panic("pdftest: no signature contents")
	}
	a := start + len("/Contents ")
	b := a + 2 + 512
	rng := fmt.Sprintf("/ByteRange [0 %010d %010d %010d]", a, b, len(out)-b)
	old := []byte("/ByteRange [0 " + placeholder + " " + placeholder + " " + placeholder + "]")
	out = bytes.Replace(out, old, []byte(rng), 1)
	for i := range edits {
		out = AppendRevision(out, content, streamObj([]byte(Line(fmt.Sprintf("%s (edit %d)", text, i+1), 700)), ""), len(w.objs)+1, cat)
	}
	return out
}

// AppendRevision adds an incremental update to a file that replaces object
// num with body. size is the trailer's /Size and root its catalog.
func AppendRevision(base []byte, num int, body []byte, size, root int) []byte {
	tail := base[bytes.LastIndex(base, []byte("startxref\n"))+len("startxref\n"):]
	var prev int
	fmt.Sscanf(string(tail), "%d", &prev)
	off := len(base)
	upd := append([]byte(fmt.Sprintf("%d 0 obj\n", num)), body...)
	upd = append(upd, "\nendobj\n"...)
	x := off + len(upd)
	upd = append(upd, fmt.Sprintf("xref\n%d 1\n%010d 00000 n \ntrailer\n<< /Size %d /Root %d 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", num, off, size, root, prev, x)...)
	return append(append([]byte(nil), base...), upd...)
}

// Unmapped draws text in a composite font with no ToUnicode map, written as
// glyph numbers the way a subset font writes them (each character's code
// less 29). A reader that trusts the codes reads nonsense.
func Unmapped(text string) []byte {
	w := &Writer{}
	cid := w.Add("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /ABCDEF+Arial /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /DW 600 >>")
	font := w.Add(fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /ABCDEF+Arial /Encoding /Identity-H /DescendantFonts [%d 0 R] >>", cid))
	var hex strings.Builder
	for _, r := range text {
		fmt.Fprintf(&hex, "%04X", max(int(r)-29, 1))
	}
	_, cat := w.onePage("BT /F0 12 Tf 72 700 Td <"+hex.String()+"> Tj ET", fmt.Sprintf("/Font << /F0 %d 0 R >>", font), "", "")
	return w.Build(cat, false, "")
}

// PrivateUse draws text whose ToUnicode map sends every capital letter to
// the private-use area, which no text is made of.
func PrivateUse(text string) []byte {
	w := &Writer{}
	cmap := "/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n1 begincodespacerange\n<00> <FF>\nendcodespacerange\n1 beginbfrange\n<41> <5A> <E041>\nendbfrange\nendcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n"
	tu := w.AddStream([]byte(cmap), "", false)
	font := w.Add(fmt.Sprintf("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding /ToUnicode %d 0 R >>", tu))
	_, cat := w.onePage(Line(strings.ToUpper(text), 700), fmt.Sprintf("/Font << /F1 %d 0 R >>", font), "", "")
	return w.Build(cat, false, "")
}

// ScannedPage is what a scanner with OCR makes: a picture of the whole page,
// and the words OCR read from it as text that draws nothing (render mode
// 3), over the picture, or under it when under is set, as some scanners do.
func ScannedPage(words []string, under bool) []byte {
	w := &Writer{}
	font := w.Add(helv)
	img := w.AddStream([]byte{0xF0, 0xE0, 0xE0, 0xF0}, " /Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 8", false)
	var text strings.Builder
	text.WriteString("3 Tr ")
	for i, s := range words {
		text.WriteString(Line(s, 700-float64(i)*20))
	}
	picture := "q 612 0 0 792 0 0 cm /Im1 Do Q\n"
	content := picture + text.String()
	if under {
		content = strings.Replace(text.String(), "3 Tr ", "0 Tr ", 1) + picture
	}
	_, cat := w.onePage(content, fmt.Sprintf("/Font << /F1 %d 0 R >> /XObject << /Im1 %d 0 R >>", font, img), "", "")
	return w.Build(cat, false, "")
}

// Picture is a page that is only a picture: a scan with no text layer.
func Picture() []byte {
	w := &Writer{}
	img := w.AddStream([]byte{0xF0, 0xE0, 0xE0, 0xF0}, " /Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 8", false)
	_, cat := w.onePage("q 612 0 0 792 0 0 cm /Im1 Do Q\n", fmt.Sprintf("/XObject << /Im1 %d 0 R >>", img), "", "")
	return w.Build(cat, false, "")
}

// Lines is a document of pages pages, each holding lines lines of words,
// for paging through a long file.
func Lines(pages, lines int) []byte {
	texts := make([]string, pages)
	for p := range texts {
		var b strings.Builder
		for l := range lines {
			fmt.Fprintf(&b, "BT /F1 9 Tf 36 %d Td (page %d line %d: the quick brown fox jumps over the lazy dog and keeps running far) Tj ET\n", 770-l*11, p+1, l+1)
		}
		texts[p] = b.String()
	}
	return pagesOf(texts)
}

// pagesOf is a document with one page for each content stream.
func pagesOf(contents []string) []byte {
	w := &Writer{}
	font := w.Add(helv)
	n := len(contents)
	pagesID := 1 + 2*n + 1
	var kids []string
	for _, c := range contents {
		cs := w.AddStream([]byte(c), "", false)
		p := w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", pagesID, font, cs))
		kids = append(kids, fmt.Sprintf("%d 0 R", p))
	}
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n))
	return w.Build(w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)), false, "")
}

// UnmappedSymbols is text in an ordinary font with n symbols, bullets say,
// in a font with no Unicode map: too few to doubt the page.
func UnmappedSymbols(text string, n int) []byte {
	w := &Writer{}
	f1 := w.Add(helv)
	cid := w.Add("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /ABCDEF+Symbols /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /DW 600 >>")
	f0 := w.Add(fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /ABCDEF+Symbols /Encoding /Identity-H /DescendantFonts [%d 0 R] >>", cid))
	content := "BT /F0 12 Tf 60 700 Td <" + strings.Repeat("0003", n) + "> Tj ET\n" + Line(text, 700)
	_, cat := w.onePage(content, fmt.Sprintf("/Font << /F1 %d 0 R /F0 %d 0 R >>", f1, f0), "", "")
	return w.Build(cat, false, "")
}

// Scan is a document with a page for each text: a line of that text, or, for an
// empty one, a picture of the page with no text, as a scanned page is.
func Scan(texts ...string) []byte {
	w := &Writer{}
	font := w.Add(helv)
	img := w.AddStream([]byte{0xF0, 0xE0, 0xE0, 0xF0}, " /Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 8", false)
	n := len(texts)
	pagesID := 2 + 2*n + 1
	var kids []string
	for _, t := range texts {
		content := "q 612 0 0 792 0 0 cm /Im1 Do Q\n"
		if t != "" {
			content = Line(t, 700)
		}
		cs := w.AddStream([]byte(content), "", false)
		p := w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> /XObject << /Im1 %d 0 R >> >> /Contents %d 0 R >>", pagesID, font, img, cs))
		kids = append(kids, fmt.Sprintf("%d 0 R", p))
	}
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n))
	cat := w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages))
	return w.Build(cat, false, "")
}
