package docs

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// An edit names its place by a view's anchor, and the worker turns that
// into something the engine can find for itself, with the text the worker read
// there. The engine finds its own place, compares the text, and refuses the edit
// when the two differ (ANCHOR_MISMATCH), so an edit can't land on a neighbour when
// omni's numbering and the engine's part ways. A Find must be in the place once:
// an edit that could mean two places means none.
//
// Word: the view numbers every paragraph of the body, text boxes' included, in the
// order they start; BetterOffice numbers the body's paragraphs and treats a text
// box as an object inside its paragraph. So p12 becomes the engine's paragraph
// counting only those outside text boxes, and a paragraph in a text box, a
// header, a footnote or a comment can't be edited by anchor.
//
// Where else the two part, and what is done (each has a test in
// anchor_causes_test.go):
//   - A table cell, and a block content control, is a story of its own. A cell
//     that only continues the one above (vMerge) isn't one, and the cells after
//     it count without it; its paragraphs can't be edited by anchor.
//   - A field, an equation and an inline content control are one object in the
//     engine's paragraph, with no text. The engine's text leaves them out and
//     text in them can't be edited; text beside them can.
//   - The engine's text keeps deleted and moved-away text, which the view's plain
//     text leaves out. The comparison uses the engine's, the find the plain one.
//   - Text in a tracked insertion or a move is the engine's to protect: refused,
//     and the refusal says so.
//   - A block of mc:AlternateContent isn't in the engine at all; its paragraphs
//     are refused and the ones after it count without it.
//
// Decks: s3 is the third slide, and s3.sp5 the shape whose id is 5, which the
// engine finds on that slide by its name and text.

var (
	wordAnchor  = regexp.MustCompile(`^p([1-9][0-9]*)$`)
	slideAnchor = regexp.MustCompile(`^s([1-9][0-9]*)$`)
	shapeAnchor = regexp.MustCompile(`^s([1-9][0-9]*)\.sp([0-9]+)$`)
)

// wordPara is one paragraph of the body as both numberings see it.
type wordPara struct {
	view int // the view's number: every paragraph in document order
	// story and engine are the engine's: the body, a table cell's own story
	// (body:t0:r1c2 is the first table's second row, third cell, from 0), or a
	// content control's (body:sdt0), and the paragraph's number in it, from 1.
	// engine is 0 for a paragraph the engine has no number for; why says where
	// it is.
	story  string
	engine int
	why    string
	// text is the paragraph as the engine reads it, which is what the worker
	// compares: deleted text stays in, and a field, an equation or an inline
	// content control is one object whose text is not there.
	text strings.Builder
	// plain is the paragraph as a person reads it, without deleted text. A
	// find is looked for here.
	plain strings.Builder
	// locks are the stretches of plain the engine can't edit: inside a field, an
	// equation, an inline content control or a tracked insertion or move.
	locks []lockedText
}

type lockedText struct {
	from, to int
	why      string
}

// lockedBy says why the engine can't edit find, which is in the paragraph's
// plain text, or "" if it can.
func (p *wordPara) lockedBy(find string) string {
	plain := p.plain.String()
	at := strings.Index(plain, find)
	for _, l := range p.locks {
		if at < l.to && at+len(find) > l.from {
			return l.why
		}
	}
	return ""
}

// resolveAnchors fills in what the engine needs to find each edit's place, from
// the package the worker checked. It changes nothing else about an edit.
func resolveAnchors(format Format, parts *partReader, edits []Edit) ([]Edit, error) {
	out, err := resolveEach(format, parts, edits)
	if err != nil && format == PowerPoint && slices.ContainsFunc(edits, func(e Edit) bool { return e.Op == AddSlide }) {
		// A model names the slide it is adding in the same call; telling it to
		// read again sends it round the same loop.
		var de *Error
		if errors.As(err, &de) && strings.Contains(de.Sentence, "so there is no slide") {
			return nil, errorf(Invalid, "%s A slide this call adds can't be named in it: run add-slide on its own, and its answer names the new slide's places, such as s4.sp2, to fill in the next call.", strings.TrimSuffix(de.Sentence, " Read it again."))
		}
	}
	return out, err
}

