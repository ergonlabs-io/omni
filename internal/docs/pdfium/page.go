package pdfium

import (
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

// Char is one character of a page's text layer, in PDFium's order. It is
// what omni's own rules read to judge the text: what it is, where it is, and
// whether its font said what it is.
type Char struct {
	Unicode rune
	// Box is the glyph's box on the page, in points from the bottom left:
	// left, bottom, right, top.
	Box [4]float32
	// Size is the font size in points.
	Size float32
	// Fill is the fill colour, as red, green, blue and alpha.
	Fill [4]uint8
	// Generated is a space or line break PDFium put in between words and
	// lines. The page draws nothing for it, so it has no box.
	Generated bool
	// Unmapped is a character whose font gives no Unicode for it, so Unicode
	// is PDFium's guess, often the font's own code.
	Unmapped bool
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

// Object is one page object, in painting order: what is listed later is
// drawn over what is listed earlier.
type Object struct {
	Kind ObjectKind
	// Box is its bounds, in points from the bottom left: left, bottom, right,
	// top. For an object inside a form, it is in the form's space.
	Box [4]float32
	// Mode is a text object's render mode: 3 draws nothing, 7 only clips.
	Mode int
	// Depth is how many forms it is inside; 0 is the page itself.
	Depth int
}

// PageRead is one page as Read finds it.
type PageRead struct {
	// Width and Height are the page's size in points.
	Width, Height float64
	Chars         []Char
	// CutChars is how many characters past MaxChars were left out.
	CutChars int
	Objects  []Object
	// CutObjects is set when the page has more than MaxObjects objects, or
	// forms nested deeper than Read looks.
	CutObjects bool
}

// Read reads page i, from 0: its characters and its objects.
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
		if err := d.objects(pg, &pr); err != nil {
			return err
		}
		return d.chars(pg, &pr)
	})
	return pr, err
}

func (d *Document) chars(pg requests.Page, pr *PageRead) error {
	inst := d.e.inst
	tp, err := inst.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: pg})
	if err != nil {
		return err
	}
	defer inst.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: tp.TextPage})
	n, err := inst.FPDFText_CountChars(&requests.FPDFText_CountChars{TextPage: tp.TextPage})
	if err != nil || n.Count <= 0 {
		return err
	}
	count := min(n.Count, MaxChars)
	pr.CutChars = n.Count - count
	pr.Chars = make([]Char, 0, count)
	t := tp.TextPage
	for k := range count {
		u, err := inst.FPDFText_GetUnicode(&requests.FPDFText_GetUnicode{TextPage: t, Index: k})
		if err != nil {
			return err
		}
		c := Char{Unicode: rune(u.Unicode)}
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
		if s, err := inst.FPDFText_GetFontSize(&requests.FPDFText_GetFontSize{TextPage: t, Index: k}); err == nil {
			c.Size = float32(s.FontSize)
		}
		if f, err := inst.FPDFText_GetFillColor(&requests.FPDFText_GetFillColor{TextPage: t, Index: k}); err == nil {
			c.Fill = [4]uint8{uint8(f.R), uint8(f.G), uint8(f.B), uint8(f.A)}
		}
		pr.Chars = append(pr.Chars, c)
	}
	return nil
}

// objects lists the page's objects in painting order, looking into forms.
func (d *Document) objects(pg requests.Page, pr *PageRead) error {
	inst := d.e.inst
	n, err := inst.FPDFPage_CountObjects(&requests.FPDFPage_CountObjects{Page: pg})
	if err != nil {
		return nil
	}
	var walk func(get func(int) (references.FPDF_PAGEOBJECT, error), count, depth int)
	walk = func(get func(int) (references.FPDF_PAGEOBJECT, error), count, depth int) {
		for k := 0; k < count; k++ {
			if len(pr.Objects) >= MaxObjects {
				pr.CutObjects = true
				return
			}
			ref, err := get(k)
			if err != nil {
				continue
			}
			o := Object{Depth: depth}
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
			if o.Kind == TextObject {
				if m, err := inst.FPDFTextObj_GetTextRenderMode(&requests.FPDFTextObj_GetTextRenderMode{PageObject: ref}); err == nil {
					o.Mode = int(m.TextRenderMode)
				}
			}
			pr.Objects = append(pr.Objects, o)
			if o.Kind != FormObject {
				continue
			}
			if depth+1 > maxFormDepth {
				pr.CutObjects = true
				continue
			}
			c, err := inst.FPDFFormObj_CountObjects(&requests.FPDFFormObj_CountObjects{PageObject: ref})
			if err != nil {
				continue
			}
			walk(func(i int) (references.FPDF_PAGEOBJECT, error) {
				r, err := inst.FPDFFormObj_GetObject(&requests.FPDFFormObj_GetObject{PageObject: ref, Index: uint64(i)})
				if err != nil {
					return "", err
				}
				return r.PageObject, nil
			}, c.Count, depth+1)
		}
	}
	walk(func(i int) (references.FPDF_PAGEOBJECT, error) {
		r, err := inst.FPDFPage_GetObject(&requests.FPDFPage_GetObject{Page: pg, Index: i})
		if err != nil {
			return "", err
		}
		return r.PageObject, nil
	}, n.Count, 0)
	return nil
}
