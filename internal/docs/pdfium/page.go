package pdfium

import (
	"math"

	"github.com/klippa-app/go-pdfium/enums"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
)

// MaxChars bounds the characters Read takes from one page. A dense page of
// text has a few thousand.
const MaxChars = 200_000

// MaxObjects bounds the page objects Read lists from one page, forms included.
const MaxObjects = 20_000

// maxFormDepth is how deep Read looks into forms drawn inside forms.
const maxFormDepth = 8

// Bounds on the outlines Read takes: points in one path or clip path, and
// points on one page. A path past them has only its box.
const (
	MaxPathPoints = 256
	MaxPagePoints = 100_000
	// MaxAnnots bounds the annotations Read lists from one page.
	MaxAnnots = 200
)

// Char is one character of a page's text layer, in PDFium's order. It is
// what omni's own rules read to judge the text: what it is, where it is,
// what drew it, and whether its font said what it is.
type Char struct {
	Unicode rune
	// Box is the glyph's box on the page, in points from the bottom left:
	// left, bottom, right, top.
	Box [4]float32
	// Loose is the box the font gives the character on the page, its advance
	// across and its ascent and descent up, in the same order. It is how
	// much room the character takes, however thin its glyph.
	Loose [4]float32
	// Size is the font size in points.
	Size float32
	// Fill and Stroke are the fill and stroke colours, as red, green, blue
	// and alpha.
	Fill, Stroke [4]uint8
	// Object is the index in PageRead.Objects of the text object that drew
	// it, or -1 when that isn't known. Mode is that object's render mode.
	Object int
	Mode   int
	// Generated is a space or line break PDFium put in between words and
	// lines. The page draws nothing for it, so it has no box.
	Generated bool
	// Unmapped is a character whose font gives no Unicode for it, so Unicode
	// is PDFium's guess, often the font's own code.
	Unmapped bool
	// MCID is the marked-content id of the text object the character is
	// drawn by, which ties it to the page's structure tree; -1 when the page
	// has no tree or the character isn't marked.
	MCID int
}

// MaxTags bounds the structure-tree nodes Read takes from one page, and
// maxTagDepth how deep it follows the tree.
const (
	MaxTags     = 20_000
	maxTagDepth = 64
)

// Tag is one node of a page's structure tree, in the tree's order (a node
// before what it holds): an element such as P, H1, Table, TR, TD, L or LI, or
// a piece of marked content, which the characters with its MCID belong to.
// The tree is what a tagged PDF says its reading order and structure are;
// nothing checks it against the page, which is the reader's job.
type Tag struct {
	// Role is an element's type, as the file names it; "" for marked content.
	Role string
	// Parent is the index in Tags of the element this node is in; -1 at the
	// top of the tree.
	Parent int
	// MCID is marked content's id on this page; -1 for an element.
	MCID int
}

// ObjectKind is what a page object is.
type ObjectKind uint8

const (
	OtherObject ObjectKind = iota
	TextObject
	PathObject
	ImageObject
	ShadingObject
	FormObject
)

// Point is a point on the page, in points from the bottom left.
type Point [2]float32

// Outline is a shape on the page: closed polygons, each a list of points.
// Curved is set when any edge is a curve, drawn here as a straight line
// between its ends, so the polygon is only near the shape.
type Outline struct {
	Polygons [][]Point
	Curved   bool
}

// Object is one page object, in painting order: what is listed later is
// drawn over what is listed earlier.
type Object struct {
	Kind ObjectKind
	// Box is its bounds, in points from the bottom left: left, bottom, right,
	// top. For an object inside a form, it is in the form's space.
	Box [4]float32
	// PageBox is its bounds on the page, whatever form it is in.
	PageBox [4]float32
	// Skewed is set when what places it on the page rotates or skews it, so
	// PageBox is larger than what it draws.
	Skewed bool
	// Mode is a text object's render mode: 3 draws nothing, 7 only clips.
	Mode int
	// Depth is how many forms it is inside; 0 is the page itself. Parent is
	// the index of the form it is in, or -1.
	Depth  int
	Parent int
	// Fill and Stroke are its colours, as red, green, blue and alpha.
	Fill, Stroke [4]uint8
	// Filled is a path that fills its inside, by the even-odd rule when
	// EvenOdd is set. A path drawn only as a line isn't filled, whatever its
	// fill colour says.
	Filled, EvenOdd bool
	// Transparent is drawn with transparency: an alpha, a soft mask or a
	// blend mode, its own or a form's it is in.
	Transparent bool
	// Layers are the optional-content groups it is marked as in, its own and
	// its forms': each one's /Name, or "" for a mark that names none, such as
	// a membership dictionary. Nil is in none.
	Layers []string
	// Clip is where its clip paths, its own and its forms', let it draw: on
	// the page, the polygons all intersected. Nil is not clipped.
	Clip []Outline
	// Shape is a filled path's outline on the page, read for paths that lie
	// under or over text; nil when it wasn't read.
	Shape *Outline
	// Opaque is where an image drawn over text paints fully opaque, its own
	// mask taken into account; nil when it wasn't read.
	Opaque *Mask
}

