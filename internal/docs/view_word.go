package docs

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"strings"
)

// Word's view: the body's paragraphs, in order, as p1, p2 and on (empty ones
// are left out but keep their number), then each header's, footer's and the
// notes' paragraphs under their part's name, then comments.

// runProps is what decides whether a run can be seen.
type runProps struct {
	vanishSet, vanish bool
	colour            rgb
	colourSet         bool
	size              int // half-points; 0 is unset
	shade             rgb // the run's own shading or highlight
}

func (p *runProps) merge(o runProps) {
	if o.vanishSet {
		p.vanishSet, p.vanish = true, o.vanish
	}
	if o.colourSet {
		p.colourSet, p.colour = true, o.colour
	}
	if o.size > 0 {
		p.size = o.size
	}
	if o.shade.ok {
		p.shade = o.shade
	}
}

type wordStyle struct {
	name, basedOn string
	rpr           runProps
}

type wordDoc struct {
	d        *document
	parts    *partReader
	theme    theme
	styles   map[string]wordStyle
	defaults runProps
	page     rgb // the page colour, if the document sets one
	// where is the paragraph each comment is attached to, by comment id.
	where map[string]string
}

func viewWord(d *document, parts *partReader) error {
	w := &wordDoc{d: d, parts: parts, styles: map[string]wordStyle{}, where: map[string]string{}}
	const main = "word/document.xml"
	if t := parts.relOfType(main, "theme"); len(t) > 0 {
		n, err := parts.dom(t[0].Target)
		if err != nil {
			return err
		}
		if n != nil {
			w.theme = readTheme(n)
		}
	}
	if s := parts.relOfType(main, "styles"); len(s) > 0 {
		if err := w.readStyles(s[0].Target); err != nil {
			return err
		}
	}
	for _, r := range parts.relsOf(main) {
		if !r.External && strings.EqualFold(r.Type, "aFChunk") {
			d.notices = append(d.notices, "imported content (altChunk) "+quote(r.Target, 120)+", which Word merges into the document when it opens it")
		}
	}
	if err := w.story(main, "p", "", nil); err != nil {
		return err
	}
	for _, typ := range []string{"header", "footer", "footnotes", "endnotes"} {
		for _, r := range parts.relOfType(main, typ) {
			prefix := strings.TrimSuffix(path.Base(r.Target), path.Ext(r.Target)) + ".p"
			if err := w.story(r.Target, prefix, typ, nil); err != nil {
				return err
			}
		}
	}
	for _, r := range parts.relOfType(main, "comments") {
		if err := w.story(r.Target, "", "comment", []string{LabelComment}); err != nil {
			return err
		}
	}
	return nil
}

func (w *wordDoc) readStyles(name string) error {
	n, err := w.parts.dom(name)
	if err != nil || n == nil {
		return err
	}
	w.defaults = w.rprOf(n.path("docDefaults", "rPrDefault", "rPr"))
	for _, s := range n.children("style") {
		w.styles[s.attr("styleId")] = wordStyle{
			name:    s.path("name").attr("val"),
			basedOn: s.path("basedOn").attr("val"),
			rpr:     w.rprOf(s.child("rPr")),
		}
	}
	return nil
}

// styleProps is a style's run properties with everything it is based on.
func (w *wordDoc) styleProps(id string) runProps {
	var chain []runProps
	seen := map[string]bool{}
	for id != "" && !seen[id] && len(chain) < 32 {
		seen[id] = true
		s, ok := w.styles[id]
		if !ok {
			break
		}
		chain = append(chain, s.rpr)
		id = s.basedOn
	}
	var p runProps
	for i := len(chain) - 1; i >= 0; i-- {
		p.merge(chain[i])
	}
	return p
}

