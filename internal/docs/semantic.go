package docs

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// MaxSemanticDiffBytes is the maximum output of one document comparison.
const MaxSemanticDiffBytes = 1 << 20
const defaultSemanticDiffBytes = 256 << 10

// DiffItem names a place in one snapshot, using exactly the view's anchor and
// labelled text. Page is a renderer page, never a page of the paginated view.
// A zero Page with PageNote explains why a physical page isn't known.
type DiffItem struct {
	// Labels apply to the scalar value and formula too, as in the view.
	Labels   []string `json:"labels,omitempty"`
	Anchor   string   `json:"anchor"`
	Text     string   `json:"text"`
	Page     int      `json:"page,omitempty"`
	Pages    []int    `json:"pages,omitempty"`
	PageNote string   `json:"pageNote,omitempty"`
	Slide    int      `json:"slide,omitempty"`
	Sheet    string   `json:"sheet,omitempty"`
	Cell     string   `json:"cell,omitempty"`
	Value    *Value   `json:"value,omitempty"`
	Formula  string   `json:"formula,omitempty"`
}

// SemanticChange pairs the old and new place of one change. Kind is added,
// removed, changed, renamed or moved, followed by the kind of content.
type SemanticChange struct {
	Kind   string    `json:"kind"`
	Before *DiffItem `json:"before,omitempty"`
	After  *DiffItem `json:"after,omitempty"`
}

// SemanticDiff is bounded worker output. Total includes Omitted changes;
// Added and Removed count content on both sides of replacements too.
type SemanticDiff struct {
	Changes []SemanticChange `json:"changes"`
	Total   int              `json:"total"`
	Omitted int              `json:"omitted"`
	Added   int              `json:"added"`
	Removed int              `json:"removed"`
	Patch   string           `json:"patch"`
}

type semanticDocument struct {
	doc   *document
	parts *partReader
	data  []byte
}

func diffDocument(name string, format Format) (*semanticDocument, error) {
	if name == "" {
		return &semanticDocument{doc: &document{format: format, pkg: &Package{}}}, nil
	}
	data, err := readInput(name)
	if err != nil {
		return nil, err
	}
	pkg, err := checkPackage(data, format, io.Discard)
	if err != nil {
		return nil, err
	}
	parts, err := newPartReader(data)
	if err != nil {
		return nil, err
	}
	d, err := makeDocument(name, format, HashOf(data), pkg, parts)
	if err != nil {
		return nil, err
	}
	return &semanticDocument{doc: d, parts: parts, data: data}, nil
}

func diffWork(j job) (*Result, error) {
	a, err := diffDocument(j.Request.Before, j.Format)
	if err != nil {
		return nil, err
	}
	after := j.Request.Input
	if j.Request.DiffDeleted {
		after = ""
	}
	b, err := diffDocument(after, j.Format)
	if err != nil {
		return nil, err
	}
	limit := j.Request.MaxDiffBytes
	if limit == 0 {
		limit = defaultSemanticDiffBytes
	}
	out := newSemanticBuilder(limit)
	switch j.Format {
	case Word:
		out.beforePages = locateWord(j, a, "before")
		out.afterPages = locateWord(j, b, "after")
		compareWord(a.doc.items, b.doc.items, out)
	case Excel, PowerPoint:
		ag, err := semanticGroups(a, j.Format)
		if err != nil {
			return nil, err
		}
		bg, err := semanticGroups(b, j.Format)
		if err != nil {
			return nil, err
		}
		compareGroups(ag, bg, j.Format, out)
	}
	// Active content is compared as well, without printing raw XML or following links.
	active := func(d *document) []ViewItem {
		var items []ViewItem
		for _, m := range d.pkg.Macros {
			items = append(items, ViewItem{Anchor: "package", Kind: "macro", Spans: []Span{{Text: fmt.Sprintf("macro %s %s", quote(m.Part, 120), m.SHA256)}}})
		}
		for _, r := range d.pkg.External {
			items = append(items, ViewItem{Anchor: "package", Kind: "external link", Spans: []Span{{Text: fmt.Sprintf("external link %s %s %s", quote(r.Part, 120), quote(r.Type, 80), quote(r.Target, 240))}}})
		}
		for _, n := range d.notices {
			items = append(items, ViewItem{Anchor: "package", Kind: "notice", Spans: []Span{{Text: n}}})
		}
		return items
	}
	compareWord(active(a.doc), active(b.doc), out)
	out.finish()
	return &Result{Format: j.Format, Hash: b.doc.hash, Diff: &out.diff}, nil
}