func resolveEach(format Format, parts *partReader, edits []Edit) ([]Edit, error) {
	out := append([]Edit(nil), edits...)
	var paras []*wordPara
	for i := range out {
		e := &out[i]
		if e.At == "" {
			continue
		}
		switch format {
		case Word:
			if e.Op != ReplaceText && e.Op != InsertParagraph && e.Op != AddComment && e.Op != DeleteParagraph {
				return nil, errorf(Invalid, "A Word document's edits are replace, insert, delete and comment.")
			}
			m := wordAnchor.FindStringSubmatch(e.At)
			if m == nil {
				return nil, errorf(Invalid, "%s isn't a paragraph of the document's body. Edits name a body paragraph's anchor, such as p12; headers, footnotes, comments and text boxes can't be edited this way.", quote(e.At, 40))
			}
			if paras == nil {
				var err error
				if paras, err = wordParagraphs(parts); err != nil {
					return nil, err
				}
			}
			n, _ := strconv.Atoi(m[1])
			if n > len(paras) {
				return nil, errorf(Invalid, "The document has %d paragraphs, so there is no %s. Read it again.", len(paras), e.At)
			}
			p := paras[n-1]
			if p.engine == 0 {
				return nil, errorf(Invalid, "%s is in %s, which can't be edited this way.", e.At, p.why)
			}
			e.Story, e.Para, e.PlaceText = p.story, p.engine, p.text.String()
			if e.Op == InsertParagraph && e.Style != "" {
				id, err := paragraphStyle(parts, e.Style)
				if err != nil {
					return nil, err
				}
				e.Style = id
			}
			if e.Like != "" {
				l := wordAnchor.FindStringSubmatch(e.Like)
				if l == nil {
					return nil, errorf(Invalid, "like names a paragraph such as p8, and %s isn't one.", quote(e.Like, 40))
				}
				k, _ := strconv.Atoi(l[1])
				if k > len(paras) {
					return nil, errorf(Invalid, "The document has %d paragraphs, so there is no %s to look like.", len(paras), e.Like)
				}
				e.LikeText, e.LikeIndex = paras[k-1].plain.String(), k
			}
			if e.Op != InsertParagraph && e.Op != DeleteParagraph {
				if err := once(e.Find, p.plain.String(), e.At); err != nil {
					return nil, err
				}
				if why := p.lockedBy(e.Find); why != "" {
					return nil, errorf(Invalid, "%s is in %s in %s, which can't be edited this way. Edit text outside it, or give text that doesn't reach into it.", quote(e.Find, 80), why, e.At)
				}
			}
		case PowerPoint:
			if m := slideAnchor.FindStringSubmatch(e.At); m != nil && e.Op != SetText && e.Op != SetChart {
				e.Slide, _ = strconv.Atoi(m[1])
				continue
			}
			m := shapeAnchor.FindStringSubmatch(e.At)
			if m == nil || e.Op != ReplaceText && e.Op != SetText && e.Op != SetChart {
				return nil, errorf(Invalid, "%s isn't a slide (s3) or, for a replace, set-text or chart, a shape on one (s3.sp5).", quote(e.At, 40))
			}
			slide, _ := strconv.Atoi(m[1])
			if e.Op == SetChart {
				part, err := deckChart(parts, slide, m[2])
				if err != nil {
					return nil, err
				}
				e.Slide, e.Part = slide, part
				continue
			}
			name, text, err := deckShape(parts, slide, m[2], e.Op == ReplaceText)
			if err != nil {
				return nil, err
			}
			if e.Op == ReplaceText {
				if err := once(e.Find, text, e.At); err != nil {
					return nil, err
				}
			}
			e.Slide, e.Shape, e.PlaceText = slide, name, text
		case Excel:
			// A workbook's anchors are its cells, which the engine reads as they are.
		}
	}
	return out, nil
}