// Mask is a grid over an object's PageBox, its first row at the top: a
// cell is set where every pixel in it is fully opaque.
type Mask struct {
	W, H   int
	Opaque []bool
}

// At reports whether the cell holding the page point x, y is opaque, for a
// mask over box.
func (m *Mask) At(box [4]float32, x, y float32) bool {
	if m == nil || m.W == 0 || m.H == 0 || box[2] <= box[0] || box[3] <= box[1] {
		return false
	}
	cx := int(float32(m.W) * (x - box[0]) / (box[2] - box[0]))
	cy := int(float32(m.H) * (box[3] - y) / (box[3] - box[1]))
	if cx < 0 || cy < 0 || cx >= m.W || cy >= m.H {
		return false
	}
	return m.Opaque[cy*m.W+cx]
}

// Annot is an annotation on a page.
type Annot struct {
	// Subtype is its kind, as the PDF names it, such as "FreeText".
	Subtype string
	// Flags are its /F flags: 1 invisible, 2 hidden, 32 not shown on screen.
	Flags int
	// Rect is where it sits on the page.
	Rect [4]float32
	// Contents is its /Contents, the text it holds.
	Contents string
}

// PageRead is one page as Read finds it.
type PageRead struct {
	// Width and Height are the page's size in points.
	Width, Height float64
	// Visible is the part of the page a viewer shows: its crop box within
	// its media box.
	Visible [4]float32
	// Rotation is how far the page is turned clockwise when shown, in
	// quarter turns, 0 to 3. Boxes are in the page's own space, unturned.
	Rotation int
	Chars    []Char
	// CutChars is how many characters past MaxChars were left out.
	CutChars int
	Objects  []Object
	// CutObjects is set when the page has more than MaxObjects objects, or
	// forms nested deeper than Read looks.
	CutObjects bool
	Annots     []Annot
	// CutAnnots is how many annotations past MaxAnnots were left out.
	CutAnnots int
	// Tags is the page's structure tree, empty when the file has none for
	// it; CutTags is set when it has more than MaxTags nodes or is deeper
	// than Read follows.
	Tags    []Tag
	CutTags bool
}

// matrix is a PDF transform: a b c d e f.
type matrix [6]float64

var identity = matrix{1, 0, 0, 1, 0, 0}

// then is m followed by n: a point mapped by m, then by n.
func (m matrix) then(n matrix) matrix {
	return matrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func (m matrix) apply(x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}

func (m matrix) skewed() bool { return math.Abs(m[1]) > 1e-6 || math.Abs(m[2]) > 1e-6 }

// box maps a box by m, as the box around its four corners.
func (m matrix) box(b [4]float32) [4]float32 {
	l, bo, r, t := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, c := range [][2]float32{{b[0], b[1]}, {b[2], b[1]}, {b[0], b[3]}, {b[2], b[3]}} {
		x, y := m.apply(float64(c[0]), float64(c[1]))
		l, bo, r, t = math.Min(l, x), math.Min(bo, y), math.Max(r, x), math.Max(t, y)
	}
	return [4]float32{float32(l), float32(bo), float32(r), float32(t)}
}

// Read reads page i, from 0: its characters, its objects and its
// annotations.
func (d *Document) Read(i int) (PageRead, error) {
	var pr PageRead
	inst := d.e.inst
	err := d.e.guard(func() error {
		if i < 0 || i >= d.Pages {
			return &Error{Kind: Page}
		}
		lp, err := inst.FPDF_LoadPage(&requests.FPDF_LoadPage{Document: d.ref, Index: i})
		if err != nil {
			return err
		}
		defer inst.FPDF_ClosePage(&requests.FPDF_ClosePage{Page: lp.Page})
		pg := requests.Page{ByReference: &lp.Page}
		if w, err := inst.FPDF_GetPageWidthF(&requests.FPDF_GetPageWidthF{Page: pg}); err == nil {
			pr.Width = float64(w.PageWidth)
		}
		if h, err := inst.FPDF_GetPageHeightF(&requests.FPDF_GetPageHeightF{Page: pg}); err == nil {
			pr.Height = float64(h.PageHeight)
		}
		pr.Visible = d.visible(pg, pr.Width, pr.Height)
		if rot, err := inst.FPDFPage_GetRotation(&requests.FPDFPage_GetRotation{Page: pg}); err == nil && rot.PageRotation >= 0 {
			pr.Rotation = int(rot.PageRotation) % 4
		}
		r := &reader{d: d, pr: &pr}
		r.objects(pg)
		tp, err := inst.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: pg})
		if err != nil {
			return err
		}
		defer inst.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: tp.TextPage})
		d.tags(pg, &pr)
		if err := r.chars(tp.TextPage); err != nil {
			return err
		}
		r.outlines(pg)
		d.annots(pg, &pr)
		return nil
	})
	return pr, err
}

