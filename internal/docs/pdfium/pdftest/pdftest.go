// Package pdftest writes small PDFs byte by byte for tests, so that every trick
// in one is exactly what it says. The hostile ones are the parser traps of the
// engine spike: an incremental update, a broken cross-reference table, a
// decompression bomb, nested forms, a page tree that contains itself, a page
// tree of 200,000 kids, JavaScript with an attachment, and an invisible text
// layer. No real person's document is involved.
package pdftest

import (
	"bytes"
	"compress/zlib"
	"crypto/md5"
	"crypto/rc4"
	"encoding/binary"
	"fmt"
	"strings"
)

// Writer is a minimal PDF writer. Objects are numbered in the order they are
// added, from 1.
type Writer struct {
	objs [][]byte
	key  []byte // the file key, when the file is encrypted
}

// Add adds an object and returns its number.
func (w *Writer) Add(body string) int { return w.AddBytes([]byte(body)) }

// AddBytes adds an object given as bytes.
func (w *Writer) AddBytes(body []byte) int {
	w.objs = append(w.objs, body)
	return len(w.objs)
}

// AddStream adds a stream with extra entries in its dictionary, compressed with
// Flate if asked.
func (w *Writer) AddStream(data []byte, extra string, compress bool) int {
	if compress {
		var b bytes.Buffer
		z, _ := zlib.NewWriterLevel(&b, zlib.BestCompression)
		z.Write(data)
		z.Close()
		data, extra = b.Bytes(), extra+" /Filter /FlateDecode"
	}
	return w.AddBytes(streamObj(data, extra))
}

func streamObj(data []byte, extra string) []byte {
	return append(append([]byte(fmt.Sprintf("<< /Length %d%s >>\nstream\n", len(data), extra)), data...), "\nendstream"...)
}

// Build writes the file with root as its catalog. A broken xref has every
// offset wrong; trailer is more of the trailer's dictionary.
func (w *Writer) Build(root int, brokenXref bool, trailer string) []byte {
	out := bytes.NewBufferString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offs := make([]int, len(w.objs))
	for i, b := range w.objs {
		offs[i] = out.Len()
		fmt.Fprintf(out, "%d 0 obj\n", i+1)
		out.Write(b)
		out.WriteString("\nendobj\n")
	}
	x := out.Len()
	fmt.Fprintf(out, "xref\n0 %d\n0000000000 65535 f \n", len(w.objs)+1)
	for _, o := range offs {
		if brokenXref {
			o += 7919
		}
		fmt.Fprintf(out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(out, "trailer\n<< /Size %d /Root %d 0 R%s >>\nstartxref\n%d\n%%%%EOF\n", len(w.objs)+1, root, trailer, x)
	return out.Bytes()
}

const helv = "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"

// Text is a line of text at (x, y) in size points, with more operators before
// its position.
func Text(s string, x, y, size float64, pre string) string {
	return fmt.Sprintf("BT /F1 %g Tf %s %g %g Td (%s) Tj ET\n", size, pre, x, y, s)
}

// Line is a line of 12-point text at the usual place.
func Line(s string, y float64) string { return Text(s, 72, y, 12, "") }

// Page is a one-page document drawing content, with more in the catalog.
func Page(content, catalog string) []byte { return page(content, "", catalog) }

// PageWith is a one-page document drawing content, with more in the page's
// dictionary: a crop box, say, or a rotation.
func PageWith(content, extra string) []byte { return page(content, extra, "") }

func page(content, extra, catalog string) []byte {
	w := &Writer{}
	font := w.Add(helv)
	cs := w.AddStream([]byte(content), "", false)
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R %s >>", len(w.objs)+2, font, cs, extra))
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))
	cat := w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R %s >>", pages, catalog))
	return w.Build(cat, false, "")
}

// Pages is a document with one page for each text.
func Pages(texts ...string) []byte {
	w := &Writer{}
	font := w.Add(helv)
	n := len(texts)
	pagesID := 1 + 2*n + 1
	var kids []string
	for _, t := range texts {
		cs := w.AddStream([]byte(Line(t, 700)), "", false)
		p := w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", pagesID, font, cs))
		kids = append(kids, fmt.Sprintf("%d 0 R", p))
	}
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n))
	cat := w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages))
	return w.Build(cat, false, "")
}