type semanticBuilder struct {
	diff                    SemanticDiff
	limit, used             int
	text                    strings.Builder
	beforePages, afterPages map[string][]int
}

func newSemanticBuilder(limit int) *semanticBuilder { return &semanticBuilder{limit: limit} }
func (b *semanticBuilder) add(kind string, a, c *DiffItem) {
	placePage := func(it *DiffItem, pages map[string][]int) {
		if it != nil && len(pages[it.Anchor]) > 0 {
			it.Pages = pages[it.Anchor]
			it.Page = it.Pages[0]
			it.PageNote = ""
		}
	}
	placePage(a, b.beforePages)
	placePage(c, b.afterPages)
	b.diff.Total++
	if a != nil {
		b.diff.Removed++
	}
	if c != nil {
		b.diff.Added++
	}
	change := SemanticChange{kind, a, c}
	line := "@@ " + kind
	location := func(it *DiffItem) string {
		switch {
		case it.Slide > 0:
			return fmt.Sprintf("slide %d", it.Slide)
		case it.Sheet != "":
			return "sheet " + quote(it.Sheet, 120)
		case it.Page > 0:
			if len(it.Pages) > 1 {
				var pages []string
				for _, p := range it.Pages {
					pages = append(pages, fmt.Sprint(p))
				}
				return "pages " + strings.Join(pages, ",") + " (preview)"
			}
			return fmt.Sprintf("page %d (preview)", it.Page)
		default:
			return it.PageNote
		}
	}
	if a != nil {
		line += "; before " + location(a)
	}
	if c != nil {
		line += "; after " + location(c)
	}
	line += " @@\n"
	for _, s := range []struct {
		op   string
		item *DiffItem
	}{{"-", a}, {"+", c}} {
		if s.item != nil {
			line += s.op + " " + strings.ReplaceAll(s.item.Text, "\n", "\n"+s.op+" ") + "\n"
		}
	}
	encoded, _ := json.Marshal(change)
	// Reserve the omission summary and JSON envelope, bound both structured and
	// printable output, and never cut a hidden-content label or a UTF-8 string.
	encodedLine, _ := json.Marshal(line)
	cost := len(encoded) + len(encodedLine) + 1
	if b.diff.Omitted > 0 || b.used+cost+256 > b.limit {
		b.diff.Omitted++
		return
	}
	b.used += cost
	b.diff.Changes = append(b.diff.Changes, change)
	b.text.WriteString(line)
}
func (b *semanticBuilder) finish() {
	if b.diff.Total == 0 {
		b.text.WriteString("Their views are the same.\n")
	}
	if b.diff.Omitted > 0 {
		fmt.Fprintf(&b.text, "%d changes omitted (%d total).\n", b.diff.Omitted, b.diff.Total)
	}
	b.diff.Patch = b.text.String()
	// Tiny caller budgets cannot hold even a summary; counts remain available.
	if len(b.diff.Patch) > b.limit {
		b.diff.Patch = ""
	}
}
func itemKey(it ViewItem) string {
	it.Anchor = ""
	return it.Kind + "\x00" + renderItem(it)
}
func diffPlace(it ViewItem) *DiffItem {
	return &DiffItem{Anchor: it.Anchor, Text: renderItem(it), PageNote: "page unavailable (unrendered, ambiguous, or no layout)"}
}

