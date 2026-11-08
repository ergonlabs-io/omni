package docs

import (
	"math"
	"strings"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// Visibility: which of a page's characters a person looking at the page
// can't see, and why, from how the engine says each is drawn: its render
// mode, colour and alpha, size, where it sits, what clips it, what is
// painted under and over it, and what layer it is in. It is DOC-13's
// prototype rules, hardened so that each reports only what it is sure of: a
// shape is judged by its outline, not its box; a path drawn only as a line
// is never a fill; an image covers text only where its pixels are opaque;
// and anything the rules can't be sure of (a curve, a transparent fill, a
// layer whose state isn't known) leaves the text unlabelled rather than
// guessing, except for layers, which are labelled as possibly hidden.
//
// Rules miss cases, and an attacker picks the case they miss: a lying
// ToUnicode map, a clip that is a curve, a form's /BBox, an annotation's
// appearance drawn over text. Rendering the page and reading it back (DOC-18)
// is the check behind these.

// Why a character is hidden, as codes for what reads the view as data. Each
// has its words in hiddenWords.
const (
	HiddenInvisible    = "invisible"
	HiddenClipOnly     = "clip-only"
	HiddenTransparent  = "transparent"
	HiddenTiny         = "tiny"
	HiddenSquashed     = "squashed"
	HiddenOffPage      = "off-page"
	HiddenClipped      = "clipped"
	HiddenCoveredImage = "covered-by-image"
	HiddenCoveredShape = "covered-by-shape"
	HiddenBackground   = "background-colour"
	HiddenLayerOff     = "layer-off"
	// HiddenLayerUnknown is text in a layer whose state omni couldn't read:
	// possibly hidden, not surely.
	HiddenLayerUnknown = "layer-unknown"
	// HiddenAnnotation is an annotation marked hidden, or placed off the page.
	HiddenAnnotation = "hidden-annotation"
)

// hiddenCodes are the codes in the order a label names them; a character's
// reasons are a bit set over it.
// The drawn check's codes come after the rules', so that its bits are the
// top ones (pdf_drawn.go).
var hiddenCodes = []string{HiddenInvisible, HiddenClipOnly, HiddenTransparent, HiddenTiny, HiddenSquashed, HiddenOffPage,
	HiddenClipped, HiddenCoveredImage, HiddenCoveredShape, HiddenBackground, HiddenLayerOff, HiddenLayerUnknown,
	DrawnHidden, DrawnMismatch, DrawnShown}

var hiddenWords = map[string]string{
	HiddenInvisible:    "drawn invisibly (render mode 3)",
	HiddenClipOnly:     "used only as a clip (render mode 7)",
	HiddenTransparent:  "fully transparent",
	HiddenTiny:         "too small to read",
	HiddenSquashed:     "squashed too thin to read",
	HiddenOffPage:      "outside the visible page",
	HiddenClipped:      "clipped away",
	HiddenCoveredImage: "covered by an image",
	HiddenCoveredShape: "covered by a shape drawn over it",
	HiddenBackground:   "the colour of what's behind it",
	HiddenLayerOff:     "in a layer that is turned off",
}

// labelLayerUnknown is the label for text whose layer's state isn't known.
const labelLayerUnknown = "possibly hidden: in an optional-content layer, which omni couldn't tell is shown"

type why uint16

const (
	whyLayerUnknown why = 1 << 11
	// whyRules are the rules' reasons; the rest are the drawn check's.
	whyRules why = 1<<12 - 1
	// whyNotDrawn: the page as drawn doesn't show it. whyMismatch: it shows
	// other text there. whyShown: the rules say it's hidden, but the page as
	// drawn shows it.
	whyNotDrawn why = 1 << 12
	whyMismatch why = 1 << 13
	whyShown    why = 1 << 14
)

func bit(code string) why {
	for i, c := range hiddenCodes {
		if c == code {
			return 1 << i
		}
	}
	return 0
}

func (w why) codes() []string {
	var out []string
	for i, c := range hiddenCodes {
		if w&(1<<i) != 0 {
			out = append(out, c)
		}
	}
	return out
}

// sure is the reasons that make text surely hidden: the rules', without the
// layer whose state is unknown unless the page as drawn doesn't show it
// either; none, when the page as drawn shows it.
func (w why) sure() why {
	switch {
	case w&whyShown != 0:
		return 0
	case w&whyLayerUnknown != 0 && w&whyNotDrawn != 0:
		return w & whyRules
	}
	return w & whyRules &^ whyLayerUnknown
}

// mismatch is text the page as drawn shows differently.
func (w why) mismatch() bool { return w&whyMismatch != 0 }

func (w why) labels() []string {
	var words []string
	for _, c := range (w & whyRules &^ whyLayerUnknown).codes() {
		words = append(words, hiddenWords[c])
	}
	layer := w&whyLayerUnknown != 0
	var out []string
	switch {
	case w.mismatch():
		out = append(out, labelMismatch)
	case w&whyShown != 0:
		if layer {
			words = append(words, "in an optional-content layer omni couldn't tell is shown")
		}
		out = append(out, "possibly hidden: by omni's rules "+strings.Join(words, ", ")+", but the page as drawn shows it")
	case w&whyNotDrawn != 0 && (len(words) > 0 || layer):
		if layer {
			words = append(words, "in an optional-content layer omni couldn't tell is shown")
		}
		out = append(out, "hidden: "+strings.Join(words, ", ")+", and the page as drawn doesn't show it")
	case w&whyNotDrawn != 0:
		out = append(out, labelNotDrawn)
	default:
		if len(words) > 0 {
			out = append(out, "hidden: "+strings.Join(words, ", "))
		}
		if layer {
			out = append(out, labelLayerUnknown)
		}
	}
	return out
}

// The drawn check's labels for text the rules didn't flag.
const (
	labelNotDrawn = "possibly hidden: the page as drawn doesn't show it where the text layer puts it"
	labelMismatch = "mismatch: the text layer has this, but the page as drawn shows other text here"
)

// Thresholds. A person can't read text whose glyphs take less than a point,
// or one squashed to under a point and a twelfth of its height; text whose
// luminance is within 0.06 of what's behind it, its alpha taken in; or
// text whose alpha is under 2.5%.
const (
	minReadable    = 1.2 // the loose box's larger side, in points: about a 1-point font
	squash         = 0.08
	minThin        = 1.0
	pdfMinContrast = 0.06
	maxInvisAlpha  = 6
	// edgeMargin is how far, in points, a point must be from an outline's
	// edge for the rules to say it is inside or outside.
	edgeMargin = 0.5
)

// visibility judges each character of pg, and its annotations.
func (s *pdfSession) visibility(pg *pdfPage) {
	pg.why = make([]why, len(pg.chars))
	ocr := false
	for _, u := range pg.Unreliable {
		ocr = ocr || u == OCRLayer
	}
	var ly *layers
	needLayers := false
	for _, o := range pg.objects {
		needLayers = needLayers || len(o.Layers) > 0
	}
	if needLayers {
		ly = s.layerConfig()
	}
	v := &judge{pg: pg, layers: ly, ocr: ocr}
	for i, o := range pg.objects {
		if o.Kind == pdfium.PathObject && o.Filled || o.Kind == pdfium.ImageObject || o.Kind == pdfium.ShadingObject {
			v.paints = append(v.paints, i)
		}
	}
	for i := range pg.chars {
		c := &pg.chars[i]
		if c.Generated || c.Unicode == 0 || unicode.IsSpace(c.Unicode) || c.Unicode == 2 {
			continue
		}
		if c.Object < 0 {
			pg.Unchecked++
		}
		pg.why[i] = v.char(c)
	}
	pg.count()
}

// count is what the page hides, from its characters' reasons and its
// annotations.
func (pg *pdfPage) count() {
	pg.Hidden, pg.Possibly, pg.NotDrawn, pg.Mismatched, pg.ShownDrawn = 0, 0, 0, 0, 0
	var seen why
	for _, w := range pg.why {
		seen |= w
		switch {
		case w.mismatch():
			pg.Mismatched++
		case w.sure() != 0:
			pg.Hidden++
		case w != 0:
			pg.Possibly++
		}
		switch {
		case w&whyNotDrawn != 0:
			pg.NotDrawn++
		case w&whyShown != 0:
			pg.ShownDrawn++
		}
	}
	pg.HiddenWhy = (seen & whyRules).codes()
	for _, a := range pg.annots {
		if annotHidden(a, pg.visible) {
			pg.HiddenWhy = append(pg.HiddenWhy, HiddenAnnotation)
			break
		}
	}
}

// layerConfig is the document's layer configuration, read once.
func (s *pdfSession) layerConfig() *layers {
	if !s.layersRead {
		s.layers, s.layersRead = readLayers(s.data), true
	}
	return s.layers
}

type judge struct {
	pg     *pdfPage
	layers *layers
	ocr    bool
	paints []int // filled paths, images and shadings, in painting order
}

func (v *judge) char(c *pdfium.Char) why {
	var w why
	fills := c.Mode == 0 || c.Mode == 2 || c.Mode == 4 || c.Mode == 6
	strokes := c.Mode == 1 || c.Mode == 2 || c.Mode == 5 || c.Mode == 6
	alpha := v.alpha(c)
	switch {
	case c.Mode == 3:
		if !v.ocr {
			w |= bit(HiddenInvisible)
		}
	case c.Mode == 7:
		w |= bit(HiddenClipOnly)
	case (!fills || alpha(c.Fill) <= maxInvisAlpha) && (!strokes || alpha(c.Stroke) <= maxInvisAlpha):
		w |= bit(HiddenTransparent)
	}
	loose := c.Loose
	if loose == ([4]float32{}) {
		loose = c.Box
	}
	lw, lh := loose[2]-loose[0], loose[3]-loose[1]
	thick, thin := max(lw, lh), min(lw, lh)
	tw, th := c.Box[2]-c.Box[0], c.Box[3]-c.Box[1]
	switch {
	case thick < minReadable:
		w |= bit(HiddenTiny)
	case thin < squash*thick && thin < minThin && min(tw, th) < squash*thick && min(tw, th) < minThin && !unicode.In(c.Unicode, unicode.Mn, unicode.Me, unicode.Cf):
		w |= bit(HiddenSquashed)
	}
	x, y := (c.Box[0]+c.Box[2])/2, (c.Box[1]+c.Box[3])/2
	if c.Box == ([4]float32{}) {
		x, y = (loose[0]+loose[2])/2, (loose[1]+loose[3])/2
	}
	if vb := v.pg.visible; vb[2] > vb[0] && vb[3] > vb[1] && (x < vb[0] || x > vb[2] || y < vb[1] || y > vb[3]) {
		w |= bit(HiddenOffPage)
	}
	if c.Object < 0 {
		return w
	}
	o := v.pg.objects[c.Object]
	if clipAt(o.Clip, x, y) == outside {
		w |= bit(HiddenClipped)
	}
	for _, name := range o.Layers {
		switch v.layers.state(name) {
		case layerOff:
			w |= bit(HiddenLayerOff)
		case layerUnknown:
			w |= whyLayerUnknown
		}
	}
	if w&bit(HiddenLayerOff) != 0 {
		w &^= whyLayerUnknown
	}
	if cw := v.covered(c); cw != 0 {
		w |= cw
	}
	if w&(bit(HiddenInvisible)|bit(HiddenClipOnly)|bit(HiddenTransparent)) == 0 && v.blends(c, fills, strokes, alpha, x, y) {
		w |= bit(HiddenBackground)
	}
	return w
}

// alpha is a colour's alpha as drawn: its own, times that of each form the
// character's object is in.
func (v *judge) alpha(c *pdfium.Char) func([4]uint8) float64 {
	k := 1.0
	if c.Object >= 0 {
		for p := v.pg.objects[c.Object].Parent; p >= 0; p = v.pg.objects[p].Parent {
			k *= float64(v.pg.objects[p].Fill[3]) / 255
		}
	}
	return func(col [4]uint8) float64 { return float64(col[3]) * k }
}

// shown reports whether an object is surely drawn, by its layers: in none,
// or only in layers that are on.
func (v *judge) shown(o pdfium.Object) layerState {
	st := layerOn
	for _, name := range o.Layers {
		switch v.layers.state(name) {
		case layerOff:
			return layerOff
		case layerUnknown:
			st = layerUnknown
		}
	}
	return st
}

// covered is whether something opaque is painted over the whole of the
// character's glyph after it.
func (v *judge) covered(c *pdfium.Char) why {
	box := c.Box
	if box[2] <= box[0] || box[3] <= box[1] {
		return 0
	}
	for _, j := range v.paints {
		if j <= c.Object {
			continue
		}
		o := v.pg.objects[j]
		pb := o.PageBox
		if pb[0] > box[0]+edgeMargin || pb[1] > box[1]+edgeMargin || pb[2] < box[2]-edgeMargin || pb[3] < box[3]-edgeMargin {
			continue
		}
		if o.Transparent || v.shown(o) != layerOn || clipBox(o.Clip, box) != inside {
			continue
		}
		switch o.Kind {
		case pdfium.PathObject:
			if o.Fill[3] == 255 && o.Shape != nil && boxIn(*o.Shape, box, o.EvenOdd) == inside {
				return bit(HiddenCoveredShape)
			}
		case pdfium.ImageObject:
			if !v.ocr && !o.Skewed && maskCovers(o.Opaque, pb, box) {
				return bit(HiddenCoveredImage)
			}
		}
	}
	return 0
}

// blends is whether the character's colour, as drawn, is within
// pdfMinContrast of what is painted behind its centre. What's behind is known
// only when it is a filled shape surely there, or nothing, which is the
// white of the page; an image, a shading, a transparent fill or a shape
// the point is near the edge of leaves it unknown, and the rule silent.
func (v *judge) blends(c *pdfium.Char, fills, strokes bool, alpha func([4]uint8) float64, x, y float32) bool {
	bg := [4]uint8{255, 255, 255, 255}
	objs := v.pg.objects
look:
	for k := len(v.paints) - 1; k >= 0; k-- {
		j := v.paints[k]
		if j >= c.Object {
			continue
		}
		o := objs[j]
		pb := o.PageBox
		if x < pb[0] || x > pb[2] || y < pb[1] || y > pb[3] {
			continue
		}
		switch v.shown(o) {
		case layerOff:
			continue
		case layerUnknown:
			return false
		}
		switch clipAt(o.Clip, x, y) {
		case outside:
			continue
		case unsure:
			return false
		}
		if o.Kind != pdfium.PathObject || o.Shape == nil {
			return false
		}
		switch pointIn(*o.Shape, x, y, o.EvenOdd) {
		case outside:
			continue
		case unsure:
			return false
		}
		if o.Transparent || o.Fill[3] != 255 {
			return false
		}
		bg = o.Fill
		break look
	}
	lb := luma(bg)
	low := func(col [4]uint8) bool { return alpha(col)/255*math.Abs(luma(col)-lb) < pdfMinContrast }
	return (!fills || low(c.Fill)) && (!strokes || low(c.Stroke)) && (fills || strokes)
}

func luma(c [4]uint8) float64 {
	return 0.2126*float64(c[0])/255 + 0.7152*float64(c[1])/255 + 0.0722*float64(c[2])/255
}

// annotHidden is an annotation a person doesn't see: marked hidden or not
// to be viewed, or placed wholly off the visible page.
func annotHidden(a pdfium.Annot, vb [4]float32) bool {
	if a.Flags&(2|32) != 0 {
		return true
	}
	r := a.Rect
	return vb[2] > vb[0] && (r[2] < vb[0] || r[0] > vb[2] || r[3] < vb[1] || r[1] > vb[3])
}

// Geometry. Every test answers inside, outside or unsure, and unsure is
// never taken as either.
type region uint8

const (
	unsure region = iota
	inside
	outside
)

// pointIn is where x, y is in an outline filled by its rule. A curved
// outline is known only to lie within its points' box.
func pointIn(ol pdfium.Outline, x, y float32, evenOdd bool) region {
	if len(ol.Polygons) == 0 {
		return outside
	}
	if ol.Curved {
		l, b, r, t := bounds(ol)
		if x < l-edgeMargin || x > r+edgeMargin || y < b-edgeMargin || y > t+edgeMargin {
			return outside
		}
		return unsure
	}
	winding, crossings := 0, 0
	for _, poly := range ol.Polygons {
		for k := range poly {
			a, b := poly[k], poly[(k+1)%len(poly)]
			if segDist(a, b, x, y) < edgeMargin {
				return unsure
			}
			if (a[1] <= y) != (b[1] <= y) {
				xi := a[0] + (y-a[1])/(b[1]-a[1])*(b[0]-a[0])
				if x < xi {
					crossings++
					if b[1] > a[1] {
						winding++
					} else {
						winding--
					}
				}
			}
		}
	}
	in := winding != 0
	if evenOdd {
		in = crossings%2 == 1
	}
	if in {
		return inside
	}
	return outside
}

// boxIn is whether the whole of box is inside an outline: its corners and
// centre inside, and no edge crossing it.
func boxIn(ol pdfium.Outline, box [4]float32, evenOdd bool) region {
	if ol.Curved || len(ol.Polygons) == 0 {
		return unsure
	}
	for _, p := range [][2]float32{{box[0], box[1]}, {box[2], box[1]}, {box[0], box[3]}, {box[2], box[3]}, {(box[0] + box[2]) / 2, (box[1] + box[3]) / 2}} {
		if pointIn(ol, p[0], p[1], evenOdd) != inside {
			return unsure
		}
	}
	for _, poly := range ol.Polygons {
		for k := range poly {
			if segHitsBox(poly[k], poly[(k+1)%len(poly)], box) {
				return unsure
			}
		}
	}
	return inside
}

// clipAt is where x, y is in an object's clip. A clip path's rule isn't
// known, so inside is inside by both rules and outside is outside by both.
func clipAt(clips []pdfium.Outline, x, y float32) region {
	res := inside
	for _, c := range clips {
		odd, wind := pointIn(c, x, y, true), pointIn(c, x, y, false)
		switch {
		case wind == outside:
			return outside
		case odd != inside:
			res = unsure
		}
	}
	return res
}

func clipBox(clips []pdfium.Outline, box [4]float32) region {
	for _, c := range clips {
		if boxIn(c, box, true) != inside {
			return unsure
		}
	}
	return inside
}

// maskCovers is whether every cell of an image's opacity mask under box is
// opaque.
func maskCovers(m *pdfium.Mask, pb, box [4]float32) bool {
	if m == nil || m.W == 0 || m.H == 0 {
		return false
	}
	w, h := pb[2]-pb[0], pb[3]-pb[1]
	if w <= 0 || h <= 0 {
		return false
	}
	x0 := int(math.Floor(float64(float32(m.W) * (box[0] - pb[0]) / w)))
	x1 := int(math.Floor(float64(float32(m.W) * (box[2] - pb[0]) / w)))
	y0 := int(math.Floor(float64(float32(m.H) * (pb[3] - box[3]) / h)))
	y1 := int(math.Floor(float64(float32(m.H) * (pb[3] - box[1]) / h)))
	x0, y0 = max(x0, 0), max(y0, 0)
	x1, y1 = min(x1, m.W-1), min(y1, m.H-1)
	if x0 > x1 || y0 > y1 {
		return false
	}
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			if !m.Opaque[y*m.W+x] {
				return false
			}
		}
	}
	return true
}