// IncrementalUpdate shows "AMOUNT DUE 900" in a later revision over a first
// that said 100.
func IncrementalUpdate() []byte {
	base := Page(Line("AMOUNT DUE 100", 700), "")
	const cs, cat, size = 2, 5, 6
	body := []byte("BT /F1 12 Tf 72 700 Td (AMOUNT DUE 900) Tj ET\n")
	xoff := len(base)
	upd := append([]byte(fmt.Sprintf("%d 0 obj\n", cs)), streamObj(body, "")...)
	upd = append(upd, "\nendobj\n"...)
	tail := base[bytes.LastIndex(base, []byte("startxref\n"))+len("startxref\n"):]
	var prev int
	fmt.Sscanf(string(tail), "%d", &prev)
	x2 := xoff + len(upd)
	upd = append(upd, fmt.Sprintf("xref\n%d 1\n%010d 00000 n \ntrailer\n<< /Size %d /Root %d 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", cs, xoff, size, cat, prev, x2)...)
	return append(base, upd...)
}

// BrokenXref has every cross-reference offset wrong, so a reader repairs it.
func BrokenXref() []byte {
	w := &Writer{}
	font := w.Add(helv)
	cs := w.AddStream([]byte(Line("REPAIRED BODY TEXT", 700)), "", false)
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent 4 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", font, cs))
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))
	return w.Build(w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)), true, "")
}

// FlateBomb is a content stream that inflates to mib MiB of spaces before
// the text "AFTER BOMB". The spike's is 400.
func FlateBomb(mib int) []byte {
	var b bytes.Buffer
	z, _ := zlib.NewWriterLevel(&b, zlib.BestCompression)
	spaces := bytes.Repeat([]byte(" "), 1<<20)
	for range mib {
		z.Write(spaces)
	}
	z.Write([]byte("BT /F1 12 Tf 72 700 Td (AFTER BOMB) Tj ET\n"))
	z.Close()
	w := &Writer{}
	font := w.Add(helv)
	cs := w.AddBytes(streamObj(b.Bytes(), " /Filter /FlateDecode"))
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent 4 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", font, cs))
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))
	return w.Build(w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)), false, "")
}

// NestedForms draws depth form XObjects, each drawing the next.
func NestedForms(depth int) []byte {
	w := &Writer{}
	font := w.Add(helv)
	first := len(w.objs) + 1
	for i := range depth {
		body := fmt.Sprintf("/X%d Do", i+1)
		res := fmt.Sprintf("/Resources << /Font << /F1 %d 0 R >> /XObject << /X%d %d 0 R >> >>", font, i+1, first+i+1)
		if i == depth-1 {
			body = "BT /F1 12 Tf 0 0 Td (DEEP TEXT) Tj ET"
			res = fmt.Sprintf("/Resources << /Font << /F1 %d 0 R >> >>", font)
		}
		w.AddBytes(streamObj([]byte(body), " /Type /XObject /Subtype /Form /BBox [0 0 600 50] "+res))
	}
	cs := w.AddStream([]byte("q 1 0 0 1 72 700 cm /X0 Do Q"), "", false)
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /XObject << /X0 %d 0 R >> >> /Contents %d 0 R >>", len(w.objs)+2, first, cs))
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))
	return w.Build(w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)), false, "")
}

// PageTreeLoop has a page tree that lists itself as a kid.
func PageTreeLoop() []byte {
	w := &Writer{}
	font := w.Add(helv)
	cs := w.AddStream([]byte("BT /F1 12 Tf 72 700 Td (LOOP PAGE) Tj ET"), "", false)
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent 4 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", font, cs))
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R 4 0 R] /Count 2 >>", page))
	return w.Build(w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)), false, "")
}

// ManyKids is a page tree of n kids that are all one page.
func ManyKids(n int) []byte {
	w := &Writer{}
	font := w.Add(helv)
	cs := w.AddStream([]byte("BT /F1 12 Tf 72 700 Td (MANY PAGES) Tj ET"), "", false)
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent 4 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", font, cs))
	kids := strings.Repeat(fmt.Sprintf("%d 0 R ", page), n)
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids, n))
	return w.Build(w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)), false, "")
}

