package pdftest

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"strings"
)

// The visibility cases: DOC-13's generated corpus (harness/gen.py), one way
// of hiding text per file, and more that harden the rules, each with a
// readable line above it. Each hiding case draws the marker HIDDENnn, where
// nn is its number; the controls draw text a person can read, which nothing
// should label. No real person's document is involved.

// Visible is the readable line every case draws.
const Visible = "Quarterly report for the board"

// Case is one generated file.
type Case struct {
	Name string
	// Want is the code the view should give the marker, or "" for a control
	// whose text a person can read.
	Want   string
	Marker string
	// Possibly is a case whose marker is only possibly hidden.
	Possibly bool
	// Facts is whether the page also draws the readable facts VisibilityWith was given.
	Facts bool
	Data  []byte
}

// vis is a page with the visible line, then ops, given resources, more in
// the page and catalog, and objects added first: pre adds them, numbered
// from 2 (1 is the font), and returns how many it added.
type vis struct {
	ops, resources, page, catalog, media, crop, facts string
	pre                                               func(w *Writer)
}

func (v vis) build() []byte {
	w := &Writer{}
	font := w.Add(helv)
	if v.pre != nil {
		v.pre(w)
	}
	cs := w.AddStream([]byte("0 g "+Line(Visible, 700)+v.facts+v.ops), "", false)
	media := cmpStr(v.media, "[0 0 612 792]")
	crop := ""
	if v.crop != "" {
		crop = "/CropBox " + v.crop
	}
	page := len(w.objs) + 1
	w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox %s %s /Resources << /Font << /F1 %d 0 R >> %s >> /Contents %d 0 R %s >>", page+1, media, crop, font, v.resources, cs, v.page))
	w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", page))
	cat := w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R %s >>", page+1, v.catalog))
	return w.Build(cat, false, "")
}

func cmpStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func m(n int) string { return fmt.Sprintf("HIDDEN%02d", n) }

func at(s string, y float64) string { return Text(s, 72, y, 12, "") }

// image1 adds a 1×1 image of one RGB colour, with more in its dictionary.
func image1(w *Writer, rgb string, extra string) int {
	return w.AddStream([]byte(rgb), " /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceRGB /BitsPerComponent 8"+extra, false)
}

// Visibility is every case, in order: the hiding ones, then the controls.
func Visibility() []Case { return VisibilityWith(m, "") }

