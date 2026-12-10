package docs

import (
	"fmt"
	"strconv"
	"strings"
)

// A deck's view: for each slide in order, an item s1, s2 and on, then one item
// a shape, anchored by the slide and the shape's own id (s3.sp5), which an edit
// elsewhere on the slide doesn't change. Then the slide's speaker notes and its
// comments.

// drawCtx is what decides whether DrawingML text can be seen: the theme and
// colour map its scheme colours go through, and the colour behind it.
type drawCtx struct {
	theme  theme
	clrMap map[string]string
	bg     rgb
}

// drawingText is a text body's paragraphs, one a line, with each run labelled
// for what hides it. With no ctx, colour isn't judged.
func drawingText(body *node, labels []string, cx *drawCtx) []Span {
	var spans []Span
	first := true
	for _, p := range body.children("p") {
		var line []Span
		for _, r := range p.kids {
			switch r.name {
			case "r", "fld":
				text := r.child("t").text
				if text == "" {
					continue
				}
				ls := append([]string(nil), labels...)
				ls = append(ls, runHidden(r.child("rPr"), cx)...)
				line = append(line, Span{Text: text, Labels: ls})
			case "br":
				line = append(line, Span{Text: "\n", Labels: labels})
			}
		}
		if !hasText(line) {
			continue
		}
		if !first {
			spans = append(spans, Span{Text: "\n", Labels: labels})
		}
		first = false
		spans = append(spans, line...)
	}
	return spans
}

func runHidden(rpr *node, cx *drawCtx) []string {
	if rpr == nil {
		return nil
	}
	var out []string
	if sz, err := strconv.Atoi(rpr.attr("sz")); err == nil && sz > 0 && sz < 200 {
		out = append(out, LabelTiny)
	}
	if cx != nil {
		if f := rpr.child("solidFill"); f != nil {
			if l := colourLabel(drawingColour(f, cx.theme, cx.clrMap), cx.bg); l != "" {
				out = append(out, l)
			}
		}
	}
	return out
}

type deck struct {
	d      *document
	parts  *partReader
	w, h   int64
	themes map[string]theme
	// part is the slide being read.
	part string
}

func viewDeck(d *document, parts *partReader) error {
	const main = "ppt/presentation.xml"
	n, err := parts.dom(main)
	if err != nil || n == nil {
		return errorf(Unreadable, "This deck's main part can't be read.")
	}
	dk := &deck{d: d, parts: parts, themes: map[string]theme{}}
	dk.w, _ = strconv.ParseInt(n.child("sldSz").attr("cx"), 10, 64)
	dk.h, _ = strconv.ParseInt(n.child("sldSz").attr("cy"), 10, 64)
	authors := dk.authors()
	slides := n.path("sldIdLst").children("sldId")
	for i, s := range slides {
		r, ok := parts.rel(main, s.rid())
		if !ok || r.External {
			continue
		}
		if err := dk.slide(i+1, len(slides), r.Target, authors); err != nil {
			return err
		}
	}
	return nil
}

// authors are comment authors by id, from both the old and the new parts.
func (dk *deck) authors() map[string]string {
	out := map[string]string{}
	for _, name := range []string{"ppt/commentAuthors.xml", "ppt/authors.xml"} {
		n, _ := dk.parts.dom(name)
		if n == nil {
			continue
		}
		for _, a := range n.kids {
			out[a.attr("id")] = a.attr("name")
		}
	}
	return out
}

// background is the colour behind a slide's shapes: its own, else its
// layout's, else its master's. A picture or gradient reads as unknown, which
// is judged as white.
func (dk *deck) background(part string, cx *drawCtx) rgb {
	for depth := 0; part != "" && depth < 3; depth++ {
		n, _ := dk.parts.dom(part)
		if n == nil {
			break
		}
		if bg := n.path("cSld", "bg"); bg != nil {
			if f := bg.path("bgPr", "solidFill"); f != nil {
				return drawingColour(f, cx.theme, cx.clrMap)
			}
			if ref := bg.child("bgRef"); ref != nil {
				return drawingColour(ref, cx.theme, cx.clrMap)
			}
			return rgb{}
		}
		next := ""
		for _, typ := range []string{"slideLayout", "slideMaster"} {
			if r := dk.parts.relOfType(part, typ); len(r) > 0 {
				next = r[0].Target
				break
			}
		}
		part = next
	}
	return rgb{}
}