func compareWord(a, b []ViewItem, out *semanticBuilder) {
	ka, kb := make([]string, len(a)), make([]string, len(b))
	for i, it := range a {
		ka[i] = itemKey(it)
	}
	for i, it := range b {
		kb[i] = itemKey(it)
	}
	var ops []editOp
	// The quadratic algorithm is never used past its bound. A coarse replacement
	// still reports every omitted change instead of failing on a large document.
	if len(a) > 0 && len(b) > maxDiffCells/len(a) {
		head, tail := 0, 0
		for head < len(a) && head < len(b) && ka[head] == kb[head] {
			head++
		}
		for tail < len(a)-head && tail < len(b)-head && ka[len(a)-1-tail] == kb[len(b)-1-tail] {
			tail++
		}
		for i := head; i < len(a)-tail; i++ {
			ops = append(ops, editOp{'-', i, 0})
		}
		for j := head; j < len(b)-tail; j++ {
			ops = append(ops, editOp{'+', 0, j})
		}
	} else {
		ops = lcsOps(ka, kb)
	}
	for k := 0; k < len(ops); {
		if ops[k].op == '=' {
			k++
			continue
		}
		var old, new []ViewItem
		for k < len(ops) && ops[k].op != '=' {
			o := ops[k]
			if o.op == '-' {
				old = append(old, a[o.i])
			} else {
				new = append(new, b[o.j])
			}
			k++
		}
		// Only pair like kinds; a table paragraph's style retains its table/cell context.
		for len(old) > 0 && len(new) > 0 && old[0].Kind == new[0].Kind {
			out.add("changed "+old[0].Kind, diffPlace(old[0]), diffPlace(new[0]))
			old = old[1:]
			new = new[1:]
		}
		for _, it := range old {
			out.add("removed "+it.Kind, diffPlace(it), nil)
		}
		for _, it := range new {
			out.add("added "+it.Kind, nil, diffPlace(it))
		}
	}
}

type semanticGroup struct {
	id, name, anchor string
	index            int
	items            []ViewItem
	cells            map[string]semanticCell
}

