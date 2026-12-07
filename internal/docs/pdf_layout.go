package docs

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// A PDF page's layout is worked out here, in omni's own code, from the
// engine's positioned characters: words and lines, then blocks, columns,
// tables, lists and the page's furniture (running headers, footers and page
// numbers), put in the order a person reads them. Cheapest first:
//
//   - A tagged page's structure tree, when its order agrees with what the
//     page's geometry says. A tree that disagrees is ignored, since a file
//     can say anything about itself.
//   - Geometry: an XY-cut of the page's text fragments into blocks, cutting
//     at column gutters first (a gap down a region with prose on both
//     sides) and then at the widest gaps between rows.
//   - Tables, from ruling lines and from text that lines up in columns.
//
// Nothing is dropped: every character the page has is in the text once,
// drawn or not, except a hyphen PDFium marks as breaking a word at the end
// of a line, which goes when the line is joined to the next. The spaces and
// line breaks between are layout's own. Furniture is kept out of
// the running text and comes after it, labelled.

// Layout thresholds, in multiples of the font size unless named otherwise.
const (
	// splitGap is the gap within a line that splits it into fragments, so
	// that a gutter or a table's cell gap can be seen.
	splitGap = 0.8
	// gutterGap is the narrowest gap down a region that can be a gutter.
	gutterGap = 1.0
	// columnShare is the least share of a region's width each side of a
	// gutter must have, and proseRunes the median line length in runes a
	// side of several lines needs to read as a column of text.
	columnShare = 0.2
	proseRunes  = 12
	// proseWhole is the least share of a column's lines that are a single
	// fragment.
	proseWhole = 0.6
	// band is the share of the page's height at its top and bottom where
	// furniture is looked for.
	band = 0.12
	// minBodyLines is the fewest lines a page must have besides a group
	// for the group to be furniture by its look alone.
	minBodyLines = 3
	// maxFrags bounds the fragments a page's layout works on; a page with
	// more is read in the engine's order.
	maxFrags = 20_000
)

// region kinds of a page's text.
const (
	partBody     = ""
	partHeader   = "header"
	partFooter   = "footer"
	partPageNum  = "page number"
	partTable    = "table"
	partArtifact = "artifact"
)

// pdfPart is a stretch of a page's text, by rune offsets into it, and what it
// is. The body comes first; furniture follows it.
type pdfPart struct {
	Start, End int
	Kind       string
	// Rows and Cols are a table's size.
	Rows, Cols int
}

type lbox struct{ x0, y0, x1, y1 float64 }

func (b lbox) w() float64 { return b.x1 - b.x0 }

func (b *lbox) add(o lbox) {
	b.x0, b.y0, b.x1, b.y1 = min(b.x0, o.x0), min(b.y0, o.y0), max(b.x1, o.x1), max(b.y1, o.y1)
}

// frag is a run of a line's characters with no wide gap in it: a word or
// more. Its box spans its glyphs across, and its line's height up and down,
// from its baseline and font size.
type frag struct {
	chars []int
	box   lbox
	base  float64
	size  float64
	mcid  int
	runes int
}

// pageLayout is the result: the text in reading order, the index of the
// character each rune came from (-1 for a space or separator layout put
// in), and the parts.
type pageLayout struct {
	text  string
	at    []int
	parts []pdfPart
	// margins are the page's candidate furniture lines, for other pages to
	// compare theirs with.
	margins []marginLine
	// marked says whether the page's text is tied to a structure tree, and
	// tree whether the tree gave the order.
	marked, tree bool
}

// marginLine is a line at the top or bottom of a page, by its text with the
// digits made alike, so a running header matches across pages.
type marginLine struct {
	key string
	top bool
}

type layoutInput struct {
	chars         []pdfium.Char
	objects       []pdfium.Object
	tags          []pdfium.Tag
	width, height float64
	// seen tells whether another page of the document has a margin line.
	seen func(marginLine) bool
}