// letters is a text by its letters and digits alone, as the engine compares it.
func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, s)
}

// once says whether find is in text exactly once.
func once(find, text, at string) error {
	switch n := strings.Count(text, find); {
	case find == "":
		return errorf(Invalid, "An edit at %s needs the text to find there.", at)
	case n == 0:
		return errorf(Invalid, "%s isn't in %s. Read the document again and copy the text from the view.", quote(find, 80), at)
	case n > 1:
		return errorf(Invalid, "%s is in %s %d times, so nothing was changed. Give more of the text, so that it is there once.", quote(find, 80), at, n)
	}
	return nil
}

// wordParagraphs reads the body's paragraphs, numbered both ways. It skips what
// the view skips (mc:Fallback, the copy an older Word reads instead), and leaves
// deleted text and field codes out of a paragraph's text, as the engine does. The
// engine gives each table cell a story of its own, so a table's paragraphs are
// numbered within their cell, and the body's paragraphs around it go on as if it
// weren't there.
func wordParagraphs(parts *partReader) ([]*wordPara, error) {
	data, err := parts.read("word/document.xml", MaxInflated)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, errorf(Unreadable, "This Word document has no body.")
	}
	type story struct {
		name               string
		paras, tables, sdt int
		skip               string // why the engine has no story for this cell
	}
	type table struct {
		story    string
		index    int
		row, col int
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	var (
		paras   []*wordPara
		open    []*wordPara // paragraphs started and not yet ended
		stack   []string    // the open elements, by local name
		stories = []*story{{name: "body"}}
		tables  []*table
		boxes   int    // how deep in text boxes
		alt     []bool // open mc:Choice elements: true for one that holds blocks
		inText  bool
		inDel   bool // in delText
		// What the text now being read is inside, for what the engine reads there.
		field, fldSimple, math, inlineSdt, tracked int
		isSdt                                      []string // each open sdt: "block", "inline" or "row"
	)
	bad := errorf(Unreadable, "A part of this document isn't valid XML.")
	cur := func() *wordPara {
		if len(open) == 0 {
			return nil
		}
		return open[len(open)-1]
	}
	// lock says what the text being read is inside, if the engine can't edit it.
	lock := func() string {
		switch {
		case field > 0 || fldSimple > 0:
			return "a field"
		case math > 0:
			return "an equation"
		case inlineSdt > 0:
			return "a content control"
		case tracked > 0:
			return "a tracked change"
		}
		return ""
	}
	// toEngine says whether the engine's paragraph text has what is being read.
	toEngine := func() bool {
		return field == 0 && fldSimple == 0 && math == 0 && inlineSdt == 0
	}
	write := func(s string, deleted bool) {
		p := cur()
		if p == nil {
			return
		}
		if toEngine() {
			p.text.WriteString(s)
		}
		if deleted {
			return
		}
		if why := lock(); why != "" {
			p.locks = append(p.locks, lockedText{p.plain.Len(), p.plain.Len() + len(s), why})
		}
		p.plain.WriteString(s)
	}
	parent := func() string {
		if len(stack) < 2 {
			return ""
		}
		return stack[len(stack)-2]
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, bad
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			outside := boxes == 0 && (len(alt) == 0 || !slices.Contains(alt, true))
			switch t.Name.Local {
			case "Fallback":
				stack = stack[:len(stack)-1]
				if err := dec.Skip(); err != nil {
					return nil, bad
				}
			case "Choice":
				// A choice that holds blocks, not a run's drawing, is a block of
				// alternate content, which the engine doesn't read.
				alt = append(alt, len(open) == 0)
			case "txbxContent":
				boxes++
			case "tbl":
				if outside {
					s := stories[len(stories)-1]
					tables = append(tables, &table{story: s.name, index: s.tables, row: -1})
					s.tables++
				}
			case "tr":
				if outside && len(tables) > 0 {
					tb := tables[len(tables)-1]
					tb.row, tb.col = tb.row+1, -1
				}
			case "tc":
				if outside && len(tables) > 0 {
					tb := tables[len(tables)-1]
					tb.col++
					stories = append(stories, &story{name: fmt.Sprintf("%s:t%d:r%dc%d", tb.story, tb.index, tb.row, tb.col)})
				}
			case "vMerge":
				// A cell that continues the one above has no story, and doesn't
				// count in its row.
				if v := attrOf(t, "val"); (v == "" || v == "continue") && outside && len(tables) > 0 && len(stack) > 2 && stack[len(stack)-2] == "tcPr" && stack[len(stack)-3] == "tc" {
					if s := stories[len(stories)-1]; s.skip == "" && len(stories) > 1 {
						s.skip = "a merged cell that continues the one above"
						tables[len(tables)-1].col--
					}
				}
			case "sdt":
				kind := "inline"
				switch {
				case len(open) > 0:
				case parent() == "tbl" || parent() == "tr":
					kind = "row"
				case outside:
					kind = "block"
					s := stories[len(stories)-1]
					stories = append(stories, &story{name: fmt.Sprintf("%s:sdt%d", s.name, s.sdt)})
					s.sdt++
				}
				if kind == "inline" {
					inlineSdt++
				}
				isSdt = append(isSdt, kind)
			case "p":
				p := &wordPara{view: len(paras) + 1}
				switch s := stories[len(stories)-1]; {
				case boxes > 0:
					p.why = "a text box"
				case slices.Contains(alt, true):
					p.why = "alternate content, which the engine doesn't read"
				case s.skip != "":
					p.why = s.skip
				default:
					s.paras++
					p.story, p.engine = s.name, s.paras
				}
				paras = append(paras, p)
				open = append(open, p)
			case "ins", "moveTo":
				if len(open) > 0 {
					tracked++
				}
			case "fldSimple":
				fldSimple++
			case "fldChar":
				switch attrOf(t, "fldCharType") {
				case "begin":
					field++
				case "end":
					field = max(0, field-1)
				}
			case "oMath":
				math++
			case "t", "delText":
				inText, inDel = true, t.Name.Local == "delText"
			case "tab":
				if p := cur(); p != nil {
					write("\t", false)
				}
			case "br", "cr":
				if p := cur(); p != nil {
					write("\n", false)
				}
			}
		case xml.EndElement:
			name := t.Name.Local
			if len(stack) > 0 && stack[len(stack)-1] == name {
				stack = stack[:len(stack)-1]
			}
			switch name {
			case "Choice":
				if len(alt) > 0 {
					alt = alt[:len(alt)-1]
				}
			case "txbxContent":
				boxes--
			case "tbl":
				if boxes == 0 && !slices.Contains(alt, true) && len(tables) > 0 {
					tables = tables[:len(tables)-1]
				}
			case "tc":
				if boxes == 0 && !slices.Contains(alt, true) && len(stories) > 1 {
					stories = stories[:len(stories)-1]
				}
			case "sdt":
				if len(isSdt) > 0 {
					switch isSdt[len(isSdt)-1] {
					case "inline":
						inlineSdt--
					case "block":
						stories = stories[:len(stories)-1]
					}
					isSdt = isSdt[:len(isSdt)-1]
				}
			case "p":
				if len(open) > 0 {
					open = open[:len(open)-1]
				}
			case "ins", "moveTo":
				if len(open) > 0 && tracked > 0 {
					tracked--
				}
			case "fldSimple":
				fldSimple = max(0, fldSimple-1)
			case "oMath":
				math = max(0, math-1)
			case "t", "delText":
				inText, inDel = false, false
			}
		case xml.CharData:
			// A text box's paragraphs are their own; the paragraph that holds
			// the box doesn't take their text.
			if inText {
				write(string(t), inDel)
			}
		}
	}
	return paras, nil
}