func semanticGroups(d *semanticDocument, f Format) ([]semanticGroup, error) {
	if d.parts == nil {
		return nil, nil
	}
	main, list, element := "xl/workbook.xml", "sheets", "sheet"
	if f == PowerPoint {
		main, list, element = "ppt/presentation.xml", "sldIdLst", "sldId"
	}
	n, err := d.parts.dom(main)
	if err != nil {
		return nil, err
	}
	var groups []semanticGroup
	wb := &workbook{parts: d.parts}
	if f == Excel {
		for _, r := range d.parts.relOfType(main, "sharedStrings") {
			if err := wb.readStrings(r.Target); err != nil {
				return nil, err
			}
		}
	}
	for i, s := range n.path(list).children(element) {
		r, ok := d.parts.rel(main, s.rid())
		if !ok || r.External {
			continue
		}
		id := s.attr("sheetId")
		name, anchor := s.attr("name"), sheetRef(s.attr("name"))
		if f == PowerPoint {
			id = s.attr("id")
			name = ""
			anchor = fmt.Sprintf("s%d", i+1)
		}
		// Requiring both the package id and target is conservative when a producer
		// rewrites identities: it becomes removal/addition rather than a false move.
		g := semanticGroup{id: id + "\x00" + r.Target, name: name, anchor: anchor, index: i + 1}
		if f == Excel && r.Type == "worksheet" {
			g.cells, err = semanticCells(d.parts, r.Target, wb.strings)
			if err != nil {
				return nil, err
			}
		}
		groups = append(groups, g)
	}
	byAnchor := map[string]int{}
	identities := map[string]bool{}
	for i, g := range groups {
		if _, ok := byAnchor[g.anchor]; ok || identities[g.id] {
			return nil, errorf(Unreadable, "This document has ambiguous sheet or slide identities.")
		}
		byAnchor[g.anchor] = i
		identities[g.id] = true
	}
	current := -1
	for _, it := range d.doc.items {
		if it.Kind == "sheet" || it.Kind == "slide" {
			var ok bool
			current, ok = byAnchor[it.Anchor]
			if !ok {
				current = -1
			}
		}
		if current >= 0 {
			groups[current].items = append(groups[current].items, it)
		}
	}
	for _, g := range groups {
		if len(g.items) == 0 {
			return nil, errorf(Unreadable, "A sheet or slide has no readable view.")
		}
	}
	return groups, nil
}
func groupPlace(g semanticGroup, it ViewItem, f Format) *DiffItem {
	p := diffPlace(it)
	p.PageNote = ""
	if f == PowerPoint {
		p.Slide = g.index
	} else {
		p.Sheet = g.name
		if it.Kind == "cell" {
			p.Cell = it.Style
			if len(it.Spans) > 0 {
				p.Labels = append([]string(nil), it.Spans[0].Labels...)
			}
			if c, ok := g.cells[it.Style]; ok {
				p.Value = c.Value
				p.Formula = c.Formula
			}
		}
	}
	return p
}
func compareGroups(a, b []semanticGroup, f Format, out *semanticBuilder) {
	before, after := map[string]semanticGroup{}, map[string]semanticGroup{}
	var ak, bk []string
	for _, g := range a {
		before[g.id] = g
	}
	for _, g := range b {
		after[g.id] = g
	}
	for _, g := range a {
		if _, ok := after[g.id]; ok {
			ak = append(ak, g.id)
		}
	}
	for _, g := range b {
		if _, ok := before[g.id]; ok {
			bk = append(bk, g.id)
		}
	}
	stable := map[string]bool{}
	if len(ak) == 0 || len(bk) <= maxDiffCells/max(1, len(ak)) {
		for _, o := range lcsOps(ak, bk) {
			if o.op == '=' {
				stable[bk[o.j]] = true
			}
		}
	} else {
		for i, k := range ak {
			if i < len(bk) && bk[i] == k {
				stable[k] = true
			}
		}
	}
	kind := "sheet"
	if f == PowerPoint {
		kind = "slide"
	}
	for _, g := range a {
		if _, ok := after[g.id]; !ok {
			for _, it := range groupItems(g, f) {
				out.add("removed "+it.Kind, groupPlace(g, it, f), nil)
			}
		}
	}
	for _, g := range b {
		old, ok := before[g.id]
		if !ok {
			for _, it := range groupItems(g, f) {
				out.add("added "+it.Kind, nil, groupPlace(g, it, f))
			}
			continue
		}
		if f == Excel && old.name != g.name {
			out.add("renamed sheet", groupPlace(old, old.items[0], f), groupPlace(g, g.items[0], f))
		}
		if !stable[g.id] {
			out.add("moved "+kind, groupPlace(old, old.items[0], f), groupPlace(g, g.items[0], f))
		}
		ai, bi := groupItems(old, f), groupItems(g, f)
		am, bm := map[string]ViewItem{}, map[string]ViewItem{}
		key := func(it ViewItem, head string) string {
			if it.Kind == "cell" {
				return "cell\x00" + it.Style
			}
			return it.Kind + "\x00" + strings.TrimPrefix(it.Anchor, head)
		}
		for _, it := range ai {
			am[key(it, old.anchor)] = it
		}
		for _, it := range bi {
			bm[key(it, g.anchor)] = it
		}
		same := func(x, y ViewItem) bool {
			if x.Kind == "cell" && !sameSemanticCell(old.cells[x.Style], g.cells[y.Style]) {
				return false
			}
			if x.Kind == kind { // Ignore the ordinal and total; labels still matter.
				x.Spans = append([]Span(nil), x.Spans...)
				y.Spans = append([]Span(nil), y.Spans...)
				for i := range x.Spans {
					x.Spans[i].Text = ""
				}
				for i := range y.Spans {
					y.Spans[i].Text = ""
				}
			}
			return itemKey(x) == itemKey(y)
		}
		for _, it := range ai {
			k := key(it, old.anchor)
			other, exists := bm[k]
			if !exists {
				out.add("removed "+it.Kind, groupPlace(old, it, f), nil)
			} else if !same(it, other) {
				pa, pb := groupPlace(old, it, f), groupPlace(g, other, f)
				if it.Kind == "cell" && pa.Value != nil && pb.Value != nil && pa.Value.Kind != pb.Value.Kind {
					pa.Text += " (value type: " + pa.Value.Kind + ")"
					pb.Text += " (value type: " + pb.Value.Kind + ")"
				}
				out.add("changed "+it.Kind, pa, pb)
			}
		}
		for _, it := range bi {
			if _, exists := am[key(it, g.anchor)]; !exists {
				out.add("added "+it.Kind, nil, groupPlace(g, it, f))
			}
		}
	}
}