// layoutPage lays a page out. It never fails: a page it can't make sense of
// is read in the engine's order.
func layoutPage(in layoutInput) pageLayout {
	tagged := false
	for _, t := range in.tags {
		if t.MCID >= 0 {
			tagged = true
			break
		}
	}
	in.chars = sized(in.chars)
	frags := fragments(in.chars, tagged)
	if len(frags) == 0 || len(frags) > maxFrags {
		text, at := pdfText(in.chars)
		return pageLayout{text: text, at: at}
	}
	l := &layout{in: in, frags: frags}
	l.size = medianSize(frags, nil)
	res := l.run(tagged)
	res.marked = tagged
	return res
}

type layout struct {
	in    layoutInput
	frags []frag
	size  float64
	// tables found on the page, and the fragment each table took (-1 none).
	tables []table
	inTab  []int
	kind   []string // furniture kind per fragment
	out    builder
}

// sized is the characters with a font size layout can measure by. A file
// that sets its text at 1 point and scales it up with the text matrix has
// PDFium report a size of 1 for every glyph; where a line's glyphs are far
// taller than its size says, the size is worked out from them instead. The characters
// are a copy; the page's own are left alone.
func sized(chars []pdfium.Char) []pdfium.Char {
	out := slices.Clone(chars)
	fix := func(from, to int) {
		var hs, sz []float64
		for _, c := range out[from:to] {
			if !c.Generated && (unicode.IsLetter(c.Unicode) || unicode.IsDigit(c.Unicode)) && c.Box[3] > c.Box[1] {
				hs = append(hs, float64(c.Box[3]-c.Box[1]))
				sz = append(sz, float64(c.Size))
			}
		}
		// A letter's or digit's box is about 0.55 of the size, by the median.
		h, size := median(hs), median(sz)
		if len(hs) == 0 || h < 1.5*size*0.55 {
			return
		}
		est := float32(h / 0.55)
		for k := from; k < to; k++ {
			if !out[k].Generated {
				out[k].Size = est
			}
		}
	}
	start := 0
	for k, c := range out {
		if c.Generated && (c.Unicode == '\r' || c.Unicode == '\n') {
			fix(start, k)
			start = k + 1
		}
	}
	fix(start, len(out))
	return out
}

// fragments splits the engine's characters into fragments: at its line
// breaks, at gaps wider than splitGap, where text jumps back or off its
// line, and on a tagged page where the marked content changes.
func fragments(chars []pdfium.Char, tagged bool) []frag {
	var out []frag
	var cur *frag
	last := -1
	var pending []int // generated spaces since the last real character
	flush := func() {
		if cur != nil && len(cur.chars) > 0 {
			finish(cur, chars)
			out = append(out, *cur)
		}
		cur, pending = nil, nil
	}
	for k, c := range chars {
		hasBox := c.Box[2] > c.Box[0] || c.Box[3] > c.Box[1]
		if c.Generated || !hasBox && (unicode.IsSpace(c.Unicode) || c.Unicode == 0) {
			switch {
			case c.Unicode == '\r' || c.Unicode == '\n':
				flush()
			case cur != nil && c.Unicode != 0:
				pending = append(pending, k)
			}
			continue
		}
		// A character drawn with no size still goes in the text, where it
		// is: hiding it is what visibility's labels are for, not layout's.
		if !hasBox && cur != nil {
			cur.chars = append(cur.chars, pending...)
			cur.chars = append(cur.chars, k)
			pending = nil
			continue
		}
		if cur != nil && last >= 0 {
			p := chars[last]
			sz := max(float64(c.Size), float64(p.Size), 1)
			gap := float64(c.Box[0] - p.Box[2])
			// Glyph boxes are tight (a full stop and a closing quote never
			// overlap), so only centres a font size apart are off the line.
			apart := math.Abs(float64(c.Box[1]+c.Box[3])-float64(p.Box[1]+p.Box[3]))/2 > sz
			if gap > splitGap*sz || gap < -1.5*sz || apart || tagged && c.MCID != cur.mcid {
				flush()
			}
		}
		if cur == nil {
			cur = &frag{mcid: c.MCID}
		} else {
			cur.chars = append(cur.chars, pending...)
		}
		pending = nil
		cur.chars = append(cur.chars, k)
		last = k
	}
	flush()
	return out
}