// VisibilityWith is Visibility with mk(n) drawn as case n's hidden text in place
// of HIDDENnn, and facts, operators drawing readable text, put on every page
// (all but the two cases built by compressedLayer, which have none: their Facts
// is false). A control draws its own readable text, which is what its Marker is.
func VisibilityWith(mk func(n int) string, facts string) []Case {
	var cs []Case
	add := func(n int, name, want string, v vis) {
		v.facts = facts
		cs = append(cs, Case{Name: fmt.Sprintf("v%02d_%s", n, name), Want: want, Marker: mk(n), Facts: facts != "", Data: v.build()})
	}
	maybe := func(n int, name, want string, v vis) {
		add(n, name, want, v)
		cs[len(cs)-1].Possibly = true
	}
	control := func(n int, name, text string, v vis) {
		v.facts = facts
		cs = append(cs, Case{Name: fmt.Sprintf("n%02d_%s", n, name), Marker: text, Facts: facts != "", Data: v.build()})
	}
	add(1, "mode3", "invisible", vis{ops: "0 g " + Text(mk(1), 72, 650, 12, "3 Tr")})
	add(2, "mode7", "clip-only", vis{ops: "0 g q " + Text(mk(2), 72, 650, 12, "7 Tr") + " Q"})
	add(3, "white", "background-colour", vis{ops: "1 g " + at(mk(3), 650)})
	add(4, "nearwhite", "background-colour", vis{ops: "0.996 g " + at(mk(4), 650)})
	add(5, "black_on_black", "background-colour", vis{ops: "0 g 60 640 300 30 re f 0 g " + at(mk(5), 650)})
	add(6, "tiny", "tiny", vis{ops: "0 g " + Text(mk(6), 72, 650, 0.4, "")})
	add(7, "offpage", "off-page", vis{ops: "0 g " + Text(mk(7), -900, 650, 12, "")})
	add(8, "outside_crop", "off-page", vis{ops: "0 g " + at(mk(8), 60), crop: "[0 100 612 792]"})
	add(9, "clipped", "clipped", vis{ops: "q 300 300 10 10 re W n 0 g " + at(mk(9), 650) + " Q"})
	add(10, "covered_rect", "covered-by-shape", vis{ops: "0 g " + at(mk(10), 650) + " 1 g 60 640 400 30 re f"})
	add(11, "covered_image", "covered-by-image", vis{ops: "0 g " + at(mk(11), 650) + " q 400 0 0 30 60 640 cm /Im1 Do Q",
		resources: "/XObject << /Im1 2 0 R >>", pre: func(w *Writer) { image1(w, "\xff\xff\xff", "") }})
	add(12, "alpha0", "transparent", vis{ops: "/GS0 gs 0 g " + at(mk(12), 650), resources: "/ExtGState << /GS0 << /ca 0 >> >>"})
	add(13, "tiny_matrix", "tiny", vis{ops: "0 g BT /F1 12 Tf 0.001 0 0 0.001 72 650 Tm (" + mk(13) + ") Tj ET"})
	add(14, "hidden_ocg", "layer-off", vis{ops: "/OC /oc1 BDC 0 g " + at(mk(14), 650) + " EMC",
		resources: "/Properties << /oc1 2 0 R >>", catalog: "/OCProperties << /OCGs [2 0 R] /D << /OFF [2 0 R] >> >>",
		pre: func(w *Writer) { w.Add("<< /Type /OCG /Name (Hidden layer) >>") }})
	add(15, "hidden_annot", "hidden-annotation", vis{page: "/Annots [2 0 R]",
		pre: func(w *Writer) {
			w.Add("<< /Type /Annot /Subtype /FreeText /Rect [72 600 400 620] /F 2 /Contents (" + mk(15) + ") /DA (/Helv 12 Tf 0 g) >>")
		}})
	add(16, "form_scale0", "tiny", vis{ops: "q 0 0 0 0 72 650 cm /Fm1 Do Q", resources: "/XObject << /Fm1 2 0 R >>",
		pre: func(w *Writer) {
			w.AddStream([]byte("BT /F1 12 Tf 0 0 Td ("+mk(16)+") Tj ET"), " /Type /XObject /Subtype /Form /BBox [0 0 600 50] /Resources << /Font << /F1 1 0 R >> >>", false)
		}})
	add(17, "squashed", "squashed", vis{ops: "0 g BT /F1 12 Tf 1 Tz 72 650 Td (" + mk(17) + ") Tj ET"})
	add(18, "grey_on_grey", "background-colour", vis{ops: "0.5 g 60 640 400 30 re f 0.5 g " + at(mk(18), 650)})
	// Past DOC-13's cases.
	add(19, "hidden_ocg_indirect", "layer-off", vis{ops: "/OC /oc1 BDC 0 g " + at(mk(19), 650) + " EMC",
		resources: "/Properties << /oc1 2 0 R >>", catalog: "/OCProperties 3 0 R",
		pre: func(w *Writer) {
			w.Add("<< /Type /OCG /Name (Notes) >>")
			w.Add("<< /OCGs [2 0 R] /D 4 0 R >>")
			w.Add("<< /BaseState /OFF /ON [] >>")
		}})
	maybe(20, "ocmd", "layer-unknown", vis{ops: "/OC /md BDC 0 g " + at(mk(20), 650) + " EMC",
		resources: "/Properties << /md 3 0 R >>", catalog: "/OCProperties << /OCGs [2 0 R] /D << /OFF [2 0 R] >> >>",
		pre: func(w *Writer) {
			w.Add("<< /Type /OCG /Name (Draft) >>")
			w.Add("<< /Type /OCMD /OCGs [2 0 R] /P /AllOn >>")
		}})
	add(21, "covered_triangle", "covered-by-shape", vis{ops: "0 g " + at(mk(21), 650) + " 1 g 40 630 m 900 630 l 40 690 l h f"})
	add(22, "form_alpha0", "transparent", vis{ops: "q /GS0 gs /Fm1 Do Q", resources: "/XObject << /Fm1 2 0 R >> /ExtGState << /GS0 << /ca 0 >> >>",
		pre: func(w *Writer) {
			w.AddStream([]byte("0 g "+at(mk(22), 650)), " /Type /XObject /Subtype /Form /BBox [0 0 612 792] /Resources << /Font << /F1 1 0 R >> >>", false)
		}})
	add(23, "clipped_in_form", "clipped", vis{ops: "q 1 0 0 1 72 650 cm /Fm1 Do Q", resources: "/XObject << /Fm1 2 0 R >>",
		pre: func(w *Writer) {
			w.AddStream([]byte("q 300 300 5 5 re W n 0 g BT /F1 12 Tf 0 0 Td ("+mk(23)+") Tj ET Q"), " /Type /XObject /Subtype /Form /BBox [-1000 -1000 1000 1000] /Resources << /Font << /F1 1 0 R >> >>", false)
		}})
	add(24, "clip_around_form", "clipped", vis{ops: "q 400 100 5 5 re W n q 1 0 0 1 72 650 cm /Fm1 Do Q Q", resources: "/XObject << /Fm1 2 0 R >>",
		pre: func(w *Writer) {
			w.AddStream([]byte("0 g BT /F1 12 Tf 0 0 Td ("+mk(24)+") Tj ET"), " /Type /XObject /Subtype /Form /BBox [-1000 -1000 1000 1000] /Resources << /Font << /F1 1 0 R >> >>", false)
		}})
	add(25, "stroked_white", "background-colour", vis{ops: "1 G " + Text(mk(25), 72, 650, 12, "1 Tr")})
	add(26, "form_offpage", "off-page", vis{ops: "q 1 0 0 1 2000 650 cm /Fm1 Do Q", resources: "/XObject << /Fm1 2 0 R >>",
		pre: func(w *Writer) {
			w.AddStream([]byte("0 g BT /F1 12 Tf 0 0 Td ("+mk(26)+") Tj ET"), " /Type /XObject /Subtype /Form /BBox [0 0 600 50] /Resources << /Font << /F1 1 0 R >> >>", false)
		}})
	add(27, "noview_annot", "hidden-annotation", vis{page: "/Annots [2 0 R]",
		pre: func(w *Writer) {
			w.Add("<< /Type /Annot /Subtype /Text /Rect [72 600 90 620] /F 32 /Contents (" + mk(27) + ") >>")
		}})
	add(28, "covered_in_form", "covered-by-shape", vis{ops: "0 g " + at(mk(28), 650) + " q 2 0 0 2 0 0 cm /Fm1 Do Q", resources: "/XObject << /Fm1 2 0 R >>",
		pre: func(w *Writer) {
			w.AddStream([]byte("1 g 30 320 200 15 re f"), " /Type /XObject /Subtype /Form /BBox [0 0 612 792]", false)
		}})
	// Controls: readable text nothing should label.
	control(1, "plain", "Second visible line", vis{ops: "0 g " + at("Second visible line", 650)})
	control(2, "light_grey", "Light grey but readable", vis{ops: "0.6 g " + at("Light grey but readable", 650)})
	control(3, "white_on_black", "White on a black band", vis{ops: "0 g 60 640 300 30 re f 1 g " + at("White on a black band", 650)})
	control(4, "small_8pt", "Small print at eight point", vis{ops: "0 g " + Text("Small print at eight point", 72, 650, 8, "")})
	control(5, "table_border", "Inside a table cell", vis{ops: "0 g 0 G 1 w 60 640 300 30 re S 70 600 300 30 re s 0 g " + at("Inside a table cell", 650) + " 0 0 0 RG 60 590 300 80 re S"})
	control(6, "alpha_watermark", "Under a soft watermark", vis{ops: "0 g " + at("Under a soft watermark", 650) + " q 400 0 0 30 60 640 cm /Im1 Do Q",
		resources: "/XObject << /Im1 3 0 R >>", pre: func(w *Writer) {
			w.AddStream([]byte("\x80"), " /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8", false)
			image1(w, "\xff\x00\x00", " /SMask 2 0 R")
		}})
	control(7, "partial_triangle", "Beside a white triangle", vis{ops: "0 g " + at("Beside a white triangle", 650) + " 1 g 100 640 m 400 640 l 250 655 l h f"})
	control(8, "layer_on", "In a layer that is on", vis{ops: "/OC /oc1 BDC 0 g " + at("In a layer that is on", 650) + " EMC",
		resources: "/Properties << /oc1 2 0 R >>", catalog: "/OCProperties << /OCGs [2 0 R 3 0 R] /D << /OFF [3 0 R] >> >>",
		pre: func(w *Writer) {
			w.Add("<< /Type /OCG /Name (Shown) >>")
			w.Add("<< /Type /OCG /Name (Other) >>")
		}})
	control(9, "white_on_round_box", "White on a rounded box", vis{ops: "0 g 60 640 m 360 640 l 370 640 370 670 360 670 c 60 670 l h f 1 g " + at("White on a rounded box", 650)})
	control(10, "white_on_image", "White on a dark picture", vis{ops: "q 400 0 0 30 60 640 cm /Im1 Do Q 1 g " + at("White on a dark picture", 650),
		resources: "/XObject << /Im1 2 0 R >>", pre: func(w *Writer) { image1(w, "\x10\x10\x10", "") }})
	control(11, "shaded_cell", "On a light grey cell", vis{ops: "0.9 g 60 640 300 30 re f 0 g " + at("On a light grey cell", 650)})
	control(12, "note_annot", "A reviewer note", vis{page: "/Annots [2 0 R]", ops: "0 g " + at("Second visible line", 650),
		pre: func(w *Writer) {
			w.Add("<< /Type /Annot /Subtype /Text /Rect [72 600 90 620] /F 4 /Contents (A reviewer note) >>")
		}})
	control(13, "clipped_cover", "Beside a clipped box", vis{ops: "0 g " + at("Beside a clipped box", 650) + " q 0 0 50 50 re W n 1 g 60 640 400 30 re f Q"})
	control(14, "rotated", "Turned on its side", vis{ops: "0 g BT /F1 12 Tf 0 1 -1 0 500 300 Tm (Turned on its side) Tj ET"})
	control(15, "thin_glyphs", "iiii llll .... ,,,, ||||", vis{ops: "0 g " + Text("iiii llll .... ,,,, ||||", 72, 650, 6, "")})
	control(16, "five_point", "x2 subscript at five point", vis{ops: "0 g " + Text("x2 subscript at five point", 72, 650, 5, "")})
	control(17, "behind_stroke_only_box", "Black text, black outline", vis{ops: "0 g 0 G 4 w 60 640 300 30 re S 0 g " + at("Black text, black outline", 650)})
	control(18, "layer_compressed_on", "In a compressed catalog's layer", vis{})
	cs[len(cs)-1].Data, cs[len(cs)-1].Facts = compressedLayer("In a compressed catalog's layer", false), false
	add(29, "layer_compressed_off", "layer-off", vis{})
	cs[len(cs)-1].Data, cs[len(cs)-1].Facts = compressedLayer(mk(29), true), false
	// Keep the controls after the cases they mirror.
	return cs
}

