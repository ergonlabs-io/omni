package docs

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
)

// maxDOMPart is the largest part the view holds as a tree. The parts that grow
// with a document (Word's body, a sheet) are read as a stream instead.
const maxDOMPart = 32 << 20

var errViewPart = errorf(Limit, "A part of this document is too large for omni to show as a view.")

// partReader reads the parts of a package the worker has already checked: its
// bounds held, no DTD anywhere, so each part reads as what it says it is.
type partReader struct {
	z     *zip.Reader
	files map[string]*zip.File
	rels  map[string][]relation
}

type relation struct {
	ID, Type, Target string
	External         bool
}

func newPartReader(data []byte) (*partReader, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errNotZip
	}
	p := &partReader{z: z, files: map[string]*zip.File{}, rels: map[string][]relation{}}
	for _, f := range z.File {
		p.files[strings.ToLower(f.Name)] = f
	}
	return p, nil
}

func (p *partReader) has(name string) bool {
	_, ok := p.files[strings.ToLower(name)]
	return ok
}

// read is a part's bytes, up to max; a part that is missing reads as nil.
func (p *partReader) read(name string, max int64) ([]byte, error) {
	f, ok := p.files[strings.ToLower(name)]
	if !ok {
		return nil, nil
	}
	if f.UncompressedSize64 > uint64(max) {
		return nil, errViewPart
	}
	r, err := f.Open()
	if err != nil {
		return nil, errCorrupt
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, errCorrupt
	}
	if int64(len(b)) > max {
		return nil, errViewPart
	}
	return b, nil
}

// dom is a part as a tree; a missing part is nil.
func (p *partReader) dom(name string) (*node, error) {
	b, err := p.read(name, maxDOMPart)
	if err != nil || b == nil {
		return nil, err
	}
	return parseDOM(b)
}

// relsOf is a part's relationships, with internal targets resolved to part
// names.
func (p *partReader) relsOf(part string) []relation {
	if r, ok := p.rels[part]; ok {
		return r
	}
	dir, base := path.Split(part)
	n, _ := p.dom(dir + "_rels/" + base + ".rels")
	var out []relation
	if n != nil {
		for _, r := range n.kids {
			if r.name != "Relationship" {
				continue
			}
			rel := relation{ID: r.attr("Id"), Type: path.Base(r.attr("Type")), Target: r.attr("Target")}
			if strings.EqualFold(r.attr("TargetMode"), "External") {
				rel.External = true
			} else {
				rel.Target = resolve(dir, rel.Target)
			}
			out = append(out, rel)
		}
	}
	p.rels[part] = out
	return out
}

func (p *partReader) rel(part, id string) (relation, bool) {
	for _, r := range p.relsOf(part) {
		if r.ID == id {
			return r, true
		}
	}
	return relation{}, false
}

func (p *partReader) relOfType(part, typ string) []relation {
	var out []relation
	for _, r := range p.relsOf(part) {
		if !r.External && strings.EqualFold(r.Type, typ) {
			out = append(out, r)
		}
	}
	return out
}

func resolve(dir, target string) string {
	if strings.HasPrefix(target, "/") {
		return strings.TrimPrefix(path.Clean(target), "/")
	}
	return strings.TrimPrefix(path.Clean("/"+dir+target), "/")
}

// node is an element of a small part. Text is the element's own character
// data, which matters only for leaves such as w:t and a:t.
type node struct {
	name  string
	attrs []xml.Attr
	kids  []*node
	text  string
	// chose is set on mc:AlternateContent once a choice is kept.
	chose bool
}

// parseDOM reads a part into a tree. Of markup-compatibility choices it keeps
// the first and drops the fallback, which repeats the same content for older
// readers.
func parseDOM(b []byte) (*node, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = true
	root := &node{}
	stack := []*node{root}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errorf(Unreadable, "A part of this document isn't valid XML.")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "Fallback" || (t.Name.Local == "Choice" && len(stack) > 0 && stack[len(stack)-1].chose) {
				if err := d.Skip(); err != nil {
					return nil, errorf(Unreadable, "A part of this document isn't valid XML.")
				}
				continue
			}
			n := &node{name: t.Name.Local, attrs: t.Attr}
			top := stack[len(stack)-1]
			if t.Name.Local == "Choice" {
				top.chose = true
			}
			top.kids = append(top.kids, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			top := stack[len(stack)-1]
			if len(top.text) < maxDOMPart {
				top.text += string(t)
			}
		}
	}
	if len(root.kids) == 0 {
		return nil, errorf(Unreadable, "A part of this document is empty.")
	}
	return root.kids[0], nil
}