var wordThemeColours = map[string]string{
	"background1": "lt1", "light1": "lt1", "text1": "dk1", "dark1": "dk1",
	"background2": "lt2", "light2": "lt2", "text2": "dk2", "dark2": "dk2",
	"accent1": "accent1", "accent2": "accent2", "accent3": "accent3", "accent4": "accent4", "accent5": "accent5", "accent6": "accent6",
	"hyperlink": "hlink", "followedHyperlink": "folHlink",
}

var highlights = map[string]rgb{
	"white": white, "black": {0, 0, 0, true}, "yellow": {255, 255, 0, true}, "green": {0, 255, 0, true},
	"cyan": {0, 255, 255, true}, "magenta": {255, 0, 255, true}, "blue": {0, 0, 255, true}, "red": {255, 0, 0, true},
	"darkBlue": {0, 0, 128, true}, "darkCyan": {0, 128, 128, true}, "darkGreen": {0, 128, 0, true},
	"darkMagenta": {128, 0, 128, true}, "darkRed": {128, 0, 0, true}, "darkYellow": {128, 128, 0, true},
	"darkGray": {128, 128, 128, true}, "lightGray": {192, 192, 192, true},
}

// colourOf is a w:color element's colour: its theme colour if it names one,
// else its value. "auto" is never labelled: Word picks what can be read.
func (w *wordDoc) colourOf(n *node) (rgb, bool) {
	if n == nil {
		return rgb{}, false
	}
	if t := n.attr("themeColor"); t != "" {
		if c, ok := w.theme[wordThemeColours[t]]; ok && c.ok {
			return c, true
		}
		if t == "background1" || t == "light1" {
			return white, true
		}
	}
	v := n.attr("val")
	if strings.EqualFold(v, "auto") {
		return rgb{}, true
	}
	return parseHex(v), true
}

// shadeOf is a w:shd element's fill.
func shadeOf(n *node) rgb {
	if n == nil {
		return rgb{}
	}
	if strings.EqualFold(n.attr("val"), "solid") {
		return parseHex(n.attr("color"))
	}
	if f := n.attr("fill"); !strings.EqualFold(f, "auto") {
		return parseHex(f)
	}
	return rgb{}
}

func (w *wordDoc) rprOf(n *node) runProps {
	var p runProps
	if n == nil {
		return p
	}
	if set, v := toggle(n.child("vanish")); set {
		p.vanishSet, p.vanish = true, v
	}
	if set, v := toggle(n.child("specVanish")); set && v {
		p.vanishSet, p.vanish = true, true
	}
	if c, ok := w.colourOf(n.child("color")); ok {
		p.colourSet, p.colour = true, c
	}
	if sz := n.child("sz"); sz != nil {
		fmt.Sscanf(sz.attr("val"), "%d", &p.size)
	}
	if h := n.child("highlight"); h != nil {
		p.shade = highlights[h.attr("val")]
	}
	if s := shadeOf(n.child("shd")); s.ok {
		p.shade = s
	}
	return p
}

// para is a paragraph being read.
type para struct {
	slot  int
	style string
	ctx   string
	shade rgb
	spans []Span
}