// context is a slide's theme and colour map, through its layout and master.
func (dk *deck) context(slide string, n *node) *drawCtx {
	cx := &drawCtx{clrMap: map[string]string{}}
	layout := dk.parts.relOfType(slide, "slideLayout")
	if len(layout) == 0 {
		return cx
	}
	master := dk.parts.relOfType(layout[0].Target, "slideMaster")
	if len(master) == 0 {
		return cx
	}
	if m, _ := dk.parts.dom(master[0].Target); m != nil {
		if cm := m.child("clrMap"); cm != nil {
			for _, a := range cm.attrs {
				cx.clrMap[a.Name.Local] = a.Value
			}
		}
	}
	if o := n.path("clrMapOvr", "overrideClrMapping"); o != nil {
		for _, a := range o.attrs {
			cx.clrMap[a.Name.Local] = a.Value
		}
	}
	if t := dk.parts.relOfType(master[0].Target, "theme"); len(t) > 0 {
		th, ok := dk.themes[t[0].Target]
		if !ok {
			if tn, _ := dk.parts.dom(t[0].Target); tn != nil {
				th = readTheme(tn)
			}
			dk.themes[t[0].Target] = th
		}
		cx.theme = th
	}
	return cx
}

func (dk *deck) slide(num, total int, part string, authors map[string]string) error {
	n, err := dk.parts.dom(part)
	if err != nil {
		return err
	}
	if n == nil {
		return nil
	}
	var labels []string
	if v := n.attr("show"); v != "" && !on(v) {
		labels = []string{LabelSlide}
	}
	anchor := fmt.Sprintf("s%d", num)
	dk.d.items = append(dk.d.items, ViewItem{Anchor: anchor, Kind: "slide", Spans: []Span{{Text: fmt.Sprintf("slide %d of %d", num, total), Labels: labels}}})
	dk.part = part
	cx := dk.context(part, n)
	cx.bg = dk.background(part, cx)
	dk.shapes(anchor, n.path("cSld", "spTree"), labels, cx, true)

	for _, r := range dk.parts.relOfType(part, "notesSlide") {
		notes, err := dk.parts.dom(r.Target)
		if err != nil {
			return err
		}
		var spans []Span
		ls := append(append([]string(nil), labels...), LabelNotes)
		notes.walk(func(x *node) bool {
			if x.name != "sp" {
				return true
			}
			if ph := firstDesc(x, "ph"); ph != nil && ph.attr("type") == "body" {
				if body := x.child("txBody"); body != nil {
					spans = append(spans, drawingText(body, ls, nil)...)
				}
			}
			return false
		})
		if hasText(spans) {
			dk.d.items = append(dk.d.items, ViewItem{Anchor: anchor + ".notes", Kind: "notes", Spans: spans})
		}
	}
	k := 0
	for _, r := range dk.parts.relsOf(part) {
		if r.External || !strings.EqualFold(r.Type, "comments") {
			continue
		}
		c, err := dk.parts.dom(r.Target)
		if err != nil || c == nil {
			return err
		}
		for _, cm := range c.children("cm") {
			k++
			text := cm.child("text").text
			if text == "" {
				text = textOf(cm.child("txBody"))
			}
			if a := authors[cm.attr("authorId")]; a != "" {
				text = a + ": " + text
			}
			ls := append(append([]string(nil), labels...), LabelComment)
			dk.d.items = append(dk.d.items, ViewItem{Anchor: fmt.Sprintf("%s.comment%d", anchor, k), Kind: "comment", Spans: []Span{{Text: text, Labels: ls}}})
		}
	}
	return nil
}