func (n *node) attr(local string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.attrs {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// rid is the element's r:id, the relationship it points through.
func (n *node) rid() string {
	if n == nil {
		return ""
	}
	for _, a := range n.attrs {
		if a.Name.Local == "id" && strings.HasSuffix(a.Name.Space, "/relationships") {
			return a.Value
		}
	}
	return ""
}

func (n *node) child(local string) *node {
	if n == nil {
		return nil
	}
	for _, k := range n.kids {
		if k.name == local {
			return k
		}
	}
	return nil
}

// path follows children by name.
func (n *node) path(names ...string) *node {
	for _, s := range names {
		n = n.child(s)
	}
	return n
}

func (n *node) children(local string) []*node {
	if n == nil {
		return nil
	}
	var out []*node
	for _, k := range n.kids {
		if k.name == local {
			out = append(out, k)
		}
	}
	return out
}

// walk visits n and everything under it, depth first, until f says stop
// descending.
func (n *node) walk(f func(*node) bool) {
	if n == nil || !f(n) {
		return
	}
	for _, k := range n.kids {
		k.walk(f)
	}
}

// on is an OOXML boolean attribute's truth: absent is false, and "0", "false"
// and "off" are false.
func on(v string) bool {
	switch strings.ToLower(v) {
	case "", "0", "false", "off":
		return false
	}
	return true
}

// toggle is a Word on/off property: present with no value is on.
func toggle(n *node) (set, value bool) {
	if n == nil {
		return false, false
	}
	v := n.attr("val")
	return true, v == "" || on(v)
}

// rgb is a colour.
type rgb struct {
	r, g, b uint8
	ok      bool
}

var white = rgb{255, 255, 255, true}

// parseHex reads RRGGBB or AARRGGBB, as OOXML writes colours.
func parseHex(s string) rgb {
	if len(s) == 8 {
		s = s[2:]
	}
	if len(s) != 6 {
		return rgb{}
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return rgb{}
	}
	return rgb{uint8(v >> 16), uint8(v >> 8), uint8(v), true}
}

func (c rgb) luminance() float64 {
	ch := func(v uint8) float64 {
		x := float64(v) / 255
		if x <= 0.03928 {
			return x / 12.92
		}
		return math.Pow((x+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.r) + 0.7152*ch(c.g) + 0.0722*ch(c.b)
}

// contrast is the WCAG contrast ratio of two colours, from 1 (the same) to 21.
func contrast(a, b rgb) float64 {
	la, lb := a.luminance(), b.luminance()
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// minContrast is the least contrast text can have with what is behind it and
// still be read. Below it the text is labelled as hidden. White on white is 1;
// #EEEEEE on white is 1.16; #CCCCCC on white, light but legible, is 1.6.
const minContrast = 1.5

// colourLabel is the label for text of colour fg on bg, or "" if a person can
// read it. A colour that couldn't be worked out is never labelled.
func colourLabel(fg, bg rgb) string {
	if !fg.ok {
		return ""
	}
	if !bg.ok {
		bg = white
	}
	if contrast(fg, bg) >= minContrast {
		return ""
	}
	if bg.luminance() > 0.8 {
		return LabelWhite
	}
	return LabelBackground
}

// theme is a document theme's colour scheme, by name: dk1, lt1, dk2, lt2,
// accent1 to accent6, hlink, folHlink.
type theme map[string]rgb

func readTheme(n *node) theme {
	t := theme{}
	s := n.path("themeElements", "clrScheme")
	if s == nil {
		return t
	}
	for _, k := range s.kids {
		if c := k.child("srgbClr"); c != nil {
			t[k.name] = parseHex(c.attr("val"))
		} else if c := k.child("sysClr"); c != nil {
			t[k.name] = parseHex(c.attr("lastClr"))
		}
	}
	return t
}

// fill is the colour a DrawingML fill or colour choice names, with clrMap
// mapping scheme names such as bg1 and tx1 to the theme's.
func drawingColour(n *node, t theme, clrMap map[string]string) rgb {
	if n == nil {
		return rgb{}
	}
	if c := n.child("srgbClr"); c != nil {
		return parseHex(c.attr("val"))
	}
	if c := n.child("sysClr"); c != nil {
		return parseHex(c.attr("lastClr"))
	}
	if c := n.child("prstClr"); c != nil {
		switch c.attr("val") {
		case "white":
			return white
		case "black":
			return rgb{0, 0, 0, true}
		}
		return rgb{}
	}
	if c := n.child("schemeClr"); c != nil {
		name := c.attr("val")
		if m, ok := clrMap[name]; ok {
			name = m
		} else if d, ok := defaultClrMap[name]; ok {
			name = d
		}
		return t[name]
	}
	return rgb{}
}

var defaultClrMap = map[string]string{"bg1": "lt1", "tx1": "dk1", "bg2": "lt2", "tx2": "dk2"}

// subtree reads the element start opened, and everything in it, as a tree.
func subtree(d *xml.Decoder, start xml.StartElement) (*node, error) {
	root := &node{name: start.Name.Local, attrs: start.Attr}
	stack := []*node{root}
	for len(stack) > 0 {
		tok, err := d.Token()
		if err != nil {
			return nil, errorf(Unreadable, "A part of this document isn't valid XML.")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			n := &node{name: t.Name.Local, attrs: t.Attr}
			top := stack[len(stack)-1]
			top.kids = append(top.kids, n)
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top := stack[len(stack)-1]
			top.text += string(t)
		}
	}
	return root, nil
}