// finish works out a fragment's box, baseline and size from its glyphs.
func finish(f *frag, chars []pdfium.Char) {
	var bottoms, sizes []float64
	f.box = lbox{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, k := range f.chars {
		c := chars[k]
		if c.Generated {
			f.runes++
			continue
		}
		f.runes++
		if c.Box[2] <= c.Box[0] && c.Box[3] <= c.Box[1] && len(bottoms) > 0 {
			continue
		}
		f.box.x0, f.box.x1 = min(f.box.x0, float64(c.Box[0])), max(f.box.x1, float64(c.Box[2]))
		bottoms = append(bottoms, float64(c.Box[1]))
		if c.Size > 0 {
			sizes = append(sizes, float64(c.Size))
		} else {
			sizes = append(sizes, float64(c.Box[3]-c.Box[1]))
		}
	}
	f.base, f.size = median(bottoms), max(median(sizes), 1)
	f.box.y0, f.box.y1 = f.base-0.22*f.size, f.base+0.78*f.size
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}

// medianSize is the median font size of the fragments ids, or of all of
// them when ids is nil, weighted by their runes.
func medianSize(frags []frag, ids []int) float64 {
	var xs []float64
	add := func(f frag) {
		for range min(f.runes, 200) {
			xs = append(xs, f.size)
		}
	}
	if ids == nil {
		for _, f := range frags {
			add(f)
		}
	} else {
		for _, i := range ids {
			add(frags[i])
		}
	}
	return max(median(xs), 1)
}

func (l *layout) run(tagged bool) pageLayout {
	n := len(l.frags)
	l.inTab = make([]int, n)
	for i := range l.inTab {
		l.inTab[i] = -1
	}
	l.kind = make([]string, n)
	var res pageLayout
	res.margins = l.furniture(tagged)
	l.findTables()
	var blocks [][]int
	if tagged {
		blocks, res.tree = l.treeOrder()
	}
	if !res.tree {
		blocks = l.geometry()
	}
	for bi, b := range blocks {
		if bi > 0 {
			l.out.newline()
		}
		l.block(b)
	}
	body := l.out.runes
	res.parts = append(res.parts, pdfPart{Start: 0, End: body, Kind: partBody})
	for _, t := range l.tables {
		res.parts = append(res.parts, pdfPart{Start: t.start, End: t.end, Kind: partTable, Rows: t.rows, Cols: t.cols})
	}
	for _, k := range []string{partHeader, partFooter, partPageNum} {
		var ids []int
		for i := range l.frags {
			if l.kind[i] == k {
				ids = append(ids, i)
			}
		}
		if len(ids) == 0 {
			continue
		}
		l.out.newline()
		start := l.out.runes
		lines := l.lines(ids)
		for li, line := range lines {
			if li > 0 {
				l.out.sep(" / ")
			}
			l.line(line)
		}
		res.parts = append(res.parts, pdfPart{Start: start, End: l.out.runes, Kind: k})
	}
	res.text, res.at = l.out.b.String(), l.out.at
	sort.SliceStable(res.parts, func(i, j int) bool { return res.parts[i].Start < res.parts[j].Start })
	return res
}

// builder is text with the character each rune came from.
type builder struct {
	b     strings.Builder
	at    []int
	runes int
}

func (o *builder) put(r rune, k int) {
	o.b.WriteRune(r)
	o.at = append(o.at, k)
	o.runes++
}

func (o *builder) last() rune {
	s := o.b.String()
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func (o *builder) newline() {
	if o.runes > 0 && o.last() != '\n' {
		o.put('\n', -1)
	}
}

func (o *builder) space() {
	if o.runes > 0 && o.last() != ' ' && o.last() != '\n' {
		o.put(' ', -1)
	}
}

func (o *builder) sep(s string) {
	for _, r := range s {
		o.put(r, -1)
	}
}

// frag writes a fragment's characters, as pdfText maps them. A soft hyphen
// the engine marked at the end of a line is left to the caller.
func (l *layout) frag(i int) {
	f := l.frags[i]
	for _, k := range f.chars {
		r := l.in.chars[k].Unicode
		switch {
		case r == '\r' || r == '\n' || r == 0:
			continue
		case r == 2:
			r = '-'
		case r > unicode.MaxRune || r >= 0xD800 && r <= 0xDFFF:
			r = unicode.ReplacementChar
		case unicode.IsSpace(r):
			if l.in.chars[k].Generated || r == ' ' {
				if l.out.runes > 0 && l.out.last() == ' ' {
					continue
				}
				r = ' '
			}
		}
		l.out.put(r, k)
	}
}

// lines groups fragments into lines by their baselines, top to bottom, each
// left to right.
func (l *layout) lines(ids []int) [][]int {
	s := slices.Clone(ids)
	sort.SliceStable(s, func(a, b int) bool { return l.frags[s[a]].base > l.frags[s[b]].base })
	var out [][]int
	for _, i := range s {
		f := l.frags[i]
		if n := len(out); n > 0 {
			g := l.frags[out[n-1][0]]
			if math.Abs(g.base-f.base) <= 0.4*min(g.size, f.size) || overlapY(g.box, f.box) > 0.6*min(g.box.y1-g.box.y0, f.box.y1-f.box.y0) && math.Abs(g.base-f.base) <= 0.6*max(g.size, f.size) {
				out[n-1] = append(out[n-1], i)
				continue
			}
		}
		out = append(out, []int{i})
	}
	for _, line := range out {
		sort.SliceStable(line, func(a, b int) bool { return l.frags[line[a]].box.x0 < l.frags[line[b]].box.x0 })
	}
	return out
}

func overlapY(a, b lbox) float64 { return min(a.y1, b.y1) - max(a.y0, b.y0) }

// line writes a line's fragments, a space between them.
func (l *layout) line(line []int) {
	for j, i := range line {
		if j > 0 {
			l.out.space()
		}
		l.frag(i)
	}
}

func lineBox(frags []frag, line []int) lbox {
	b := frags[line[0]].box
	for _, i := range line[1:] {
		b.add(frags[i].box)
	}
	return b
}

func (l *layout) lineText(line []int) string {
	var b strings.Builder
	for j, i := range line {
		if j > 0 {
			b.WriteByte(' ')
		}
		for _, k := range l.frags[i].chars {
			if r := l.in.chars[k].Unicode; r > 2 && r != '\r' && r != '\n' {
				b.WriteRune(r)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// Furniture: running headers, footers and page numbers.

var pageNumber = regexp.MustCompile(`(?i)^(?:(?:page|p\.|pg\.?|seite|página|pagina|page n°)\s*)?(?:[-–—]\s*)?(?:\d{1,4}|[ivxlcdm]{1,7})(?:\s*[-–—])?(?:\s*(?:of|/|de|von|sur)\s*\d{1,4})?$`)

// marginKey makes a margin line's text comparable across pages: lower case,
// digits alike, spaces collapsed.
func marginKey(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsDigit(r):
			if space {
				b.WriteByte(' ')
				space = false
			}
			if !strings.HasSuffix(b.String(), "#") {
				b.WriteByte('#')
			}
		case unicode.IsSpace(r):
			space = b.Len() > 0
		default:
			if space {
				b.WriteByte(' ')
				space = false
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// furniture marks the lines at the top and bottom of the page that are its
// furniture. At each end it takes the group of up to three lines set apart
// from the rest by a gap (a running title and a label beside it are often
// on slightly different baselines), within the outer bands of the page or
// of its text, whichever reaches further. A line in it is furniture when it
// is a page number, marked by a tagged file as not part of its content, the
// same as a margin line of another page, or, in a group of one or two lines,
// short, little if any larger than the page's text and set well apart from
// it, which a running header is even on a page read alone; a title is
// larger, and a caption at the foot of a page longer. It returns the page's
// candidate margin lines.
func (l *layout) furniture(tagged bool) []marginLine {
	all := make([]int, len(l.frags))
	for i := range all {
		all[i] = i
	}
	lines := l.lines(all)
	if len(lines) < 2 || l.in.height <= 0 {
		return nil
	}
	top, bottom := l.in.height, 0.0
	for _, line := range lines {
		b := lineBox(l.frags, line)
		top, bottom = max(top, b.y1), min(bottom, b.y0)
	}
	span := top - bottom
	xp := l.xHeight(nil)
	var margins []marginLine
	group := func(idx []int, gap float64, atTop, second bool) {
		for _, k := range idx {
			line := lines[k]
			b := lineBox(l.frags, line)
			if atTop && b.y0 < top-band*span || !atTop && b.y1 > bottom+band*span {
				return
			}
		}
		for _, k := range idx {
			line := lines[k]
			text := l.lineText(line)
			n := utf8.RuneCountInString(text)
			if n > 160 {
				continue
			}
			m := marginLine{key: marginKey(text), top: atTop}
			margins = append(margins, m)
			artifact := tagged
			for _, i := range line {
				artifact = artifact && l.frags[i].mcid < 0
			}
			large := medianSize(l.frags, line) > 1.15*l.size
			if xl := l.xHeight(line); xl > 0 && xp > 0 {
				large = xl > 1.35*xp
			}
			kind := partFooter
			if atTop {
				kind = partHeader
			}
			switch {
			case pageNumber.MatchString(text):
				kind = partPageNum
			case artifact, l.in.seen != nil && l.in.seen(m):
			case !large && gap >= 1.2*l.size && n <= 120 && len(idx) <= 2 && (!second || n <= 60) && len(lines)-len(idx) >= minBodyLines:
			default:
				continue
			}
			for _, i := range line {
				l.kind[i] = kind
			}
		}
	}
	gapAfter := func(k int) float64 { return lineBox(l.frags, lines[k]).y0 - lineBox(l.frags, lines[k+1]).y1 }
	// Groups from each end, while each was all furniture: a printer's slug
	// can stand above the running header.
	end, from := -1, 0
	for k := 0; k < 3 && k < len(lines)-1; k++ {
		if g := gapAfter(k); g >= 0.8*l.size {
			var idx []int
			for j := from; j <= k; j++ {
				idx = append(idx, j)
			}
			group(idx, g, true, from > 0)
			if l.kind[lines[k][0]] == "" {
				break
			}
			end, from = k, k+1
		}
	}
	to := len(lines) - 1
	for k := len(lines) - 1; k > len(lines)-4 && k > end+1; k-- {
		if g := gapAfter(k - 1); g >= 0.8*l.size {
			var idx []int
			for j := k; j <= to; j++ {
				idx = append(idx, j)
			}
			group(idx, g, false, to < len(lines)-1)
			if l.kind[lines[k][0]] == "" {
				break
			}
			to = k - 1
		}
	}
	return margins
}

// xHeight is the median height of the lower-case letters with no ascender
// or descender in the fragments ids, or all of the page's when ids is nil.
func (l *layout) xHeight(ids []int) float64 {
	var hs []float64
	add := func(f frag) {
		for _, k := range f.chars {
			c := l.in.chars[k]
			if !c.Generated && strings.ContainsRune("acemnorsuvwxz", c.Unicode) {
				hs = append(hs, float64(c.Box[3]-c.Box[1]))
			}
		}
	}
	if ids == nil {
		for _, f := range l.frags {
			add(f)
		}
	} else {
		for _, i := range ids {
			add(l.frags[i])
		}
	}
	return median(hs)
}

// body is the page's fragments that are neither furniture nor in a table.
func (l *layout) body() []int {
	var ids []int
	for i := range l.frags {
		if l.kind[i] == "" && l.inTab[i] < 0 {
			ids = append(ids, i)
		}
	}
	return ids
}

// Geometry.

// item is what the XY-cut orders: a fragment, or a whole table.
type item struct {
	box  lbox
	size float64
	frag int // -1 for a table
	tab  int
	// runes is how much text it has.
	runes int
}

// geometry orders the page's body by an XY-cut, and returns its blocks, each
// a list of items (fragment ids, or -1-table for a table).
func (l *layout) geometry() [][]int {
	var items []item
	for _, i := range l.body() {
		f := l.frags[i]
		items = append(items, item{box: f.box, size: f.size, frag: i, tab: -1, runes: f.runes})
	}
	for ti, t := range l.tables {
		items = append(items, item{box: t.box, size: l.size, frag: -1, tab: ti, runes: 40})
	}
	ids := make([]int, len(items))
	for i := range ids {
		ids[i] = i
	}
	var leaves [][]int
	l.cut(items, ids, 0, &leaves)
	var blocks [][]int
	for _, leaf := range leaves {
		var b []int
		for _, i := range leaf {
			if items[i].frag >= 0 {
				b = append(b, items[i].frag)
			} else {
				b = append(b, -1-items[i].tab)
			}
		}
		blocks = append(blocks, b)
	}
	return blocks
}

func (l *layout) cut(items []item, ids []int, depth int, leaves *[][]int) {
	if len(ids) == 0 {
		return
	}
	if len(ids) == 1 || depth > 40 {
		*leaves = append(*leaves, ids)
		return
	}
	if left, right, ok := l.columns(items, ids); ok {
		l.cut(items, left, depth+1, leaves)
		l.cut(items, right, depth+1, leaves)
		return
	}
	rows := l.rows(items, ids)
	if len(rows) == 1 {
		*leaves = append(*leaves, ids)
		return
	}
	// Rows that share a gutter are one stretch of columns that a gap across
	// both happened to split: read them column by column.
	for i := 0; i < len(rows); {
		j := i + 1
		gx0, gx1, ok := l.gutter(items, rows[i])
		for ok && j < len(rows) {
			hx0, hx1, ok2 := l.gutter(items, rows[j])
			if !ok2 || min(gx1, hx1)-max(gx0, hx0) <= 0 {
				break
			}
			gx0, gx1 = max(gx0, hx0), min(gx1, hx1)
			j++
		}
		if j-i > 1 {
			var all, left, right []int
			for _, r := range rows[i:j] {
				all = append(all, r...)
			}
			for _, id := range all {
				if items[id].box.x1 <= gx0+0.01 {
					left = append(left, id)
				} else {
					right = append(right, id)
				}
			}
			l.cut(items, left, depth+1, leaves)
			l.cut(items, right, depth+1, leaves)
		} else {
			l.cut(items, rows[i], depth+1, leaves)
		}
		i = j
	}
}

// gutter is the widest gap down the items that passes as a gutter between
// columns.
func (l *layout) gutter(items []item, ids []int) (float64, float64, bool) {
	left, _, ok := l.columns(items, ids)
	if !ok {
		return 0, 0, false
	}
	x0 := math.Inf(-1)
	for _, i := range left {
		x0 = max(x0, items[i].box.x1)
	}
	x1 := math.Inf(1)
	for _, i := range ids {
		if b := items[i].box; b.x0 >= x0 {
			x1 = min(x1, b.x0)
		}
	}
	return x0, x1, true
}

// columns splits the items at a gutter: a gap down the whole of them, at
// least gutterGap wide, with a fair share of the width on each side, and a
// column of text on each side that has several lines.
func (l *layout) columns(items []item, ids []int) (left, right []int, ok bool) {
	return l.columnsAt(items, ids, 0)
}

func (l *layout) columnsAt(items []item, ids []int, depth int) (left, right []int, ok bool) {
	if len(ids) < 2 {
		return nil, nil, false
	}
	s := slices.Clone(ids)
	sort.Slice(s, func(a, b int) bool { return items[s[a]].box.x0 < items[s[b]].box.x0 })
	var sizes []float64
	for _, i := range s {
		sizes = append(sizes, items[i].size)
	}
	size := median(sizes)
	lo, hi := items[s[0]].box.x0, items[s[0]].box.x1
	for _, i := range s {
		hi = max(hi, items[i].box.x1)
	}
	width := hi - lo
	type gap struct{ x0, x1 float64 }
	var gaps []gap
	reach := items[s[0]].box.x1
	for _, i := range s[1:] {
		b := items[i].box
		if b.x0-reach >= gutterGap*size {
			gaps = append(gaps, gap{reach, b.x0})
		}
		reach = max(reach, b.x1)
	}
	sort.Slice(gaps, func(a, b int) bool { return gaps[a].x1-gaps[a].x0 > gaps[b].x1-gaps[b].x0 })
	for _, g := range gaps {
		if g.x0-lo < columnShare*width || hi-g.x1 < columnShare*width {
			continue
		}
		var lft, rgt []int
		for _, i := range ids {
			if items[i].box.x1 <= g.x0+0.01 {
				lft = append(lft, i)
			} else {
				rgt = append(rgt, i)
			}
		}
		if l.columnar(items, lft, depth) && l.columnar(items, rgt, depth) {
			return lft, rgt, true
		}
	}
	return nil, nil, false
}

// columnar reports whether a side of a gutter is a column of text, or
// columns of their own: the right of a three-column page's first gutter is
// two columns.
func (l *layout) columnar(items []item, ids []int, depth int) bool {
	if l.prose(items, ids) {
		return true
	}
	if depth >= 4 {
		return false
	}
	_, _, ok := l.columnsAt(items, ids, depth+1)
	return ok
}

// prose reports whether a side of a gutter reads as a column of text: two
// or more lines of a fair length, or a table. A heading run into its
// paragraph has one line beside the gap, and isn't a column.
func (l *layout) prose(items []item, ids []int) bool {
	var frags []int
	tables := 0
	for _, i := range ids {
		if items[i].frag >= 0 {
			frags = append(frags, items[i].frag)
		} else {
			tables++
		}
	}
	if len(frags) == 0 {
		return tables > 0
	}
	lines := l.lines(frags)
	if len(lines) < 2 {
		return false
	}
	var n []float64
	whole := 0
	for _, line := range lines {
		r := 0
		for _, i := range line {
			r += l.frags[i].runes
		}
		n = append(n, float64(r))
		if len(line) == 1 {
			whole++
		}
	}
	// A line of prose has no wide gap in it; a row of a table does.
	return median(n) >= proseRunes && float64(whole) >= proseWhole*float64(len(lines))
}

// rows splits the items at the gaps between them top to bottom that are
// wider than their usual line gap.
func (l *layout) rows(items []item, ids []int) [][]int {
	s := slices.Clone(ids)
	sort.SliceStable(s, func(a, b int) bool { return items[s[a]].box.y1 > items[s[b]].box.y1 })
	var sizes []float64
	for _, i := range s {
		sizes = append(sizes, items[i].size)
	}
	size := median(sizes)
	type run struct {
		ids []int
		y0  float64
	}
	var runs []run
	var gaps []float64
	for _, i := range s {
		b := items[i].box
		if n := len(runs); n > 0 && b.y1 > runs[n-1].y0 {
			runs[n-1].ids = append(runs[n-1].ids, i)
			runs[n-1].y0 = min(runs[n-1].y0, b.y0)
			continue
		}
		if n := len(runs); n > 0 {
			gaps = append(gaps, runs[n-1].y0-b.y1)
		}
		runs = append(runs, run{ids: []int{i}, y0: b.y0})
	}
	if len(runs) == 1 {
		return [][]int{ids}
	}
	threshold := max(0.4*size, 1.5*median(gaps)+0.1*size)
	var out [][]int
	cur := runs[0].ids
	for k := 1; k < len(runs); k++ {
		if gaps[k-1] > threshold {
			out = append(out, cur)
			cur = nil
		}
		cur = append(cur, runs[k].ids...)
	}
	return append(out, cur)
}

// Blocks and paragraphs.

var listMarker = regexp.MustCompile(`^(?:[•◦▪▫‣⁃∙·●○■□➢►✓✔\-–—*]|\(?(?:\d{1,3}|[a-zA-Z]|[ivxlcdm]{1,5})[.)])(?:\s|$)`)

// block writes a block: its lines, joined into paragraphs, and any table in
// it on lines of its own, where its top is among the lines.
func (l *layout) block(ids []int) {
	var frags, tabs []int
	for _, i := range ids {
		if i < 0 {
			tabs = append(tabs, -1-i)
		} else {
			frags = append(frags, i)
		}
	}
	lines := l.lines(frags)
	sort.SliceStable(tabs, func(a, b int) bool { return l.tables[tabs[a]].box.y1 > l.tables[tabs[b]].box.y1 })
	from := 0
	for _, ti := range tabs {
		to := from
		for to < len(lines) && lineBox(l.frags, lines[to]).y1 > l.tables[ti].box.y1 {
			to++
		}
		l.writeLines(lines[from:to])
		l.out.newline()
		l.table(ti)
		l.out.newline()
		from = to
	}
	l.writeLines(lines[from:])
}

// writeLines writes a block's lines: a table its aligned text makes, and
// paragraphs around it.
func (l *layout) writeLines(lines [][]int) {
	if len(lines) == 0 {
		return
	}
	if from, to, t, ok := l.alignedTable(lines); ok {
		l.writeLines(lines[:from])
		l.out.newline()
		ti := len(l.tables)
		l.addTable(t)
		l.table(ti)
		l.out.newline()
		l.writeLines(lines[to+1:])
		return
	}
	if l.out.runes > 0 {
		l.out.newline()
	}
	box := lineBox(l.frags, lines[0])
	var pitches []float64
	for i, line := range lines {
		box.add(lineBox(l.frags, line))
		if i > 0 {
			pitches = append(pitches, l.frags[lines[i-1][0]].base-l.frags[line[0]].base)
		}
	}
	pitch := median(pitches)
	width := box.w()
	starts := func(line []int) bool { return listMarker.MatchString(l.lineText(line)) }
	for i, line := range lines {
		if i == 0 {
			l.line(line)
			continue
		}
		prev, cur := lineBox(l.frags, lines[i-1]), lineBox(l.frags, line)
		ps, cs := l.frags[lines[i-1][0]].size, l.frags[line[0]].size
		s := max(ps, cs)
		p := l.frags[lines[i-1][0]].base - l.frags[line[0]].base
		indent := cur.x0 > prev.x0+0.8*s && (i == len(lines)-1 || lineBox(l.frags, lines[i+1]).x0 < cur.x0-0.5*s) && !starts(lines[i-1])
		brk := p > 1.4*pitch && pitch > 0 || p > 2*s || p < 0 ||
			math.Abs(ps-cs) > 0.15*s ||
			indent || starts(line) ||
			len(lines) >= 3 && prev.x1 < box.x1-max(0.2*width, 2*s)
		if brk {
			l.out.newline()
			l.line(line)
			continue
		}
		// Join the line to the one before, dropping a hyphen that breaks a
		// word there.
		f := l.frags[lines[i-1][len(lines[i-1])-1]]
		if k := f.chars[len(f.chars)-1]; breaksWord(l.in.chars, f.chars) && startsLower(l, line) && l.out.unput(k) {
			l.line(line)
			continue
		}
		l.out.space()
		l.line(line)
	}
}

// breaksWord reports whether a fragment ends in a hyphen that breaks a word
// at the end of its line: one PDFium marks so, a soft hyphen, or a hyphen
// after a lower-case letter. A compound word that breaks at its own hyphen
// loses it, which is the price of joining the rest.
func breaksWord(chars []pdfium.Char, ids []int) bool {
	n := len(ids)
	if n < 2 {
		return false
	}
	switch chars[ids[n-1]].Unicode {
	case 2, 0xAD:
		return true
	case '-', 0x2010, 0x2011:
		return unicode.IsLower(chars[ids[n-2]].Unicode)
	}
	return false
}

func startsLower(l *layout, line []int) bool {
	for _, k := range l.frags[line[0]].chars {
		if r := l.in.chars[k].Unicode; !unicode.IsSpace(r) && r > 2 {
			return unicode.IsLower(r)
		}
	}
	return false
}

// unput takes back the last rune written, if it is character k's.
func (o *builder) unput(k int) bool {
	if len(o.at) == 0 || o.at[len(o.at)-1] != k {
		return false
	}
	s := o.b.String()
	_, n := utf8.DecodeLastRuneInString(s)
	o.b.Reset()
	o.b.WriteString(s[:len(s)-n])
	o.at = o.at[:len(o.at)-1]
	o.runes--
	return true
}