// shapes adds an item for each shape in a tree that has text or alt text.
// Only top-level shapes are judged for being off the slide: a group's children
// are placed in the group's own coordinates.
func (dk *deck) shapes(slide string, tree *node, labels []string, cx *drawCtx, top bool) {
	// behind are the filled shapes drawn so far, which text drawn later sits on.
	type filled struct {
		x, y, w, h int64
		c          rgb
	}
	var behind []filled
	for _, k := range tree.kids {
		switch k.name {
		case "sp", "pic", "grpSp", "graphicFrame", "cxnSp":
		default:
			continue
		}
		nv := firstDesc(k, "cNvPr")
		ls := append([]string(nil), labels...)
		if on(nv.attr("hidden")) {
			ls = append(ls, LabelShape)
		}
		if top && dk.offSlide(k) {
			ls = append(ls, LabelOffSlide)
		}
		if k.name == "grpSp" {
			dk.shapes(slide, k, ls, cx, false)
			continue
		}
		scx := *cx
		bg := shapeFill(k, cx)
		x, y, w, h, placed := box(k)
		switch {
		case bg.ok:
			scx.bg = bg
			if top && placed {
				behind = append(behind, filled{x, y, w, h, bg})
			}
		case top && placed:
			// Text with no fill of its own is read against the last filled
			// shape under its middle, or the slide.
			mx, my := x+w/2, y+h/2
			for i := len(behind) - 1; i >= 0; i-- {
				b := behind[i]
				if mx >= b.x && mx <= b.x+b.w && my >= b.y && my <= b.y+b.h {
					scx.bg = b.c
					break
				}
			}
		}
		var spans []Span
		if body := k.child("txBody"); body != nil {
			spans = drawingText(body, ls, &scx)
		}
		if tbl := firstDesc(k, "tbl"); tbl != nil {
			spans = append(spans, tableText(tbl, ls, &scx)...)
		}
		kind, style := "shape", nv.attr("name")
		if k.name == "graphicFrame" {
			if c := dk.chart(k, ls); c != nil {
				kind, spans = "chart", append(c, spans...)
			}
		}
		if alt := strings.TrimSpace(nv.attr("descr") + " " + nv.attr("title")); alt != "" {
			spans = append(spans, altSpans(alt, ls))
		}
		if !hasText(spans) {
			// An empty placeholder is listed, so that set-text can name it.
			if k.name != "sp" || firstDesc(k, "ph") == nil || k.child("txBody") == nil {
				continue
			}
			kind, style = "placeholder", style+", empty placeholder"
		}
		dk.d.items = append(dk.d.items, ViewItem{Anchor: slide + ".sp" + nv.attr("id"), Kind: kind, Style: style, Spans: spans})
	}
}

// maxChartView is the most of a chart's categories the view shows.
const maxChartView = 200