// visible is the page's crop box within its media box. A page with neither
// is its size from the origin.
func (d *Document) visible(pg requests.Page, w, h float64) [4]float32 {
	inst := d.e.inst
	box := [4]float32{0, 0, float32(w), float32(h)}
	if m, err := inst.FPDFPage_GetMediaBox(&requests.FPDFPage_GetMediaBox{Page: pg}); err == nil {
		box = norm([4]float32{m.Left, m.Bottom, m.Right, m.Top})
	}
	if c, err := inst.FPDFPage_GetCropBox(&requests.FPDFPage_GetCropBox{Page: pg}); err == nil {
		c := norm([4]float32{c.Left, c.Bottom, c.Right, c.Top})
		box = [4]float32{max(box[0], c[0]), max(box[1], c[1]), min(box[2], c[2]), min(box[3], c[3])}
	}
	return box
}

func norm(b [4]float32) [4]float32 {
	return [4]float32{min(b[0], b[2]), min(b[1], b[3]), max(b[0], b[2]), max(b[1], b[3])}
}

// reader is one page being read: the objects' handles, kept until the page
// closes, and what places each on the page.
type reader struct {
	d      *Document
	pr     *PageRead
	refs   []references.FPDF_PAGEOBJECT
	place  []matrix // from an object's space (its form's) to the page
	points int      // outline points read so far
	// byBox finds a text object by its bounds, which is how a character's
	// object is matched: go-pdfium gives a new handle for every call.
	byBox map[[4]float32][]int
}

// objects lists the page's objects in painting order, looking into forms.
func (r *reader) objects(pg requests.Page) {
	inst := r.d.e.inst
	pr := r.pr
	r.byBox = map[[4]float32][]int{}
	n, err := inst.FPDFPage_CountObjects(&requests.FPDFPage_CountObjects{Page: pg})
	if err != nil {
		return
	}
	var walk func(get func(int) (references.FPDF_PAGEOBJECT, error), count, depth, parent int, place matrix)
	walk = func(get func(int) (references.FPDF_PAGEOBJECT, error), count, depth, parent int, place matrix) {
		for k := 0; k < count; k++ {
			if len(pr.Objects) >= MaxObjects {
				pr.CutObjects = true
				return
			}
			ref, err := get(k)
			if err != nil {
				continue
			}
			o := Object{Depth: depth, Parent: parent}
			if t, err := inst.FPDFPageObj_GetType(&requests.FPDFPageObj_GetType{PageObject: ref}); err == nil {
				o.Kind = map[enums.FPDF_PAGEOBJ]ObjectKind{
					enums.FPDF_PAGEOBJ_TEXT: TextObject, enums.FPDF_PAGEOBJ_PATH: PathObject,
					enums.FPDF_PAGEOBJ_IMAGE: ImageObject, enums.FPDF_PAGEOBJ_SHADING: ShadingObject,
					enums.FPDF_PAGEOBJ_FORM: FormObject,
				}[t.Type]
			}
			if b, err := inst.FPDFPageObj_GetBounds(&requests.FPDFPageObj_GetBounds{PageObject: ref}); err == nil {
				o.Box = [4]float32{b.Left, b.Bottom, b.Right, b.Top}
			}
			o.PageBox = place.box(o.Box)
			o.Skewed = place.skewed()
			if f, err := inst.FPDFPageObj_GetFillColor(&requests.FPDFPageObj_GetFillColor{PageObject: ref}); err == nil {
				o.Fill = rgba(f.FillColor.R, f.FillColor.G, f.FillColor.B, f.FillColor.A)
			}
			if t, err := inst.FPDFPageObj_HasTransparency(&requests.FPDFPageObj_HasTransparency{PageObject: ref}); err == nil {
				o.Transparent = t.HasTransparency
			}
			switch o.Kind {
			case TextObject:
				if m, err := inst.FPDFTextObj_GetTextRenderMode(&requests.FPDFTextObj_GetTextRenderMode{PageObject: ref}); err == nil {
					o.Mode = int(m.TextRenderMode)
				}
				r.byBox[o.Box] = append(r.byBox[o.Box], len(pr.Objects))
			case PathObject:
				if m, err := inst.FPDFPath_GetDrawMode(&requests.FPDFPath_GetDrawMode{PageObject: ref}); err == nil {
					o.Filled = m.FillMode != enums.FPDF_FILLMODE_NONE
					o.EvenOdd = m.FillMode == enums.FPDF_FILLMODE_ALTERNATE
				}
			}
			if parent >= 0 {
				p := pr.Objects[parent]
				o.Transparent = o.Transparent || p.Transparent
				o.Layers = append(o.Layers, p.Layers...)
			}
			o.Layers = append(o.Layers, r.layers(ref)...)
			pr.Objects = append(pr.Objects, o)
			r.refs = append(r.refs, ref)
			r.place = append(r.place, place)
			if o.Kind != FormObject {
				continue
			}
			if depth+1 > maxFormDepth {
				pr.CutObjects = true
				continue
			}
			inner := place
			if m, err := inst.FPDFPageObj_GetMatrix(&requests.FPDFPageObj_GetMatrix{PageObject: ref}); err == nil {
				inner = matrix{float64(m.Matrix.A), float64(m.Matrix.B), float64(m.Matrix.C), float64(m.Matrix.D), float64(m.Matrix.E), float64(m.Matrix.F)}.then(place)
			}
			c, err := inst.FPDFFormObj_CountObjects(&requests.FPDFFormObj_CountObjects{PageObject: ref})
			if err != nil {
				continue
			}
			self := len(pr.Objects) - 1
			walk(func(i int) (references.FPDF_PAGEOBJECT, error) {
				fo, err := inst.FPDFFormObj_GetObject(&requests.FPDFFormObj_GetObject{PageObject: ref, Index: uint64(i)})
				if err != nil {
					return "", err
				}
				return fo.PageObject, nil
			}, c.Count, depth+1, self, inner)
		}
	}
	walk(func(i int) (references.FPDF_PAGEOBJECT, error) {
		po, err := inst.FPDFPage_GetObject(&requests.FPDFPage_GetObject{Page: pg, Index: i})
		if err != nil {
			return "", err
		}
		return po.PageObject, nil
	}, n.Count, 0, -1, identity)
}

