package docs

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// An edit names its place by a view's anchor (DOC-05), and the worker turns that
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
	// story and engine are the engine's: the body, or a table cell's own story
	// (body:t0:r1c2 is the first table's second row, third cell, from 0), and the
	// paragraph's number in it, from 1. engine is 0 for one in a text box.
	story  string
	engine int
	text   strings.Builder
}

// resolveAnchors fills in what the engine needs to find each edit's place, from
// the package the worker checked. It changes nothing else about an edit.
func resolveAnchors(format Format, parts *partReader, edits []Edit) ([]Edit, error) {
	out := append([]Edit(nil), edits...)
	var paras []*wordPara
	for i := range out {
		e := &out[i]
		if e.At == "" {
			continue
		}
		switch format {
		case Word:
			if e.Op != ReplaceText && e.Op != InsertParagraph && e.Op != AddComment {
				return nil, errorf(Invalid, "A Word document's edits are replace, insert and comment.")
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
				return nil, errorf(Invalid, "%s is in a text box, which can't be edited this way.", e.At)
			}
			e.Story, e.Para, e.PlaceText = p.story, p.engine, p.text.String()
			if e.Op != InsertParagraph {
				if err := once(e.Find, e.PlaceText, e.At); err != nil {
					return nil, err
				}
			}
		case PowerPoint:
			if m := slideAnchor.FindStringSubmatch(e.At); m != nil {
				e.Slide, _ = strconv.Atoi(m[1])
				continue
			}
			m := shapeAnchor.FindStringSubmatch(e.At)
			if m == nil || e.Op != ReplaceText {
				return nil, errorf(Invalid, "%s isn't a slide (s3) or, for a replace, a shape on one (s3.sp5).", quote(e.At, 40))
			}
			slide, _ := strconv.Atoi(m[1])
			name, text, err := deckShape(parts, slide, m[2])
			if err != nil {
				return nil, err
			}
			if err := once(e.Find, text, e.At); err != nil {
				return nil, err
			}
			e.Slide, e.Shape, e.PlaceText = slide, name, text
		case Excel:
			// A workbook's anchors are its cells, which the engine reads as they are.
		}
	}
	return out, nil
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
		name          string
		paras, tables int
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
		stories = []*story{{name: "body"}}
		tables  []*table
		boxes   int // how deep in text boxes
		inText  bool
	)
	bad := errorf(Unreadable, "A part of this document isn't valid XML.")
	cur := func() *wordPara {
		if len(open) == 0 {
			return nil
		}
		return open[len(open)-1]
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
			switch t.Name.Local {
			case "Fallback":
				if err := dec.Skip(); err != nil {
					return nil, bad
				}
			case "txbxContent":
				boxes++
			case "tbl":
				if boxes == 0 {
					s := stories[len(stories)-1]
					tables = append(tables, &table{story: s.name, index: s.tables, row: -1})
					s.tables++
				}
			case "tr":
				if boxes == 0 && len(tables) > 0 {
					tb := tables[len(tables)-1]
					tb.row, tb.col = tb.row+1, -1
				}
			case "tc":
				if boxes == 0 && len(tables) > 0 {
					tb := tables[len(tables)-1]
					tb.col++
					stories = append(stories, &story{name: fmt.Sprintf("%s:t%d:r%dc%d", tb.story, tb.index, tb.row, tb.col)})
				}
			case "p":
				p := &wordPara{view: len(paras) + 1}
				if boxes == 0 {
					s := stories[len(stories)-1]
					s.paras++
					p.story, p.engine = s.name, s.paras
				}
				paras = append(paras, p)
				open = append(open, p)
			case "t":
				inText = true
			case "tab":
				if p := cur(); p != nil {
					p.text.WriteByte('\t')
				}
			case "br", "cr":
				if p := cur(); p != nil {
					p.text.WriteByte('\n')
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "txbxContent":
				boxes--
			case "tbl":
				if boxes == 0 && len(tables) > 0 {
					tables = tables[:len(tables)-1]
				}
			case "tc":
				if boxes == 0 && len(stories) > 1 {
					stories = stories[:len(stories)-1]
				}
			case "p":
				if len(open) > 0 {
					open = open[:len(open)-1]
				}
			case "t":
				inText = false
			}
		case xml.CharData:
			// A text box's paragraphs are their own; the paragraph that holds
			// the box doesn't take their text.
			if p := cur(); inText && p != nil {
				p.text.Write(t)
			}
		}
	}
	return paras, nil
}

// deckShape is the name and text of the shape with id on slide number n, as the
// view counts slides: the presentation's list, in order.
func deckShape(parts *partReader, n int, id string) (name, text string, err error) {
	const main = "ppt/presentation.xml"
	pres, err := parts.dom(main)
	if err != nil || pres == nil {
		return "", "", errorf(Unreadable, "This deck's main part can't be read.")
	}
	slides := pres.path("sldIdLst").children("sldId")
	if n > len(slides) {
		return "", "", errorf(Invalid, "The deck has %d slides, so there is no slide %d. Read it again.", len(slides), n)
	}
	r, ok := parts.rel(main, slides[n-1].rid())
	if !ok || r.External {
		return "", "", errorf(Invalid, "Slide %d can't be read.", n)
	}
	slide, err := parts.dom(r.Target)
	if err != nil || slide == nil {
		return "", "", errorf(Invalid, "Slide %d can't be read.", n)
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
	if shape == nil || shape.child("txBody") == nil {
		return "", "", errorf(Invalid, "s%d.sp%s holds no text that can be replaced this way.", n, id)
	}
	var paras []string
	for _, p := range shape.child("txBody").children("p") {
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
	return found.attr("name"), strings.Join(paras, "\n"), nil
}