// chart is a chart frame's data as a person sees it drawn, from the values the
// chart keeps with it: its type, its title, its categories, and each series'
// name and values. Nil when the frame isn't a chart that can be read.
func (dk *deck) chart(frame *node, labels []string) []Span {
	r, ok := dk.parts.rel(dk.part, firstDesc(frame, "chart").rid())
	if !ok || r.External || !strings.EqualFold(r.Type, "chart") {
		return nil
	}
	c, err := dk.parts.dom(r.Target)
	if err != nil || c == nil {
		return nil
	}
	plot := firstDesc(c, "plotArea")
	if plot == nil {
		return nil
	}
	points := func(n *node) []string {
		cache := firstDesc(n, "strCache")
		if cache == nil {
			cache = firstDesc(n, "numCache")
		}
		if cache == nil {
			cache = n.child("strLit")
		}
		if cache == nil {
			cache = n.child("numLit")
		}
		count, _ := strconv.Atoi(cache.child("ptCount").attr("val"))
		count = min(max(count, 0), maxChartView)
		out := make([]string, count)
		for _, pt := range cache.children("pt") {
			if i, err := strconv.Atoi(pt.attr("idx")); err == nil && i >= 0 && i < count {
				out[i] = pt.child("v").text
			}
		}
		return out
	}
	var types []string
	var lines []string
	for _, k := range plot.kids {
		if !strings.HasSuffix(k.name, "Chart") {
			continue
		}
		types = append(types, strings.TrimSuffix(k.name, "Chart"))
		if k.name == "barChart" || k.name == "bar3DChart" {
			if k.child("barDir").attr("val") == "col" {
				types[len(types)-1] = "column"
			}
		}
		for i, ser := range k.children("ser") {
			if len(lines) == 0 {
				if cat := ser.child("cat"); cat != nil {
					lines = append(lines, "categories: "+strings.Join(points(cat), " | "))
				}
			}
			name := strings.Join(points(ser.child("tx")), "")
			if name == "" {
				name = fmt.Sprintf("series %d", i+1)
			}
			vals := ser.child("val")
			if vals == nil {
				vals = ser.child("yVal")
			}
			lines = append(lines, name+": "+strings.Join(points(vals), " | "))
		}
	}
	if len(types) == 0 {
		return nil
	}
	head := strings.Join(types, " and ") + " chart"
	if t := firstDesc(c.child("chart").child("title"), "rich"); t != nil {
		head += ", titled " + strconv.Quote(strings.TrimSpace(textOf(t)))
	}
	return []Span{{Text: head + "\n" + strings.Join(lines, "\n"), Labels: labels}}
}

// shapeFill is a shape's own fill, from its properties or its style.
func shapeFill(k *node, cx *drawCtx) rgb {
	sp := k.child("spPr")
	if sp != nil {
		if f := sp.child("solidFill"); f != nil {
			return drawingColour(f, cx.theme, cx.clrMap)
		}
		if sp.child("noFill") != nil || sp.child("blipFill") != nil || sp.child("gradFill") != nil {
			return rgb{}
		}
	}
	if ref := k.path("style", "fillRef"); ref != nil && ref.attr("idx") != "0" {
		return drawingColour(ref, cx.theme, cx.clrMap)
	}
	return rgb{}
}

func tableText(tbl *node, labels []string, cx *drawCtx) []Span {
	var spans []Span
	for i, tr := range tbl.children("tr") {
		if i > 0 {
			spans = append(spans, Span{Text: "\n", Labels: labels})
		}
		for j, tc := range tr.children("tc") {
			if j > 0 {
				spans = append(spans, Span{Text: " | ", Labels: labels})
			}
			ccx := *cx
			if f := tc.path("tcPr", "solidFill"); f != nil {
				ccx.bg = drawingColour(f, cx.theme, cx.clrMap)
			}
			if body := tc.child("txBody"); body != nil {
				spans = append(spans, drawingText(body, labels, &ccx)...)
			}
		}
	}
	return spans
}

// box is where a shape is drawn, in EMUs, if it says.
func box(k *node) (x, y, w, h int64, ok bool) {
	xf := firstDesc(k, "xfrm")
	off, ext := xf.child("off"), xf.child("ext")
	if off == nil || ext == nil {
		return 0, 0, 0, 0, false
	}
	var e [4]error
	x, e[0] = strconv.ParseInt(off.attr("x"), 10, 64)
	y, e[1] = strconv.ParseInt(off.attr("y"), 10, 64)
	w, e[2] = strconv.ParseInt(ext.attr("cx"), 10, 64)
	h, e[3] = strconv.ParseInt(ext.attr("cy"), 10, 64)
	for _, err := range e {
		if err != nil {
			return 0, 0, 0, 0, false
		}
	}
	return x, y, w, h, true
}

// offSlide reports whether a shape lies wholly outside the slide.
func (dk *deck) offSlide(k *node) bool {
	x, y, w, h, ok := box(k)
	if !ok || dk.w <= 0 || dk.h <= 0 {
		return false
	}
	return x+w <= 0 || y+h <= 0 || x >= dk.w || y >= dk.h
}