// slideNumbered is slide number n's part and its root, as the view counts slides:
// the presentation's list, in order.
func slideNumbered(parts *partReader, n int) (string, *node, error) {
	const main = "ppt/presentation.xml"
	pres, err := parts.dom(main)
	if err != nil || pres == nil {
		return "", nil, errorf(Unreadable, "This deck's main part can't be read.")
	}
	slides := pres.path("sldIdLst").children("sldId")
	if n > len(slides) {
		return "", nil, errorf(Invalid, "The deck has %d slides, so there is no slide %d. Read it again.", len(slides), n)
	}
	r, ok := parts.rel(main, slides[n-1].rid())
	if !ok || r.External {
		return "", nil, errorf(Invalid, "Slide %d can't be read.", n)
	}
	slide, err := parts.dom(r.Target)
	if err != nil || slide == nil {
		return "", nil, errorf(Invalid, "Slide %d can't be read.", n)
	}
	return r.Target, slide, nil
}

// deckChart is the chart part of the chart with id on slide number n.
func deckChart(parts *partReader, n int, id string) (string, error) {
	part, slide, err := slideNumbered(parts, n)
	if err != nil {
		return "", err
	}
	var frame *node
	shape := false
	slide.walk(func(k *node) bool {
		if frame != nil {
			return false
		}
		if k.name == "cNvPr" && k.attr("id") == id {
			shape = true
		}
		if k.name == "graphicFrame" && firstDesc(k, "cNvPr").attr("id") == id {
			frame = k
		}
		return true
	})
	if frame == nil && !shape {
		return "", errorf(Invalid, "Slide %d has no shape sp%s. Read the document again.", n, id)
	}
	if frame == nil {
		return "", errorf(Invalid, "s%d.sp%s isn't a chart.", n, id)
	}
	r, ok := parts.rel(part, firstDesc(frame, "chart").rid())
	if !ok || r.External || !strings.EqualFold(r.Type, "chart") {
		return "", errorf(Invalid, "s%d.sp%s isn't a chart.", n, id)
	}
	return r.Target, nil
}