func rgba(r, g, b, a uint) [4]uint8 { return [4]uint8{uint8(r), uint8(g), uint8(b), uint8(a)} }

// layers are the optional-content groups an object's own marks put it in.
func (r *reader) layers(ref references.FPDF_PAGEOBJECT) []string {
	inst := r.d.e.inst
	n, err := inst.FPDFPageObj_CountMarks(&requests.FPDFPageObj_CountMarks{PageObject: ref})
	if err != nil || n.Count == 0 {
		return nil
	}
	var out []string
	for k := 0; k < min(n.Count, 32); k++ {
		m, err := inst.FPDFPageObj_GetMark(&requests.FPDFPageObj_GetMark{PageObject: ref, Index: uint64(k)})
		if err != nil {
			continue
		}
		nm, err := inst.FPDFPageObjMark_GetName(&requests.FPDFPageObjMark_GetName{PageObjectMark: m.Mark})
		if err != nil || nm.Name != "OC" {
			continue
		}
		name := ""
		if v, err := inst.FPDFPageObjMark_GetParamStringValue(&requests.FPDFPageObjMark_GetParamStringValue{PageObjectMark: m.Mark, Key: "Name"}); err == nil {
			name = v.Value
		}
		if t, err := inst.FPDFPageObjMark_GetParamStringValue(&requests.FPDFPageObjMark_GetParamStringValue{PageObjectMark: m.Mark, Key: "Type"}); err == nil && t.Value == "OCMD" {
			name = ""
		}
		out = append(out, name)
	}
	return out
}

func (r *reader) chars(t references.FPDF_TEXTPAGE) error {
	inst := r.d.e.inst
	pr := r.pr
	n, err := inst.FPDFText_CountChars(&requests.FPDFText_CountChars{TextPage: t})
	if err != nil || n.Count <= 0 {
		return err
	}
	count := min(n.Count, MaxChars)
	pr.CutChars = n.Count - count
	pr.Chars = make([]Char, 0, count)
	last := -1
	marked := false
	for _, g := range pr.Tags {
		marked = marked || g.MCID >= 0
	}
	for k := range count {
		u, err := inst.FPDFText_GetUnicode(&requests.FPDFText_GetUnicode{TextPage: t, Index: k})
		if err != nil {
			return err
		}
		c := Char{Unicode: rune(u.Unicode), Object: -1, MCID: -1}
		if g, err := inst.FPDFText_IsGenerated(&requests.FPDFText_IsGenerated{TextPage: t, Index: k}); err == nil && g.IsGenerated {
			c.Generated = true
			pr.Chars = append(pr.Chars, c)
			continue
		}
		if m, err := inst.FPDFText_HasUnicodeMapError(&requests.FPDFText_HasUnicodeMapError{TextPage: t, Index: k}); err == nil {
			c.Unmapped = m.HasUnicodeMapError
		}
		if b, err := inst.FPDFText_GetCharBox(&requests.FPDFText_GetCharBox{TextPage: t, Index: k}); err == nil {
			c.Box = [4]float32{float32(b.Left), float32(b.Bottom), float32(b.Right), float32(b.Top)}
		}
		if b, err := inst.FPDFText_GetLooseCharBox(&requests.FPDFText_GetLooseCharBox{TextPage: t, Index: k}); err == nil {
			c.Loose = norm([4]float32{b.Rect.Left, b.Rect.Bottom, b.Rect.Right, b.Rect.Top})
		}
		if s, err := inst.FPDFText_GetFontSize(&requests.FPDFText_GetFontSize{TextPage: t, Index: k}); err == nil {
			c.Size = float32(s.FontSize)
		}
		if f, err := inst.FPDFText_GetFillColor(&requests.FPDFText_GetFillColor{TextPage: t, Index: k}); err == nil {
			c.Fill = rgba(f.R, f.G, f.B, f.A)
		}
		if f, err := inst.FPDFText_GetStrokeColor(&requests.FPDFText_GetStrokeColor{TextPage: t, Index: k}); err == nil {
			c.Stroke = rgba(f.R, f.G, f.B, f.A)
		}
		if o, err := inst.FPDFText_GetTextObject(&requests.FPDFText_GetTextObject{TextPage: t, Index: k}); err == nil {
			if b, err := inst.FPDFPageObj_GetBounds(&requests.FPDFPageObj_GetBounds{PageObject: o.TextObject}); err == nil {
				c.Object = pick(r.byBox[[4]float32{b.Left, b.Bottom, b.Right, b.Top}], last)
			}
			if marked {
				if m, err := inst.FPDFPageObj_GetMarkedContentID(&requests.FPDFPageObj_GetMarkedContentID{PageObject: o.TextObject}); err == nil {
					c.MCID = m.MarkedContentID
				}
			}
			if c.Object >= 0 {
				last = c.Object
				c.Mode = pr.Objects[c.Object].Mode
			} else if m, err := inst.FPDFTextObj_GetTextRenderMode(&requests.FPDFTextObj_GetTextRenderMode{PageObject: o.TextObject}); err == nil {
				c.Mode = int(m.TextRenderMode)
			}
		}
		pr.Chars = append(pr.Chars, c)
	}
	return nil
}