func bounds(ol pdfium.Outline) (l, b, r, t float32) {
	l, b, r, t = float32(math.Inf(1)), float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.Inf(-1))
	for _, poly := range ol.Polygons {
		for _, p := range poly {
			l, b, r, t = min(l, p[0]), min(b, p[1]), max(r, p[0]), max(t, p[1])
		}
	}
	return
}

func segDist(a, b pdfium.Point, x, y float32) float32 {
	dx, dy := float64(b[0]-a[0]), float64(b[1]-a[1])
	px, py := float64(x-a[0]), float64(y-a[1])
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, (px*dx+py*dy)/l2))
	}
	return float32(math.Hypot(px-t*dx, py-t*dy))
}

// segHitsBox is whether the segment a-b passes through box's inside, by
// Liang-Barsky clipping.
func segHitsBox(a, b pdfium.Point, box [4]float32) bool {
	t0, t1 := 0.0, 1.0
	dx, dy := float64(b[0]-a[0]), float64(b[1]-a[1])
	for _, e := range [][2]float64{
		{-dx, float64(a[0] - box[0])}, {dx, float64(box[2] - a[0])},
		{-dy, float64(a[1] - box[1])}, {dy, float64(box[3] - a[1])},
	} {
		p, q := e[0], e[1]
		if p == 0 {
			if q <= 0 {
				return false
			}
			continue
		}
		r := q / p
		if p < 0 {
			t0 = math.Max(t0, r)
		} else {
			t1 = math.Min(t1, r)
		}
		if t0 >= t1 {
			return false
		}
	}
	return true
}
