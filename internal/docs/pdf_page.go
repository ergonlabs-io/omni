package docs

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// pdfPage is one page of a PDF as the worker read it: its text, made from
// the engine's characters, what omni judged of it, and the characters and
// objects themselves, for rules that label parts of the text.
type pdfPage struct {
	PageText
	// chars are the engine's characters, in its order; at[i] is the index in
	// chars of the i-th rune of Text.
	// layout's own spaces, line breaks and table bars have -1. The text is in
	// reading order (pdf_layout.go), and parts says which stretches of it
	// are body, tables and the page's furniture.
	chars   []pdfium.Char
	at      []int
	objects []pdfium.Object
	annots  []pdfium.Annot
	// visible is the part of the page a viewer shows; why[i] is why chars[i]
	// can't be seen, if it can't.
	visible  [4]float32
	rotation int // quarter turns clockwise, as the page is shown
	why      []why
	// reads is what the page as drawn shows where the text layer disagrees
	// with it, by the first character of each mismatch.
	reads map[int]string
	parts []pdfPart
	// marked is a page tied to a structure tree, and tree one whose tree
	// gave its reading order.
	marked, tree bool
}

// readPage reads page p, from 1. A page the engine fails on says why.
func (s *pdfSession) readPage(p int) (*pdfPage, error) {
	pg := &pdfPage{PageText: PageText{PageFacts: PageFacts{Page: p}}}
	var pr pdfium.PageRead
	err := s.do(func(d *pdfium.Document) (err error) {
		pr, err = d.Read(p - 1)
		return err
	})
	if err != nil {
		pg.Failed = err.Error()
		return pg, err
	}
	pg.Width, pg.Height, pg.Cut = pr.Width, pr.Height, pr.CutChars
	pg.chars, pg.objects, pg.visible, pg.rotation = pr.Chars, pr.Objects, pr.Visible, pr.Rotation
	sc := s.scrub()
	for _, a := range pr.Annots {
		a.Contents = sc.text(a.Contents)
		pg.annots = append(pg.annots, a)
	}
	lay := layoutPage(layoutInput{chars: pr.Chars, objects: pr.Objects, tags: pr.Tags, width: pr.Width, height: pr.Height, seen: s.marginsBesides(p)})
	s.noteMargins(p, lay.margins)
	pg.Text, pg.at, pg.parts, pg.marked, pg.tree = lay.text, lay.at, lay.parts, lay.marked, lay.tree
	// The mask keeps every rune where it was, so what labels the text by the
	// engine's characters still lines up.
	pg.Text = sc.text(pg.Text)
	assess(pg)
	s.visibility(pg)
	s.applyDrawnIn(pg)
	return pg, nil
}

// pdfText is a page's text from its characters, with the index of the
// character each rune came from. The engine ends a line with "\r\n"; it
// marks a hyphen that ends a line as U+0002.
func pdfText(chars []pdfium.Char) (string, []int) {
	var b strings.Builder
	at := make([]int, 0, len(chars))
	for k, c := range chars {
		r := c.Unicode
		switch {
		case r == '\r':
			if k+1 < len(chars) && chars[k+1].Unicode == '\n' {
				continue
			}
			r = '\n'
		case r == 0:
			continue
		case r == 2:
			r = '-'
		case r > unicode.MaxRune || r >= 0xD800 && r <= 0xDFFF:
			r = unicode.ReplacementChar
		}
		b.WriteRune(r)
		at = append(at, k)
	}
	return b.String(), at
}

// Thresholds for a page's text to be marked unreliable: at least
// minSuspect characters and a tenth of them, or manySuspect whatever the
// share. A few unmapped symbols, bullets say, leave a page alone.
const (
	minSuspect  = 3
	manySuspect = 100
	// pictureCover is how much of a page an image must cover to be a picture
	// of the page, and ocrShare the share of its text a scanner's layer has
	// to be, invisible or under that picture.
	pictureCover = 0.75
	ocrShare     = 0.8
)

func suspect(n, of int) bool { return n >= manySuspect || n >= minSuspect && n*10 >= of }