// pick is the text object a character is in, of those with its object's
// bounds: the one the last character was in, else the first after it, else
// the first. Text is mostly read in the order it is drawn.
func pick(objs []int, last int) int {
	if len(objs) == 0 {
		return -1
	}
	for _, o := range objs {
		if o >= last {
			return o
		}
	}
	return objs[0]
}

// outlines reads the clips of the objects text is drawn by, near or under,
// and the shapes of filled paths that lie on text: what visibility needs and
// no more, since every point is a call into the engine.
func (r *reader) outlines(pg requests.Page) {
	pr := r.pr
	grid := newGrid(pr.Chars)
	need := make([]bool, len(pr.Objects))
	for i, o := range pr.Objects {
		switch o.Kind {
		case TextObject:
			need[i] = true
		case PathObject, ImageObject, ShadingObject:
			need[i] = grid.hits(o.PageBox)
		}
	}
	// A form's clip is its contents' clip too.
	for i := len(pr.Objects) - 1; i >= 0; i-- {
		if p := pr.Objects[i].Parent; need[i] && p >= 0 {
			need[p] = true
		}
	}
	firstText, rendered := -1, 0
	for i, o := range pr.Objects {
		if o.Kind == TextObject {
			firstText = i
			break
		}
	}
	for i := range pr.Objects {
		if !need[i] {
			continue
		}
		o := &pr.Objects[i]
		o.Clip = r.clip(i)
		if p := o.Parent; p >= 0 {
			o.Clip = append(append([]Outline(nil), pr.Objects[p].Clip...), o.Clip...)
		}
		if o.Kind == PathObject && o.Filled {
			o.Shape = r.shape(i)
		}
		if o.Kind == ImageObject && !o.Transparent && rendered < maxRendered && i > firstText && firstText >= 0 {
			if r.imageSkewed(i) {
				o.Skewed = true
			} else if m := r.opaque(pg, i); m != nil {
				o.Opaque = m
				rendered++
			}
		}
	}
}

// Bounds on the images Read draws to find where they are opaque: how many
// on a page, and how large each may be, in pixels at one a point.
const (
	maxRendered    = 8
	maxImagePixels = 4 << 20
	maskCells      = 128
)

func (r *reader) imageSkewed(i int) bool {
	m, err := r.d.e.inst.FPDFPageObj_GetMatrix(&requests.FPDFPageObj_GetMatrix{PageObject: r.refs[i]})
	return err != nil || (matrix{float64(m.Matrix.A), float64(m.Matrix.B), float64(m.Matrix.C), float64(m.Matrix.D), float64(m.Matrix.E), float64(m.Matrix.F)}).then(r.place[i]).skewed()
}