// A row's cell spans are already exactly what the view read, with the same
// labels and formula/value rendering. Split those spans, never the printed row
// (cell strings can themselves contain pipes or anchor-looking text).
func groupItems(g semanticGroup, f Format) []ViewItem {
	if f != Excel {
		return g.items
	}
	var out []ViewItem
	for _, it := range g.items {
		if it.Kind != "row" {
			out = append(out, it)
			continue
		}
		for _, s := range it.Spans {
			cell, _, ok := strings.Cut(s.Text, " ")
			if !ok || !cellRange.MatchString(cell) || strings.Contains(cell, ":") {
				continue
			}
			out = append(out, ViewItem{Anchor: it.Anchor, Kind: "cell", Style: cell, Spans: []Span{s}})
		}
	}
	return out
}

// wordLocation is an engine page map entry. Text is used only to verify a
// unique paragraph in its source part; ambiguous matches remain unlocated.
type wordLocation struct {
	Part  string `json:"part"`
	Text  string `json:"text"`
	Pages []int  `json:"pages"`
}

// locateWord asks the pinned engine for physical preview pages from checked
// bytes. Failure leaves explicit unlocated anchors, never an invented page.
func locateWord(j job, d *semanticDocument, side string) map[string][]int {
	if len(j.Engine) == 0 || len(d.data) == 0 {
		return nil
	}
	file := filepath.Join(j.Dir, "locations-"+side+".docx")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	_, err = checkPackage(d.data, Word, f)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return nil
	}
	out := filepath.Join(j.Dir, "locations-"+side)
	if os.Mkdir(out, 0o700) != nil {
		return nil
	}
	j.Request.Op = Op("diff_locations")
	reply, err := runEngine(j, file, out)
	if err != nil {
		return nil
	}
	norm := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsNumber(r) {
				return r
			}
			return -1
		}, s)
	}
	key := func(part, text string) string { return part + "\x00" + norm(text) }
	found := map[string][]int{}
	duplicate := map[string]bool{}
	for _, l := range reply.Locations {
		k := key(l.Part, l.Text)
		if _, ok := found[k]; ok {
			duplicate[k] = true
		}
		found[k] = l.Pages
	}
	counts := map[string]int{}
	keys := map[string]string{}
	for _, it := range d.doc.items {
		part := "word/document.xml"
		if i := strings.Index(it.Anchor, ".p"); i > 0 {
			part = "word/" + it.Anchor[:i] + ".xml"
		}
		if it.Kind == "comment" {
			part = "word/comments.xml"
		}
		var text strings.Builder
		for _, s := range it.Spans {
			text.WriteString(s.Text)
		}
		k := key(part, text.String())
		keys[it.Anchor] = k
		counts[k]++
	}
	pages := map[string][]int{}
	for anchor, k := range keys {
		if counts[k] == 1 && !duplicate[k] {
			pages[anchor] = found[k]
		}
	}
	for _, it := range d.doc.items {
		if it.Kind == "comment" && strings.HasPrefix(it.Style, "on ") {
			pages[it.Anchor] = pages[strings.TrimPrefix(it.Style, "on ")]
		}
	}
	return pages
}