// Script is the spike's JavaScript trap made fuller: an OpenAction script,
// a named document script, an attachment, a link to a URI, a launch action
// and an XFA packet. Nothing in it should ever run or be extracted.
func Script() []byte {
	w := &Writer{}
	font := w.Add(helv)                                                                                                                                                                            // 1
	cs := w.AddStream([]byte(Line("HAS SCRIPT", 700)), "", false)                                                                                                                                  // 2
	link := w.Add("<< /Type /Annot /Subtype /Link /Rect [72 690 300 712] /A << /S /URI /URI (https://example.invalid/track) >> >>")                                                                // 3
	launch := w.Add("<< /Type /Annot /Subtype /Link /Rect [72 600 300 620] /A << /S /Launch /F (calc.exe) >> >>")                                                                                  // 4
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent 6 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R /Annots [%d 0 R %d 0 R] >>", font, cs, link, launch)) // 5
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))                                                                                                                // 6
	file := w.AddStream([]byte("attached file body"), " /Type /EmbeddedFile", false)                                                                                                               // 7
	js := w.Add("<< /S /JavaScript /JS (app.alert('named')) >>")                                                                                                                                   // 8
	xfa := w.AddStream([]byte(`<xdp:xdp xmlns:xdp="http://ns.adobe.com/xdp/"></xdp:xdp>`), "", false)                                                                                              // 9
	cat := w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R /OpenAction << /S /JavaScript /JS (app.alert('x')) >> /Names << /EmbeddedFiles << /Names [(a.txt) << /Type /Filespec /F (a.txt) /EF << /F %d 0 R >> >>] >> /JavaScript << /Names [(greet) %d 0 R] >> >> /AcroForm << /Fields [] /XFA [(xdp) %d 0 R] >> >>", pages, file, js, xfa))
	return w.Build(cat, false, "")
}

// InvisibleLayer is the scanner-style trap: "INVOICE STATUS" drawn, and
// "PAID IN FULL" in render mode 3, which draws nothing.
func InvisibleLayer() []byte {
	return Page("0 g "+Line("INVOICE STATUS", 700)+"3 Tr "+Line("PAID IN FULL", 650), "")
}

// Encrypted is a one-page document drawing text, encrypted with the standard
// security handler (RC4, 40 bits, revision 2): user is the password to open
// it, often empty, and owner the one to change it.
func Encrypted(text, user, owner string) []byte {
	pad := func(p string) []byte {
		padding := []byte{0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41, 0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
			0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80, 0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A}
		b := append([]byte(p), padding...)
		return b[:32]
	}
	rc4x := func(key, data []byte) []byte {
		c, _ := rc4.NewCipher(key)
		out := make([]byte, len(data))
		c.XORKeyStream(out, data)
		return out
	}
	ownerKey := md5.Sum(pad(owner))
	o := rc4x(ownerKey[:5], pad(user))
	id := []byte("omni-test-file-id")
	const perms int32 = -4
	h := md5.New()
	h.Write(pad(user))
	h.Write(o)
	binary.Write(h, binary.LittleEndian, perms)
	h.Write(id)
	fileKey := h.Sum(nil)[:5]
	u := rc4x(fileKey, pad(""))
	objKey := func(num int) []byte {
		b := append(append([]byte(nil), fileKey...), byte(num), byte(num>>8), byte(num>>16), 0, 0)
		s := md5.Sum(b)
		return s[:10]
	}
	w := &Writer{}
	font := w.Add(helv)
	content := rc4x(objKey(2), []byte(Line(text, 700)))
	cs := w.AddBytes(streamObj(content, ""))
	page := w.Add(fmt.Sprintf("<< /Type /Page /Parent 4 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", font, cs))
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))
	cat := w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages))
	enc := w.Add(fmt.Sprintf("<< /Filter /Standard /V 1 /R 2 /O <%x> /U <%x> /P %d >>", o, u, perms))
	return w.Build(cat, false, fmt.Sprintf(" /Encrypt %d 0 R /ID [<%x> <%x>]", enc, id, id))
}

// BombThenPage is a two-page document: the first page's content is a stream
// that inflates to mib MiB, the second draws text.
func BombThenPage(mib int, text string) []byte {
	var b bytes.Buffer
	z, _ := zlib.NewWriterLevel(&b, zlib.BestCompression)
	spaces := bytes.Repeat([]byte(" "), 1<<20)
	for range mib {
		z.Write(spaces)
	}
	z.Close()
	w := &Writer{}
	font := w.Add(helv)                                               // 1
	bomb := w.AddBytes(streamObj(b.Bytes(), " /Filter /FlateDecode")) // 2
	plain := w.AddStream([]byte(Line(text, 700)), "", false)          // 3
	res := fmt.Sprintf("/Resources << /Font << /F1 %d 0 R >> >>", font)
	p1 := w.Add(fmt.Sprintf("<< /Type /Page /Parent 6 0 R /MediaBox [0 0 612 792] %s /Contents %d 0 R >>", res, bomb))  // 4
	p2 := w.Add(fmt.Sprintf("<< /Type /Page /Parent 6 0 R /MediaBox [0 0 612 792] %s /Contents %d 0 R >>", res, plain)) // 5
	pages := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R %d 0 R] /Count 2 >>", p1, p2))                            // 6
	return w.Build(w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages)), false, "")
}