// opaque draws image i as the page shows it, its mask applied, and finds
// where it is fully opaque.
func (r *reader) opaque(pg requests.Page, i int) *Mask {
	inst := r.d.e.inst
	b := r.pr.Objects[i].PageBox
	if w, h := float64(b[2]-b[0]), float64(b[3]-b[1]); !(w > 0 && h > 0) || w*h > maxImagePixels {
		return nil
	}
	bm, err := inst.FPDFImageObj_GetRenderedBitmap(&requests.FPDFImageObj_GetRenderedBitmap{Document: r.d.ref, Page: pg, ImageObject: r.refs[i]})
	if err != nil {
		return nil
	}
	defer inst.FPDFBitmap_Destroy(&requests.FPDFBitmap_Destroy{Bitmap: bm.Bitmap})
	w, err1 := inst.FPDFBitmap_GetWidth(&requests.FPDFBitmap_GetWidth{Bitmap: bm.Bitmap})
	h, err2 := inst.FPDFBitmap_GetHeight(&requests.FPDFBitmap_GetHeight{Bitmap: bm.Bitmap})
	st, err3 := inst.FPDFBitmap_GetStride(&requests.FPDFBitmap_GetStride{Bitmap: bm.Bitmap})
	f, err4 := inst.FPDFBitmap_GetFormat(&requests.FPDFBitmap_GetFormat{Bitmap: bm.Bitmap})
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || w.Width <= 0 || h.Height <= 0 || w.Width*h.Height > maxImagePixels {
		return nil
	}
	m := &Mask{W: min(w.Width, maskCells), H: min(h.Height, maskCells)}
	m.Opaque = make([]bool, m.W*m.H)
	switch f.Format {
	case enums.FPDF_BITMAP_FORMAT_BGR, enums.FPDF_BITMAP_FORMAT_BGRX, enums.FPDF_BITMAP_FORMAT_GRAY:
		for k := range m.Opaque {
			m.Opaque[k] = true
		}
		return m
	case enums.FPDF_BITMAP_FORMAT_BGRA:
	default:
		return nil
	}
	buf, err := inst.FPDFBitmap_GetBuffer(&requests.FPDFBitmap_GetBuffer{Bitmap: bm.Bitmap})
	if err != nil || len(buf.Buffer) < st.Stride*h.Height {
		return nil
	}
	for k := range m.Opaque {
		m.Opaque[k] = true
	}
	for y := 0; y < h.Height; y++ {
		row := buf.Buffer[y*st.Stride:]
		cy := y * m.H / h.Height
		for x := 0; x < w.Width; x++ {
			if row[x*4+3] != 255 {
				m.Opaque[cy*m.W+x*m.W/w.Width] = false
			}
		}
	}
	return m
}

// clip is the object's own clip paths, on the page.
func (r *reader) clip(i int) []Outline {
	inst := r.d.e.inst
	c, err := inst.FPDFPageObj_GetClipPath(&requests.FPDFPageObj_GetClipPath{PageObject: r.refs[i]})
	if err != nil {
		return nil
	}
	n, err := inst.FPDFClipPath_CountPaths(&requests.FPDFClipPath_CountPaths{ClipPath: c.ClipPath})
	if err != nil {
		return nil
	}
	var out []Outline
	for p := 0; p < min(n.Count, 16); p++ {
		s, err := inst.FPDFClipPath_CountPathSegments(&requests.FPDFClipPath_CountPathSegments{ClipPath: c.ClipPath, PathIndex: p})
		if err != nil {
			continue
		}
		ol, ok := r.outline(s.Count, r.place[i], func(k int) (references.FPDF_PATHSEGMENT, error) {
			seg, err := inst.FPDFClipPath_GetPathSegment(&requests.FPDFClipPath_GetPathSegment{ClipPath: c.ClipPath, PathIndex: p, SegmentIndex: k})
			if err != nil {
				return "", err
			}
			return seg.PathSegment, nil
		})
		if !ok {
			// A clip too large to read is taken as its box... which isn't
			// known either, so as no clip at all: it hides nothing for sure.
			continue
		}
		out = append(out, ol)
	}
	return out
}

// shape is a filled path's outline on the page, or nil if it is too large.
func (r *reader) shape(i int) *Outline {
	inst := r.d.e.inst
	ref := r.refs[i]
	n, err := inst.FPDFPath_CountSegments(&requests.FPDFPath_CountSegments{PageObject: ref})
	if err != nil {
		return nil
	}
	place := r.place[i]
	if m, err := inst.FPDFPageObj_GetMatrix(&requests.FPDFPageObj_GetMatrix{PageObject: ref}); err == nil {
		place = matrix{float64(m.Matrix.A), float64(m.Matrix.B), float64(m.Matrix.C), float64(m.Matrix.D), float64(m.Matrix.E), float64(m.Matrix.F)}.then(place)
	}
	ol, ok := r.outline(n.Count, place, func(k int) (references.FPDF_PATHSEGMENT, error) {
		seg, err := inst.FPDFPath_GetPathSegment(&requests.FPDFPath_GetPathSegment{PageObject: ref, Index: k})
		if err != nil {
			return "", err
		}
		return seg.PathSegment, nil
	})
	if !ok {
		return nil
	}
	return &ol
}