// deckShape is the name and text of the shape with id on slide number n.
//
// A table is a shape for a replace, its text every cell's, a cell to a line, as
// the engine reads it: the view gives a table an anchor of its own. Its text
// can't be set whole, so tables is false for set-text.
func deckShape(parts *partReader, n int, id string, tables bool) (name, text string, err error) {
	_, slide, err := slideNumbered(parts, n)
	if err != nil {
		return "", "", err
	}
	var found *node
	slide.walk(func(k *node) bool {
		if found != nil {
			return false
		}
		if k.name == "cNvPr" && k.attr("id") == id {
			found = k
		}
		return true
	})
	if found == nil {
		return "", "", errorf(Invalid, "Slide %d has no shape sp%s. Read the document again.", n, id)
	}
	var shape *node
	slide.walk(func(k *node) bool {
		if shape != nil {
			return false
		}
		if k.name == "sp" || k.name == "graphicFrame" {
			if nv := firstDesc(k, "cNvPr"); nv == found {
				shape = k
				return false
			}
		}
		return true
	})
	table := func(k *node) *node {
		if k.name != "graphicFrame" {
			return nil
		}
		return firstDesc(k, "tbl")
	}
	if shape == nil || shape.child("txBody") == nil && (!tables || table(shape) == nil) {
		if shape != nil && table(shape) != nil {
			return "", "", errorf(Invalid, "s%d.sp%s is a table, whose text set-text can't set whole. Use a replace at s%d.sp%s for a cell's text.", n, id, n, id)
		}
		return "", "", errorf(Invalid, "s%d.sp%s holds no text of its own to change this way.", n, id)
	}
	textOf := func(shape *node) string {
		var bodies []*node
		if t := table(shape); t != nil {
			t.walk(func(k *node) bool {
				if k.name == "tc" {
					if b := k.child("txBody"); b != nil {
						bodies = append(bodies, b)
					}
					return false
				}
				return true
			})
		} else {
			bodies = []*node{shape.child("txBody")}
		}
		var paras []string
		for _, p := range concatChildren(bodies, "p") {
			var b strings.Builder
			p.walk(func(x *node) bool {
				switch x.name {
				case "t":
					b.WriteString(x.text)
				case "br":
					b.WriteString("\v")
				}
				return true
			})
			paras = append(paras, b.String())
		}
		return strings.Join(paras, "\n")
	}
	mine := textOf(shape)
	// The engine finds the shape by its name and its text. Another with both the
	// same can't be told from this one, and an edit could land on either.
	twins := 0
	slide.walk(func(k *node) bool {
		if (k.name == "sp" || k.name == "graphicFrame") && (k.child("txBody") != nil || tables && table(k) != nil) {
			if nv := firstDesc(k, "cNvPr"); nv != nil && nv.attr("name") == found.attr("name") && letters(textOf(k)) == letters(mine) {
				twins++
			}
		}
		return true
	})
	if twins > 1 {
		return "", "", errorf(Invalid, "Slide %d has %d shapes named %s with the same text, so s%d.sp%s can't be told from the others. Change one of them in the file first, or edit another shape.", n, twins, quote(found.attr("name"), 60), n, id)
	}
	paras := mine
	return found.attr("name"), paras, nil
}

