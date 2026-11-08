package docs

import (
	"math"
	"slices"
	"sort"
	"strconv"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// Tables, from a tagged page's structure tree, from ruling lines, or from
// text that lines up in three or more columns. A table is written a row to a
// line, its cells split by " | ", and its part says how many rows and columns
// it has, so that a reader knows the bars are omni's, not the document's.

// table is a table on the page: its cells, rows of columns of fragments.
type table struct {
	box        lbox
	cells      [][][]int
	rows, cols int
	// start and end are where it is in the page's text, once written.
	start, end int
}

// Rule thickness and table thresholds.
const (
	// ruleThin is the most a ruling line is across, in points.
	ruleThin = 1.5
	// minTableRows is the fewest rows of aligned text, without rules, that
	// make a table; minAlignedCols its fewest columns. Two columns of text
	// with no rules are as often a page's columns or a list as a table.
	minTableRows   = 3
	minAlignedCols = 3
	// cellGap is the narrowest gap between two columns of a table.
	cellGap = 0.6
)

// findTables finds the tables that ruling lines mark: two or more lines
// across the same stretch of the page with text between them in two or more
// columns. Their fragments become the tables'; the rest of the page is laid
// out around them.
func (l *layout) findTables() {
	var hs, vs []lbox
	for _, o := range l.in.objects {
		if o.Kind != pdfium.PathObject || o.Depth > 0 {
			continue
		}
		b := lbox{float64(o.Box[0]), float64(o.Box[1]), float64(o.Box[2]), float64(o.Box[3])}
		w, h := b.w(), b.y1-b.y0
		switch {
		case h <= ruleThin && w >= 2*l.size:
			hs = append(hs, b)
		case w <= ruleThin && h >= l.size:
			vs = append(vs, b)
		}
	}
	if len(hs) < 2 || len(hs) > 2000 {
		return
	}
	sort.Slice(hs, func(a, b int) bool { return hs[a].y1 > hs[b].y1 })
	used := make([]bool, len(hs))
	for i := range hs {
		if used[i] {
			continue
		}
		chain := []lbox{hs[i]}
		used[i] = true
		for j := i + 1; j < len(hs); j++ {
			if used[j] {
				continue
			}
			first, last := chain[0], chain[len(chain)-1]
			if last.y0-hs[j].y1 > 15*l.size {
				break
			}
			ov := min(first.x1, hs[j].x1) - max(first.x0, hs[j].x0)
			if ov >= 0.7*min(first.w(), hs[j].w()) {
				chain = append(chain, hs[j])
				used[j] = true
			}
		}
		if len(chain) < 2 {
			continue
		}
		// The bands between consecutive rules: a table is a run of bands
		// whose text is in columns, so that two framed tables and the
		// prose between them aren't read as one.
		within := func(top, bottom lbox) []int {
			var ids []int
			x0, x1 := min(top.x0, bottom.x0), max(top.x1, bottom.x1)
			for _, k := range l.body() {
				f := l.frags[k]
				cx, cy := (f.box.x0+f.box.x1)/2, f.base+0.3*f.size
				if cx >= x0-l.size && cx <= x1+l.size && cy <= top.y1 && cy >= bottom.y0 {
					ids = append(ids, k)
				}
			}
			return ids
		}
		tabular := make([]int, len(chain)-1) // 1 in columns, 0 empty, -1 not
		for b := range tabular {
			ids := within(chain[b], chain[b+1])
			lines := l.lines(ids)
			multi := 0
			for _, line := range lines {
				if len(line) >= 2 {
					multi++
				}
			}
			switch {
			case len(ids) == 0:
				tabular[b] = 0
			case multi*2 >= len(lines):
				tabular[b] = 1
			default:
				tabular[b] = -1
			}
		}
		for b := 0; b < len(tabular); {
			if tabular[b] != 1 {
				b++
				continue
			}
			e := b
			for e+1 < len(tabular) && tabular[e+1] >= 0 {
				e++
			}
			for tabular[e] == 0 {
				e--
			}
			l.ruledTable(chain[b:e+2], vs, within(chain[b], chain[e+1]))
			b = e + 1
		}
	}
}

// ruledTable makes a table of the fragments ids between the rules, its
// columns from the vertical rules across it or else from how its text lines
// up.
func (l *layout) ruledTable(rules []lbox, vs []lbox, ids []int) {
	region := rules[0]
	for _, r := range rules[1:] {
		region.add(r)
	}
	if len(ids) < 2 {
		return
	}
	var cuts []float64
	for _, v := range vs {
		x := (v.x0 + v.x1) / 2
		if x > region.x0+l.size && x < region.x1-l.size && min(v.y1, region.y1)-max(v.y0, region.y0) >= 0.5*(region.y1-region.y0) {
			cuts = append(cuts, x)
		}
	}
	slices.Sort(cuts)
	cuts = slices.CompactFunc(cuts, func(a, b float64) bool { return math.Abs(a-b) < l.size })
	if len(cuts) == 0 {
		cuts = l.alignedCuts(ids)
	}
	if len(cuts) == 0 {
		return
	}
	var seps []float64
	for _, r := range rules[1 : len(rules)-1] {
		seps = append(seps, (r.y0+r.y1)/2)
	}
	if t, ok := l.grid(ids, cuts, seps); ok && !l.listing(t) {
		t.box = region
		l.addTable(t)
	}
}

// alignedCuts is where the columns of the fragments ids split: the gaps down
// all of them, counting only lines of two or more fragments, so that a cell
// across several columns doesn't hide the gaps under it.
func (l *layout) alignedCuts(ids []int) []float64 {
	var spans []lbox
	for _, line := range l.lines(ids) {
		if len(line) < 2 {
			continue
		}
		for _, i := range line {
			spans = append(spans, l.frags[i].box)
		}
	}
	if len(spans) < 2 {
		return nil
	}
	sort.Slice(spans, func(a, b int) bool { return spans[a].x0 < spans[b].x0 })
	var cuts []float64
	reach := spans[0].x1
	for _, b := range spans[1:] {
		if b.x0-reach >= cellGap*l.size {
			cuts = append(cuts, (reach+b.x0)/2)
		}
		reach = max(reach, b.x1)
	}
	return cuts
}

// grid puts the fragments into cells: a column by the cuts, a row a line,
// except that a line with nothing in its first column goes with the row
// above it when no rule is between them.
func (l *layout) grid(ids []int, cuts, seps []float64) (table, bool) {
	cols := len(cuts) + 1
	col := func(i int) int {
		x := l.frags[i].box.x0
		c := 0
		for c < len(cuts) && x > cuts[c] {
			c++
		}
		return c
	}
	var rows [][][]int
	ruled := func(y0, y1 float64) bool {
		for _, y := range seps {
			if y < y0 && y > y1 {
				return true
			}
		}
		return false
	}
	lines := l.lines(ids)
	for li, line := range lines {
		cells := make([][]int, cols)
		for _, i := range line {
			c := col(i)
			cells[c] = append(cells[c], i)
		}
		cont := li > 0 && len(rows) > 0 && len(cells[0]) == 0 && filled(cells) < filled(rows[len(rows)-1]) &&
			!ruled(l.frags[lines[li-1][0]].base, l.frags[line[0]].base+l.frags[line[0]].size)
		if cont {
			prev := rows[len(rows)-1]
			for c := range cells {
				prev[c] = append(prev[c], cells[c]...)
			}
			continue
		}
		rows = append(rows, cells)
	}
	if len(rows) < 2 {
		return table{}, false
	}
	many := 0
	for _, r := range rows {
		if filled(r) >= 2 {
			many++
		}
	}
	if many < 2 {
		return table{}, false
	}
	return table{cells: rows, rows: len(rows), cols: cols}, true
}

func filled(cells [][]int) int {
	n := 0
	for _, c := range cells {
		if len(c) > 0 {
			n++
		}
	}
	return n
}

// addTable takes a table's fragments for it.
func (l *layout) addTable(t table) {
	ti := len(l.tables)
	for _, row := range t.cells {
		for _, cell := range row {
			for _, i := range cell {
				l.inTab[i] = ti
			}
		}
	}
	l.tables = append(l.tables, t)
}

// alignedTable finds a table in a block's lines without rules: a run of
// three or more lines, each of two or more fragments, whose fragments line
// up in three or more columns. It returns the run's first and last line.
func (l *layout) alignedTable(lines [][]int) (from, to int, t table, ok bool) {
	for i := 0; i < len(lines); {
		if len(lines[i]) < 2 {
			i++
			continue
		}
		j := i + 1
		for j < len(lines) && len(lines[j]) >= 2 && l.frags[lines[j-1][0]].base-l.frags[lines[j][0]].base <= 3*l.size {
			j++
		}
		if j-i >= minTableRows {
			var ids []int
			for _, line := range lines[i:j] {
				ids = append(ids, line...)
			}
			if cuts := l.alignedCuts(ids); len(cuts)+1 >= minAlignedCols {
				if t, ok := l.grid(ids, cuts, nil); ok && t.rows >= minTableRows && l.tabular(t) {
					t.box = lineBox(l.frags, ids)
					return i, j - 1, t, true
				}
			}
		}
		i = j
	}
	return 0, 0, table{}, false
}

// tabular reports whether aligned text without rules is a table rather than
// a listing or indented text: at least half its rows fill every column, and
// its first column doesn't count lines.
func (l *layout) tabular(t table) bool {
	full := 0
	for _, r := range t.cells {
		if filled(r) == t.cols {
			full++
		}
	}
	return full >= max(2, (t.rows+1)/2) && !l.listing(t)
}

// listing reports whether a table's first column counts its rows, from
// wherever it starts, as a code listing's line numbers do: the rest is code,
// not cells.
func (l *layout) listing(t table) bool {
	counting, last := 0, -2
	for _, r := range t.cells {
		n, err := strconv.Atoi(l.lineText(r[0]))
		if len(r[0]) == 1 && err == nil && (last < -1 || n == last+1) {
			counting++
			last = n
		}
	}
	return counting > t.rows/2
}

// table writes a table, a row to a line and its cells split by " | ".
func (l *layout) table(ti int) {
	t := &l.tables[ti]
	t.start = l.out.runes
	for r, row := range t.cells {
		if r > 0 {
			l.out.newline()
		}
		for c, cell := range row {
			if c > 0 {
				l.out.sep(" | ")
			}
			for li, line := range l.lines(cell) {
				if li > 0 {
					l.out.space()
				}
				l.line(line)
			}
		}
	}
	t.end = l.out.runes
}

// The structure tree.

// blockRoles are the elements whose content is a paragraph of its own.
var blockRoles = map[string]bool{
	"P": true, "H": true, "H1": true, "H2": true, "H3": true, "H4": true, "H5": true, "H6": true,
	"LI": true, "Lbl": true, "LBody": true, "Caption": true, "BlockQuote": true, "Note": true,
	"TOCI": true, "Title": true, "Code": true, "Formula": true, "Figure": true, "Aside": true,
	"FENote": true, "Index": true, "BibEntry": true, "Quote": true, "TD": true, "TH": true,
}

// treeAgree is the most a tree's order may disagree with the page's
// geometry, as a share of pairs of fragments in a different order, and
// treeCover the least share of the page's text the tree must hold.
const (
	treeAgree = 0.15
	treeCover = 0.9
)

// treeOrder orders the page's body by its structure tree, when the tree
// holds nearly all of the page's text and its order mostly agrees with the
// geometry's. Tables come from its Table, TR, TH and TD elements. Text the
// tree doesn't hold (what a file marks as not part of its content) stays
// where the geometry puts it.
func (l *layout) treeOrder() ([][]int, bool) {
	tags := l.in.tags
	leaf := map[int]int{}
	rank := map[int]int{}
	for i, t := range tags {
		if t.MCID >= 0 {
			if _, ok := leaf[t.MCID]; !ok {
				leaf[t.MCID] = i
				rank[t.MCID] = len(rank)
			}
		}
	}
	// The geometry's order, tables dissolved: the tree has its own.
	saved := slices.Clone(l.inTab)
	savedTables := l.tables
	for i := range l.inTab {
		l.inTab[i] = -1
	}
	l.tables = nil
	geo := l.flatten(l.geometry())
	restore := func() {
		copy(l.inTab, saved)
		l.tables = savedTables
	}
	total, held := 0, 0
	var ranks []int
	for _, i := range geo {
		f := l.frags[i]
		total += f.runes
		if r, ok := rank[f.mcid]; ok {
			held += f.runes
			ranks = append(ranks, r)
		}
	}
	if total == 0 || float64(held) < treeCover*float64(total) || inversions(ranks) > treeAgree {
		restore()
		return nil, false
	}
	// Each fragment's place: the tree's, and for text the tree doesn't hold,
	// just after what the geometry puts before it.
	type place struct {
		rank, geo int
	}
	pos := map[int]place{}
	prev := -1
	for g, i := range geo {
		if r, ok := rank[l.frags[i].mcid]; ok {
			prev = r
			pos[i] = place{r, g}
		} else {
			pos[i] = place{prev, g}
		}
	}
	order := slices.Clone(geo)
	sort.SliceStable(order, func(a, b int) bool {
		pa, pb := pos[order[a]], pos[order[b]]
		if pa.rank != pb.rank {
			return pa.rank < pb.rank
		}
		return pa.geo < pb.geo
	})
	ancestor := func(t int, roles ...string) int {
		for ; t >= 0; t = tags[t].Parent {
			if slices.Contains(roles, tags[t].Role) {
				return t
			}
		}
		return -1
	}
	// Tables.
	tableOf := map[int]int{}
	type cellKey struct{ table, row, cell int }
	cellsOf := map[int]map[[2]int][]int{}
	for _, i := range order {
		t, ok := leaf[l.frags[i].mcid]
		if !ok {
			continue
		}
		tb := ancestor(t, "Table")
		cell := ancestor(t, "TD", "TH")
		row := ancestor(t, "TR")
		if tb < 0 || cell < 0 || row < 0 {
			continue
		}
		if cellsOf[tb] == nil {
			cellsOf[tb] = map[[2]int][]int{}
		}
		cellsOf[tb][[2]int{row, cell}] = append(cellsOf[tb][[2]int{row, cell}], i)
		tableOf[i] = tb
	}
	tabIndex := map[int]int{}
	for _, tb := range sortedInts(cellsOf) {
		cells := cellsOf[tb]
		var keys [][2]int
		for k := range cells {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(a, b int) bool {
			if keys[a][0] != keys[b][0] {
				return keys[a][0] < keys[b][0]
			}
			return keys[a][1] < keys[b][1]
		})
		var t table
		var row []([]int)
		lastRow := -2
		for _, k := range keys {
			if k[0] != lastRow && lastRow != -2 {
				t.cells = append(t.cells, row)
				row = nil
			}
			lastRow = k[0]
			row = append(row, cells[k])
		}
		t.cells = append(t.cells, row)
		for _, r := range t.cells {
			t.cols = max(t.cols, len(r))
		}
		for ri := range t.cells {
			for len(t.cells[ri]) < t.cols {
				t.cells[ri] = append(t.cells[ri], nil)
			}
		}
		t.rows = len(t.cells)
		if t.rows < 1 || t.cols < 1 {
			continue
		}
		var all []int
		for _, r := range t.cells {
			for _, c := range r {
				all = append(all, c...)
			}
		}
		t.box = lineBox(l.frags, all)
		tabIndex[tb] = len(l.tables)
		l.addTable(t)
	}
	// Blocks: a run of fragments in one block element, a table, or a run of
	// text the tree doesn't hold.
	var blocks [][]int
	key := -2
	written := map[int]bool{}
	for _, i := range order {
		if tb, ok := tableOf[i]; ok {
			if ti := tabIndex[tb]; !written[ti] {
				written[ti] = true
				blocks = append(blocks, []int{-1 - ti})
			}
			key = -2
			continue
		}
		k := -1
		if t, ok := leaf[l.frags[i].mcid]; ok {
			if b := ancestor(t, blockRolesList...); b >= 0 {
				k = b
			} else {
				k = t
			}
		}
		if k != key || len(blocks) == 0 {
			blocks = append(blocks, nil)
			key = k
		}
		blocks[len(blocks)-1] = append(blocks[len(blocks)-1], i)
	}
	return blocks, true
}

var blockRolesList = func() []string {
	var out []string
	for r := range blockRoles {
		out = append(out, r)
	}
	slices.Sort(out)
	return out
}()

func sortedInts[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// flatten is the fragments of blocks in order, a table's cell by cell.
func (l *layout) flatten(blocks [][]int) []int {
	var out []int
	for _, b := range blocks {
		var frags []int
		for _, i := range b {
			if i >= 0 {
				frags = append(frags, i)
			}
		}
		for _, line := range l.lines(frags) {
			out = append(out, line...)
		}
	}
	return out
}

// inversions is the share of pairs of ranks out of order, by merge sort.
func inversions(r []int) float64 {
	n := len(r)
	if n < 2 {
		return 0
	}
	a := slices.Clone(r)
	tmp := make([]int, n)
	var count int64
	var sortCount func(lo, hi int)
	sortCount = func(lo, hi int) {
		if hi-lo < 2 {
			return
		}
		mid := (lo + hi) / 2
		sortCount(lo, mid)
		sortCount(mid, hi)
		i, j, k := lo, mid, lo
		for i < mid && j < hi {
			if a[i] <= a[j] {
				tmp[k] = a[i]
				i++
			} else {
				tmp[k] = a[j]
				count += int64(mid - i)
				j++
			}
			k++
		}
		for ; i < mid; i++ {
			tmp[k] = a[i]
			k++
		}
		for ; j < hi; j++ {
			tmp[k] = a[j]
			k++
		}
		copy(a[lo:hi], tmp[lo:hi])
	}
	sortCount(0, n)
	return float64(count) / (float64(n) * float64(n-1) / 2)
}