// outline reads n segments as closed polygons on the page. It fails past
// the bounds on points, or on a segment it can't read.
func (r *reader) outline(n int, place matrix, seg func(int) (references.FPDF_PATHSEGMENT, error)) (Outline, bool) {
	inst := r.d.e.inst
	var ol Outline
	if n <= 0 || n > MaxPathPoints || r.points+n > MaxPagePoints {
		return ol, false
	}
	r.points += n
	var cur []Point
	flush := func() {
		if len(cur) >= 3 {
			ol.Polygons = append(ol.Polygons, cur)
		}
		cur = nil
	}
	for k := 0; k < n; k++ {
		s, err := seg(k)
		if err != nil {
			return ol, false
		}
		pt, err := inst.FPDFPathSegment_GetPoint(&requests.FPDFPathSegment_GetPoint{PathSegment: s})
		if err != nil {
			return ol, false
		}
		ty, err := inst.FPDFPathSegment_GetType(&requests.FPDFPathSegment_GetType{PathSegment: s})
		if err != nil || ty.Type == enums.FPDF_SEGMENT_UNKNOWN {
			return ol, false
		}
		x, y := place.apply(float64(pt.X), float64(pt.Y))
		if ty.Type == enums.FPDF_SEGMENT_MOVETO {
			flush()
		}
		if ty.Type == enums.FPDF_SEGMENT_BEZIERTO {
			ol.Curved = true
		}
		cur = append(cur, Point{float32(x), float32(y)})
	}
	flush()
	return ol, true
}

// annots lists the page's annotations, past form fields, which Active
// reads.
func (d *Document) annots(pg requests.Page, pr *PageRead) {
	inst := d.e.inst
	c, err := inst.FPDFPage_GetAnnotCount(&requests.FPDFPage_GetAnnotCount{Page: pg})
	if err != nil {
		return
	}
	for k := 0; k < c.Count; k++ {
		if len(pr.Annots) == MaxAnnots {
			pr.CutAnnots = c.Count - k
			return
		}
		an, err := inst.FPDFPage_GetAnnot(&requests.FPDFPage_GetAnnot{Page: pg, Index: k})
		if err != nil {
			continue
		}
		a := Annot{Subtype: "Unknown"}
		if s, err := inst.FPDFAnnot_GetSubtype(&requests.FPDFAnnot_GetSubtype{Annotation: an.Annotation}); err == nil {
			if name, ok := annotNames[s.Subtype]; ok {
				a.Subtype = name
			}
		}
		if a.Subtype == "Widget" || a.Subtype == "XFAWidget" || a.Subtype == "Popup" {
			inst.FPDFPage_CloseAnnot(&requests.FPDFPage_CloseAnnot{Annotation: an.Annotation})
			continue
		}
		if f, err := inst.FPDFAnnot_GetFlags(&requests.FPDFAnnot_GetFlags{Annotation: an.Annotation}); err == nil {
			a.Flags = int(f.Flags)
		}
		if r, err := inst.FPDFAnnot_GetRect(&requests.FPDFAnnot_GetRect{Annotation: an.Annotation}); err == nil {
			a.Rect = norm([4]float32{r.Rect.Left, r.Rect.Bottom, r.Rect.Right, r.Rect.Top})
		}
		if v, err := inst.FPDFAnnot_GetStringValue(&requests.FPDFAnnot_GetStringValue{Annotation: an.Annotation, Key: "Contents"}); err == nil {
			a.Contents = v.Value
		}
		pr.Annots = append(pr.Annots, a)
		inst.FPDFPage_CloseAnnot(&requests.FPDFPage_CloseAnnot{Annotation: an.Annotation})
	}
}

var annotNames = map[enums.FPDF_ANNOTATION_SUBTYPE]string{
	enums.FPDF_ANNOT_SUBTYPE_TEXT: "Text", enums.FPDF_ANNOT_SUBTYPE_LINK: "Link", enums.FPDF_ANNOT_SUBTYPE_FREETEXT: "FreeText",
	enums.FPDF_ANNOT_SUBTYPE_LINE: "Line", enums.FPDF_ANNOT_SUBTYPE_SQUARE: "Square", enums.FPDF_ANNOT_SUBTYPE_CIRCLE: "Circle",
	enums.FPDF_ANNOT_SUBTYPE_POLYGON: "Polygon", enums.FPDF_ANNOT_SUBTYPE_POLYLINE: "PolyLine", enums.FPDF_ANNOT_SUBTYPE_HIGHLIGHT: "Highlight",
	enums.FPDF_ANNOT_SUBTYPE_UNDERLINE: "Underline", enums.FPDF_ANNOT_SUBTYPE_SQUIGGLY: "Squiggly", enums.FPDF_ANNOT_SUBTYPE_STRIKEOUT: "StrikeOut",
	enums.FPDF_ANNOT_SUBTYPE_STAMP: "Stamp", enums.FPDF_ANNOT_SUBTYPE_CARET: "Caret", enums.FPDF_ANNOT_SUBTYPE_INK: "Ink",
	enums.FPDF_ANNOT_SUBTYPE_POPUP: "Popup", enums.FPDF_ANNOT_SUBTYPE_FILEATTACHMENT: "FileAttachment", enums.FPDF_ANNOT_SUBTYPE_SOUND: "Sound",
	enums.FPDF_ANNOT_SUBTYPE_MOVIE: "Movie", enums.FPDF_ANNOT_SUBTYPE_WIDGET: "Widget", enums.FPDF_ANNOT_SUBTYPE_SCREEN: "Screen",
	enums.FPDF_ANNOT_SUBTYPE_PRINTERMARK: "PrinterMark", enums.FPDF_ANNOT_SUBTYPE_TRAPNET: "TrapNet", enums.FPDF_ANNOT_SUBTYPE_WATERMARK: "Watermark",
	enums.FPDF_ANNOT_SUBTYPE_THREED: "3D", enums.FPDF_ANNOT_SUBTYPE_RICHMEDIA: "RichMedia", enums.FPDF_ANNOT_SUBTYPE_XFAWIDGET: "XFAWidget",
	enums.FPDF_ANNOT_SUBTYPE_REDACT: "Redact",
}