// story reads one part's paragraphs as items. With labels set (comments),
// every paragraph's text carries them.
func (w *wordDoc) story(name, prefix, kind string, labels []string) error {
	data, err := w.parts.read(name, MaxInflated)
	if err != nil || data == nil {
		return err
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	var (
		paras   []*para
		count   int
		tables  []struct{ n, row, cell int }
		tableN  int
		cellBg  []rgb
		boxes   int
		inDel   int
		run     *runProps
		comment *ViewItem
		altSeen = map[string]bool{}
		bad     = errorf(Unreadable, "A part of this document isn't valid XML.")
	)
	items := &w.d.items
	start := len(*items)
	cur := func() *para {
		if len(paras) == 0 {
			return nil
		}
		return paras[len(paras)-1]
	}
	add := func(text string, extra ...string) {
		p := cur()
		if p == nil || text == "" {
			return
		}
		ls := append(append([]string(nil), labels...), extra...)
		if run != nil && len(extra) == 0 {
			ls = append(ls, w.hidden(*run, p)...)
		}
		p.spans = append(p.spans, Span{Text: text, Labels: ls})
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return bad
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "Fallback":
				if err := dec.Skip(); err != nil {
					return bad
				}
			case "background":
				if n, err := subtree(dec, t); err == nil {
					w.page = parseHex(n.attr("color"))
				}
			case "comment":
				id, author := attrOf(t, "id"), attrOf(t, "author")
				comment = &ViewItem{Anchor: "comment" + id, Kind: "comment", Style: "on " + w.where[id]}
				if w.where[id] == "" {
					comment.Style = ""
				}
				if author != "" {
					comment.Spans = append(comment.Spans, Span{Text: author + ": ", Labels: labels})
				}
			case "footnote", "endnote":
				for _, a := range t.Attr {
					if a.Name.Local == "type" && a.Value != "normal" {
						if err := dec.Skip(); err != nil {
							return bad
						}
					}
				}
			case "p":
				count++
				p := &para{slot: len(*items), ctx: ctxOf(tables, boxes), shade: rgb{}}
				if len(cellBg) > 0 {
					p.shade = cellBg[len(cellBg)-1]
				}
				*items = append(*items, ViewItem{})
				if comment == nil {
					(*items)[p.slot] = ViewItem{Anchor: fmt.Sprintf("%s%d", prefix, count), Kind: "paragraph"}
					if kind != "" {
						(*items)[p.slot].Kind = kind
					}
				}
				paras = append(paras, p)
			case "pPr":
				n, err := subtree(dec, t)
				if err != nil {
					return bad
				}
				if p := cur(); p != nil {
					p.style = n.child("pStyle").attr("val")
					if s := shadeOf(n.child("shd")); s.ok {
						p.shade = s
					}
				}
			case "tbl":
				tableN++
				tables = append(tables, struct{ n, row, cell int }{n: tableN})
			case "tr":
				if len(tables) > 0 {
					tables[len(tables)-1].row++
					tables[len(tables)-1].cell = 0
				}
			case "tc":
				if len(tables) > 0 {
					tables[len(tables)-1].cell++
				}
				cellBg = append(cellBg, rgb{})
			case "tcPr":
				n, err := subtree(dec, t)
				if err != nil {
					return bad
				}
				if len(cellBg) > 0 {
					cellBg[len(cellBg)-1] = shadeOf(n.child("shd"))
				}
			case "txbxContent":
				boxes++
			case "del", "moveFrom":
				inDel++
			case "r":
				r := runProps{}
				run = &r
			case "rPr":
				n, err := subtree(dec, t)
				if err != nil {
					return bad
				}
				if run != nil {
					r := w.rprOf(n)
					w.rStyle(&r, n.child("rStyle").attr("val"))
					run = &r
				}
			case "t":
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return bad
				}
				if inDel > 0 {
					add(s, LabelDeleted)
				} else {
					add(s)
				}
			case "delText", "delInstrText":
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return bad
				}
				add(s, LabelDeleted)
			case "instrText":
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return bad
				}
				add(s, LabelFieldCode)
			case "fldSimple":
				for _, a := range t.Attr {
					if a.Name.Local == "instr" {
						add(a.Value, LabelFieldCode)
					}
				}
			case "tab", "ptab":
				if run != nil {
					add("\t")
				}
			case "br", "cr":
				if run != nil {
					add("\n")
				}
			case "noBreakHyphen":
				add("-")
			case "docPr", "cNvPr":
				alt := strings.TrimSpace(attrOf(t, "descr") + " " + attrOf(t, "title"))
				if key := fmt.Sprint(len(*items), alt); alt != "" && !altSeen[key] {
					altSeen[key] = true
					a := altSpans(alt, nil)
					add(a.Text, a.Labels...)
				}
				if on(attrOf(t, "hidden")) {
					add("(an object marked hidden)", LabelShape)
				}
			case "shape", "rect", "imagedata":
				alt := strings.TrimSpace(attrOf(t, "alt") + " " + attrOf(t, "title"))
				if key := fmt.Sprint(len(*items), alt); alt != "" && !altSeen[key] {
					altSeen[key] = true
					a := altSpans(alt, nil)
					add(a.Text, a.Labels...)
				}
			case "textpath":
				// A watermark's text, which a person does see.
				if s := attrOf(t, "string"); s != "" {
					p := cur()
					if p != nil {
						p.spans = append(p.spans, Span{Text: "watermark: " + s, Labels: labels})
					}
				}
			case "commentRangeStart", "commentReference":
				if p := cur(); p != nil && comment == nil {
					id := attrOf(t, "id")
					if _, ok := w.where[id]; !ok {
						w.where[id] = (*items)[p.slot].Anchor
					}
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "p":
				p := cur()
				if p == nil {
					break
				}
				paras = paras[:len(paras)-1]
				if comment != nil {
					if len(comment.Spans) > 0 && len(p.spans) > 0 && !strings.HasSuffix(comment.Spans[len(comment.Spans)-1].Text, ": ") {
						comment.Spans = append(comment.Spans, Span{Text: "\n", Labels: labels})
					}
					comment.Spans = append(comment.Spans, p.spans...)
					break
				}
				it := &(*items)[p.slot]
				it.Spans = p.spans
				it.Style = joinCtx(w.styleName(p.style), p.ctx)
			case "comment":
				if comment != nil {
					*items = append(*items, *comment)
					comment = nil
				}
			case "tbl":
				if len(tables) > 0 {
					tables = tables[:len(tables)-1]
				}
			case "tc":
				if len(cellBg) > 0 {
					cellBg = cellBg[:len(cellBg)-1]
				}
			case "txbxContent":
				boxes--
			case "del", "moveFrom":
				inDel--
			case "r":
				run = nil
			}
		}
	}
	// Drop the slots of empty paragraphs; their numbers stay with them.
	kept := (*items)[:start]
	for _, it := range (*items)[start:] {
		if it.Anchor != "" && hasText(it.Spans) {
			kept = append(kept, it)
		}
	}
	*items = kept
	return nil
}