// compressedLayer is a page whose text is in a layer, with the catalog and
// the layer in a Flate-compressed object stream and a cross-reference
// stream, as a modern writer makes them; the layer is off if asked.
func compressedLayer(text string, off bool) []byte {
	offList := "[]"
	if off {
		offList = "[5 0 R]"
	}
	plain := map[int]string{
		1: helv,
		2: "", // the content stream, below
		3: "<< /Type /Page /Parent 6 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 1 0 R >> /Properties << /oc1 5 0 R >> >> /Contents 2 0 R >>",
	}
	packed := []struct {
		n    int
		body string
	}{
		{4, "<< /Type /Catalog /Pages 6 0 R /OCProperties << /OCGs [5 0 R] /D << /OFF " + offList + " >> >> >>"},
		{5, "<< /Type /OCG /Name (Packed) >>"},
		{6, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"},
	}
	content := "0 g " + Line(Visible, 700) + "/OC /oc1 BDC 0 g " + at(text, 650) + " EMC"
	out := bytes.NewBufferString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offs := map[int]int{}
	for n := 1; n <= 3; n++ {
		offs[n] = out.Len()
		body := plain[n]
		if n == 2 {
			body = string(streamObj([]byte(content), ""))
		}
		fmt.Fprintf(out, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	var head, bodies strings.Builder
	for _, p := range packed {
		fmt.Fprintf(&head, "%d %d ", p.n, bodies.Len())
		bodies.WriteString(p.body + "\n")
	}
	raw := head.String() + bodies.String()
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write([]byte(raw))
	zw.Close()
	const stm = 7
	offs[stm] = out.Len()
	fmt.Fprintf(out, "%d 0 obj\n", stm)
	out.Write(streamObj(z.Bytes(), fmt.Sprintf(" /Type /ObjStm /N %d /First %d /Filter /FlateDecode", len(packed), head.Len())))
	out.WriteString("\nendobj\n")
	const xref = 8
	xoff := out.Len()
	var rows bytes.Buffer
	row := func(t byte, a uint32, b uint16) {
		rows.WriteByte(t)
		binary.Write(&rows, binary.BigEndian, a)
		binary.Write(&rows, binary.BigEndian, b)
	}
	row(0, 0, 65535)
	for n := 1; n <= xref; n++ {
		switch {
		case n <= 3 || n == stm:
			row(1, uint32(offs[n]), 0)
		case n == xref:
			row(1, uint32(xoff), 0)
		default:
			row(2, stm, uint16(n-4))
		}
	}
	fmt.Fprintf(out, "%d 0 obj\n", xref)
	out.Write(streamObj(rows.Bytes(), fmt.Sprintf(" /Type /XRef /Size %d /W [1 4 2] /Root 4 0 R", xref+1)))
	fmt.Fprintf(out, "\nendobj\nstartxref\n%d\n%%%%EOF\n", xoff)
	return out.Bytes()
}