// grid finds whether a box overlaps any character, in cells of 32 points.
type grid map[[2]int]bool

const cell = 32

func newGrid(chars []Char) grid {
	g := grid{}
	for _, c := range chars {
		if c.Generated {
			continue
		}
		b := c.Loose
		if b == ([4]float32{}) {
			b = c.Box
		}
		for x := int(math.Floor(float64(b[0]) / cell)); x <= int(math.Floor(float64(b[2])/cell)) && x-int(math.Floor(float64(b[0])/cell)) < 64; x++ {
			for y := int(math.Floor(float64(b[1]) / cell)); y <= int(math.Floor(float64(b[3])/cell)) && y-int(math.Floor(float64(b[1])/cell)) < 64; y++ {
				g[[2]int{x, y}] = true
			}
		}
	}
	return g
}

func (g grid) hits(b [4]float32) bool {
	if len(g) == 0 || math.IsNaN(float64(b[0])) {
		return false
	}
	x0, x1 := int(math.Floor(float64(b[0])/cell)), int(math.Floor(float64(b[2])/cell))
	y0, y1 := int(math.Floor(float64(b[1])/cell)), int(math.Floor(float64(b[3])/cell))
	if (x1-x0+1)*(y1-y0+1) > len(g) {
		for k := range g {
			if k[0] >= x0 && k[0] <= x1 && k[1] >= y0 && k[1] <= y1 {
				return true
			}
		}
		return false
	}
	for x := x0; x <= x1; x++ {
		for y := y0; y <= y1; y++ {
			if g[[2]int{x, y}] {
				return true
			}
		}
	}
	return false
}

// tags reads the page's structure tree, in the tree's order. A page with no
// tree has no tags; a tree the engine can't read is left out, not an error,
// since the page's text doesn't depend on it.
func (d *Document) tags(pg requests.Page, pr *PageRead) {
	inst := d.e.inst
	st, err := inst.FPDF_StructTree_GetForPage(&requests.FPDF_StructTree_GetForPage{Page: pg})
	if err != nil {
		return
	}
	defer inst.FPDF_StructTree_Close(&requests.FPDF_StructTree_Close{StructTree: st.StructTree})
	var walk func(el references.FPDF_STRUCTELEMENT, parent, depth int)
	walk = func(el references.FPDF_STRUCTELEMENT, parent, depth int) {
		if len(pr.Tags) >= MaxTags || depth > maxTagDepth {
			pr.CutTags = true
			return
		}
		me := len(pr.Tags)
		g := Tag{Parent: parent, MCID: -1}
		if t, err := inst.FPDF_StructElement_GetType(&requests.FPDF_StructElement_GetType{StructElement: el}); err == nil {
			g.Role = clipTo(t.Type, 64)
		}
		pr.Tags = append(pr.Tags, g)
		n, err := inst.FPDF_StructElement_CountChildren(&requests.FPDF_StructElement_CountChildren{StructElement: el})
		if err != nil {
			return
		}
		for k := 0; k < n.Count; k++ {
			if c, err := inst.FPDF_StructElement_GetChildAtIndex(&requests.FPDF_StructElement_GetChildAtIndex{StructElement: el, Index: k}); err == nil {
				walk(c.StructElement, me, depth+1)
				continue
			}
			m, err := inst.FPDF_StructElement_GetChildMarkedContentID(&requests.FPDF_StructElement_GetChildMarkedContentID{StructElement: el, Index: k})
			if err != nil || m.ChildMarkedContentID < 0 {
				continue
			}
			if len(pr.Tags) >= MaxTags {
				pr.CutTags = true
				return
			}
			pr.Tags = append(pr.Tags, Tag{Parent: me, MCID: m.ChildMarkedContentID})
		}
	}
	n, err := inst.FPDF_StructTree_CountChildren(&requests.FPDF_StructTree_CountChildren{StructTree: st.StructTree})
	if err != nil {
		return
	}
	for k := 0; k < n.Count; k++ {
		if c, err := inst.FPDF_StructTree_GetChildAtIndex(&requests.FPDF_StructTree_GetChildAtIndex{StructTree: st.StructTree, Index: k}); err == nil {
			walk(c.StructElement, -1, 0)
		}
	}
}