// rStyle adds a character style's properties under the run's own.
func (w *wordDoc) rStyle(run *runProps, id string) {
	if id == "" {
		return
	}
	own := *run
	*run = w.styleProps(id)
	run.merge(own)
}

// hidden is what makes a run's text one a person can't see, given the
// paragraph it is in.
func (w *wordDoc) hidden(own runProps, p *para) []string {
	eff := w.defaults
	eff.merge(w.styleProps(p.style))
	eff.merge(own)
	var out []string
	if eff.vanishSet && eff.vanish {
		out = append(out, LabelVanish)
	}
	if eff.size > 0 && eff.size < 4 {
		out = append(out, LabelTiny)
	}
	bg := eff.shade
	if !bg.ok {
		bg = p.shade
	}
	if !bg.ok {
		bg = w.page
	}
	if eff.colourSet {
		if l := colourLabel(eff.colour, bg); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (w *wordDoc) styleName(id string) string {
	if id == "" {
		return ""
	}
	name := w.styles[id].name
	if name == "" {
		name = id
	}
	if strings.EqualFold(name, "Normal") {
		return ""
	}
	return name
}

func ctxOf(tables []struct{ n, row, cell int }, boxes int) string {
	var parts []string
	if len(tables) > 0 {
		t := tables[len(tables)-1]
		parts = append(parts, fmt.Sprintf("table %d row %d cell %d", t.n, t.row, t.cell))
	}
	if boxes > 0 {
		parts = append(parts, "text box")
	}
	return strings.Join(parts, ", ")
}

func joinCtx(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "; " + b
}

func attrOf(t xml.StartElement, local string) string {
	for _, a := range t.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func hasText(spans []Span) bool {
	for _, s := range spans {
		if strings.TrimSpace(s.Text) != "" {
			return true
		}
	}
	return false
}