// assess judges whether the page's text is what the page shows, from what
// the engine reports: fonts with no Unicode, characters text isn't made of,
// and a picture of the whole page with a scanner's text over or under it.
// It never compares the text with the drawn page; that is a separate check.
func assess(pg *pdfPage) {
	for _, c := range pg.chars {
		if c.Generated || unicode.IsSpace(c.Unicode) || c.Unicode == 0 {
			continue
		}
		pg.Chars++
		switch {
		case c.Unmapped:
			pg.Unmapped++
		case implausible(c.Unicode):
			pg.Implausible++
		}
	}
	cover, picture := 0.0, -1
	area := pg.Width * pg.Height
	texts, invisible := 0, 0
	for i, o := range pg.objects {
		switch {
		case o.Kind == pdfium.TextObject:
			texts++
			if o.Mode == 3 {
				invisible++
			}
		case o.Depth == 0 && area > 0 && (o.Kind == pdfium.ImageObject || o.Kind == pdfium.FormObject && holdsImage(pg.objects, i)):
			w := min(float64(o.Box[2]), pg.Width) - max(float64(o.Box[0]), 0)
			h := min(float64(o.Box[3]), pg.Height) - max(float64(o.Box[1]), 0)
			if w > 0 && h > 0 && w*h/area > cover {
				cover = w * h / area
			}
			if w > 0 && h > 0 && w*h/area >= pictureCover {
				picture = i
			}
		}
	}
	pg.Picture = float64(int(cover*100)) / 100
	under := 0
	for i, o := range pg.objects {
		if o.Kind == pdfium.TextObject && i < picture && o.Mode != 3 {
			under++
		}
	}
	var why []string
	if suspect(pg.Unmapped, pg.Chars) {
		why = append(why, Unmapped)
	}
	if suspect(pg.Implausible, pg.Chars) {
		why = append(why, Implausible)
	}
	switch {
	case picture >= 0 && pg.Chars > 0 && texts > 0 && float64(invisible+under) >= ocrShare*float64(texts):
		why = append(why, OCRLayer)
	case picture >= 0 && pg.Chars == 0:
		why = append(why, NoTextLayer)
	}
	pg.Unreliable = why
}

// holdsImage reports whether the form at i draws an image.
func holdsImage(objs []pdfium.Object, i int) bool {
	depth := objs[i].Depth
	for _, o := range objs[i+1:] {
		if o.Depth <= depth {
			return false
		}
		if o.Kind == pdfium.ImageObject {
			return true
		}
	}
	return false
}

// implausible is a character no text is made of: private-use and
// unassigned code points, surrogates, the replacement character, and
// control characters other than tabs and line breaks.
func implausible(r rune) bool {
	switch {
	case r == unicode.ReplacementChar, r == 0xFFFE, r == 0xFFFF:
		return true
	case r == '\t', r == '\n', r == '\r', r == 2:
		return false
	case unicode.Is(unicode.Co, r), unicode.Is(unicode.Cs, r), unicode.IsControl(r):
		return true
	}
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cf)
}

// signatures are the document's signatures, with how often the file was
// saved after each was made: the revisions past the bytes it covers.
func signatures(data []byte, sigs []pdfium.Signature) []PDFSignature {
	var out []PDFSignature
	for _, s := range sigs {
		ps := PDFSignature{SubFilter: s.SubFilter, Time: s.Time, Reason: s.Reason}
		r := s.ByteRange
		end := 0
		ok := len(r) >= 4 && len(r)%2 == 0
		for i := 0; ok && i < len(r); i += 2 {
			ok = r[i] >= 0 && r[i+1] >= 0 && r[i] >= end && r[i]+r[i+1] <= len(data)
			end = r[i] + r[i+1]
		}
		switch {
		case !ok:
			ps.Odd = "the bytes it says it covers aren't in the file"
		case r[0] != 0:
			ps.Odd = "it doesn't cover the file from its start"
		default:
			ps.Signed = end
			rest := data[end:]
			ps.EditsAfter = bytes.Count(rest, []byte("%%EOF"))
			if ps.EditsAfter == 0 && len(bytes.TrimSpace(rest)) > 0 {
				ps.Odd = fmt.Sprintf("%d bytes after what it covers aren't a later revision", len(rest))
			}
		}
		out = append(out, ps)
	}
	return out
}

func fieldsOf(fs []pdfium.Field) []PDFField {
	var out []PDFField
	for _, f := range fs {
		out = append(out, PDFField{Name: f.Name, Type: f.Type, Value: f.Value, Checked: f.Checked, Page: f.Page, Hidden: f.Hidden, ReadOnly: f.ReadOnly, Required: f.Required, Options: f.Options})
	}
	return out
}

// marginsBesides tells whether a page other than p has a margin line. When
// no other page has been read yet, it reads one next to p for its margins,
// so that a running header is known on the first page a call reads.
func (s *pdfSession) marginsBesides(p int) func(marginLine) bool {
	others := false
	for q := range s.margins {
		others = others || q != p
	}
	if !others && s.doc != nil && s.doc.Pages > 1 {
		q := p + 1
		if q > s.doc.Pages {
			q = p - 1
		}
		var pr pdfium.PageRead
		if s.do(func(d *pdfium.Document) (err error) { pr, err = d.Read(q - 1); return err }) == nil {
			s.noteMargins(q, layoutPage(layoutInput{chars: pr.Chars, objects: pr.Objects, tags: pr.Tags, width: pr.Width, height: pr.Height}).margins)
		}
	}
	return func(m marginLine) bool {
		for q, ms := range s.margins {
			if q != p && slices.Contains(ms, m) {
				return true
			}
		}
		return false
	}
}

func (s *pdfSession) noteMargins(p int, ms []marginLine) {
	if s.margins == nil {
		s.margins = map[int][]marginLine{}
	}
	if len(s.margins) < maxMarginPages {
		s.margins[p] = ms
	}
}

// maxMarginPages bounds the pages whose margin lines a session keeps.
const maxMarginPages = 2000