// concatChildren is the children named name of each of nodes, in order.
func concatChildren(nodes []*node, name string) []*node {
	var out []*node
	for _, n := range nodes {
		out = append(out, n.children(name)...)
	}
	return out
}

// paragraphStyle is the id of the paragraph style an insert names, by its id
// or the name Word shows, in any case and with or without spaces: "List
// Bullet", "list bullet" and "ListBullet" are one style. A style the document
// hasn't is refused with the styles its body uses, so the next try is right.
func paragraphStyle(parts *partReader, want string) (string, error) {
	const main = "word/document.xml"
	fold := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), "")) }
	type style struct{ id, name string }
	var all []style
	if rel := parts.relOfType(main, "styles"); len(rel) > 0 {
		n, err := parts.dom(rel[0].Target)
		if err != nil {
			return "", err
		}
		if n != nil {
			for _, x := range n.children("style") {
				if x.attr("type") == "paragraph" {
					all = append(all, style{x.attr("styleId"), x.path("name").attr("val")})
				}
			}
		}
	}
	for _, x := range all {
		if x.id == want || fold(x.id) == fold(want) || fold(x.name) == fold(want) {
			return x.id, nil
		}
	}
	// The styles the body uses, as Word names them, then the rest, up to a few.
	body, err := parts.read(main, MaxInflated)
	if err != nil {
		return "", err
	}
	used := map[string]bool{}
	for _, m := range usedStyle.FindAllSubmatch(body, -1) {
		used[string(m[1])] = true
	}
	var names []string
	for _, pass := range []bool{true, false} {
		for _, x := range all {
			if used[x.id] == pass && len(names) < 20 {
				n := x.name
				if n == "" {
					n = x.id
				}
				names = append(names, quote(n, 40))
			}
		}
	}
	if len(names) == 0 {
		return "", errorf(Invalid, "This document has no paragraph style %s, and no styles of its own: leave \"style\" out, or give \"like\": a paragraph such as p8 whose look the new one takes.", quote(want, 40))
	}
	return "", errorf(Invalid, "This document has no paragraph style %s. Its styles: %s. Or give \"like\": a paragraph such as p8 whose look the new one takes.", quote(want, 40), strings.Join(names, ", "))
}

var usedStyle = regexp.MustCompile(`<w:pStyle w:val="([^"]+)"`)
