package docs

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// These tests lay out pages made of characters directly, as the engine
// reports them: each glyph half its size wide, a space a generated character
// with no box, a line ended by a generated line break.

type tline struct {
	s       string
	x, y    float64
	size    float64
	mcid    int
	noBreak bool // the engine runs this line into the next one
}

func ln(s string, x, y float64) tline { return tline{s: s, x: x, y: y, size: 10, mcid: -1} }

func page(lines ...tline) []pdfium.Char {
	var out []pdfium.Char
	for _, l := range lines {
		x := l.x
		for _, r := range l.s {
			if r == ' ' {
				out = append(out, pdfium.Char{Unicode: ' ', Generated: true, MCID: -1})
				x += l.size / 2
				continue
			}
			w := l.size / 2
			out = append(out, pdfium.Char{Unicode: r, Size: float32(l.size), MCID: l.mcid,
				Box: [4]float32{float32(x), float32(l.y), float32(x + w*0.9), float32(l.y + l.size*0.7)}})
			x += w
		}
		if !l.noBreak {
			out = append(out, pdfium.Char{Unicode: '\r', Generated: true, MCID: -1}, pdfium.Char{Unicode: '\n', Generated: true, MCID: -1})
		}
	}
	return out
}

func lay(chars []pdfium.Char, objects ...pdfium.Object) pageLayout {
	return layoutPage(layoutInput{chars: chars, objects: objects, width: 612, height: 792})
}

// body is the layout's running text, without the page's furniture.
func (p pageLayout) body() string {
	r := []rune(p.text)
	for _, pt := range p.parts {
		if pt.Kind == partBody {
			return strings.Trim(string(r[pt.Start:pt.End]), "\n")
		}
	}
	return ""
}

func (p pageLayout) part(kind string) string {
	r := []rune(p.text)
	var out []string
	for _, pt := range p.parts {
		if pt.Kind == kind {
			out = append(out, strings.TrimSpace(string(r[pt.Start:pt.End])))
		}
	}
	return strings.Join(out, " + ")
}

func prose(side string, n int) string {
	return fmt.Sprintf("%s column line %02d says something", side, n)
}

func TestLayoutReadsColumnsInOrder(t *testing.T) {
	var lines []tline
	lines = append(lines, tline{s: "A Title Across Both Columns", x: 72, y: 720, size: 16, mcid: -1})
	for i := 1; i <= 10; i++ {
		y := 680 - float64(i)*12
		lines = append(lines, ln(prose("left", i), 72, y), ln(prose("right", i), 320, y))
	}
	lines = append(lines, ln("A closing note across the whole width of the page, under both columns", 72, 500))
	got := lay(page(lines...)).body()
	var want []string
	want = append(want, "A Title Across Both Columns")
	var left, right []string
	for i := 1; i <= 10; i++ {
		left, right = append(left, prose("left", i)), append(right, prose("right", i))
	}
	want = append(want, strings.Join(left, " "), strings.Join(right, " "), "A closing note across the whole width of the page, under both columns")
	if got != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", got)
	}
}

func TestLayoutLeavesWhatIsntAColumnInRows(t *testing.T) {
	// A heading run into its paragraph, a definition list and short
	// label-value pairs all have a gap down them; none is two columns.
	for name, lines := range map[string][]tline{
		"run-in heading": {ln("Select the project", 72, 600), ln("Run the verb to set the work and toolkit", 180, 600), ln("registry variables for it:", 72, 588)},
		"labels":         {ln("Name:", 72, 600), ln("Ada Lovelace", 200, 600), ln("Born:", 72, 588), ln("10 December 1815", 200, 588), ln("Field:", 72, 576), ln("Mathematics", 200, 576)},
	} {
		chars := page(lines...)
		got := lay(chars).body()
		var want []string
		for _, l := range lines {
			want = append(want, l.s)
		}
		if strings.Join(strings.Fields(got), " ") != strings.Join(strings.Fields(strings.Join(want, " ")), " ") {
			t.Fatalf("%s: got\n%s", name, got)
		}
	}
}

func TestLayoutFindsTables(t *testing.T) {
	rows := [][]string{{"Region", "Units", "Revenue"}, {"North", "1200", "5.4m"}, {"South", "950", "4.1m"}, {"East", "1310", "6.0m"}}
	xs := []float64{72, 200, 320}
	// Drawn a column at a time.
	var lines []tline
	for c := range xs {
		for r, row := range rows {
			lines = append(lines, ln(row[c], xs[c], 600-float64(r)*14))
		}
	}
	lines = append(lines, ln("The figures above are for the whole of last year.", 72, 520))
	p := lay(page(lines...))
	want := "Region | Units | Revenue\nNorth | 1200 | 5.4m\nSouth | 950 | 4.1m\nEast | 1310 | 6.0m\nThe figures above are for the whole of last year."
	if p.body() != want || p.part(partTable) == "" {
		t.Fatalf("aligned: got\n%s\nparts %+v", p.body(), p.parts)
	}
	for _, pt := range p.parts {
		if pt.Kind == partTable && (pt.Rows != 4 || pt.Cols != 3) {
			t.Fatalf("table part %+v", pt)
		}
	}
	// Two columns with rules: the header rule and the rules above and below.
	two := [][]string{{"Setting", "Default"}, {"timeout", "30 seconds"}, {"retries", "three"}}
	lines = nil
	for c, x := range []float64{72, 250} {
		for r, row := range two {
			lines = append(lines, ln(row[c], x, 600-float64(r)*14))
		}
	}
	rule := func(y float64) pdfium.Object {
		return pdfium.Object{Kind: pdfium.PathObject, Box: [4]float32{66, float32(y), 400, float32(y) + 0.5}}
	}
	p = lay(page(lines...), rule(614), rule(596), rule(566))
	if p.body() != "Setting | Default\ntimeout | 30 seconds\nretries | three" {
		t.Fatalf("ruled: got\n%s", p.body())
	}
	// A code listing with its lines numbered isn't a table, nor is prose
	// between two framed listings part of one.
	lines = nil
	code := []string{"func main() {", "x := load()", "fmt.Println(x)", "}"}
	for i, c := range code {
		indent := 0.0
		if i == 1 || i == 2 {
			indent = 20
		}
		lines = append(lines, ln(fmt.Sprint(i+1), 72, 600-float64(i)*12), ln(c, 100+indent, 600-float64(i)*12))
	}
	p = lay(page(lines...))
	if p.part(partTable) != "" || !strings.Contains(p.body(), "1 func main() {\n2 x := load()") {
		t.Fatalf("listing: got\n%s\nparts %+v", p.body(), p.parts)
	}
}

func TestLayoutJoinsLinesIntoParagraphs(t *testing.T) {
	chars := page(
		ln("The engine reads each line on its own, and a person reads infor-", 72, 600),
		ln("mation across them as one paragraph, with a word that is Well-", 72, 588),
		ln("Known word kept whole and the last line short.", 72, 576),
		ln("A new paragraph starts indented after a short line, and goes on", 90, 556),
		ln("until it ends with a line of its own.", 72, 544),
	)
	// PDFium marks a hyphen it judged to break a word as U+0002.
	for i := range chars {
		if chars[i].Unicode == '-' && i > 0 && chars[i-1].Unicode == 'o' {
			chars[i].Unicode = 2
		}
	}
	want := "The engine reads each line on its own, and a person reads information across them as one paragraph, with a word that is Well- Known word kept whole and the last line short.\n" +
		"A new paragraph starts indented after a short line, and goes on until it ends with a line of its own."
	if got := lay(chars).body(); got != want {
		t.Fatalf("got\n%s", got)
	}
	// Bullets and numbers start items; an item's own lines are joined.
	chars = page(
		ln("• first point of the list, which goes on to a", 72, 600), ln("second line under its words", 82, 588),
		ln("• second point", 72, 576), ln("1. a numbered point", 72, 564),
	)
	if got := lay(chars).body(); got != "• first point of the list, which goes on to a second line under its words\n• second point\n1. a numbered point" {
		t.Fatalf("list: got\n%s", got)
	}
}

func TestLayoutSetsFurnitureApart(t *testing.T) {
	body := []tline{ln("The body of the page starts here and runs on for a while", 72, 650), ln("and ends here at the second line of its paragraph text.", 72, 638)}
	lines := append([]tline{ln("Annual Report 2025", 72, 760)}, body...)
	lines = append(lines, ln("Page 4 of 12", 280, 30))
	chars := page(lines...)
	// Short, set apart and no larger than the text: a running header even
	// read alone. The page number is one by its form.
	p := lay(chars)
	if p.part(partPageNum) != "Page 4 of 12" || p.part(partHeader) != "Annual Report 2025" || strings.Contains(p.body(), "Annual") ||
		!strings.HasSuffix(p.text, "Annual Report 2025\nPage 4 of 12") {
		t.Fatalf("alone: %q parts %+v", p.text, p.parts)
	}
	// A title is larger than the text, and stays in it.
	title := append([]tline{{s: "A Report on the Year", x: 72, y: 740, size: 20, mcid: -1}}, body...)
	if p := lay(page(title...)); p.part(partHeader) != "" || !strings.HasPrefix(p.body(), "A Report on the Year\n") {
		t.Fatalf("title: %q parts %+v", p.text, p.parts)
	}
	// Two lines close together at the top, too long to pass as furniture
	// by their look alone, are a running header when another page has them.
	long := "Proceedings of the Generated Conference on Layout, held in a city of no importance, volume twelve and a half, with a supplement"
	lines = append([]tline{ln(long, 72, 760)}, body...)
	chars = page(lines...)
	if p := lay(chars); p.part(partHeader) != "" {
		t.Fatalf("long, alone: %+v", p.parts)
	}
	in := layoutInput{chars: chars, width: 612, height: 792, seen: func(m marginLine) bool { return m == marginLine{key: marginKey(long), top: true} }}
	if p := layoutPage(in); p.part(partHeader) != long || strings.Contains(p.body(), "Proceedings") {
		t.Fatalf("long, seen: %q parts %+v", p.text, p.parts)
	}
	for _, s := range []string{"12", "- 3 -", "iv", "Page 7", "p. 9", "3 / 10", "Seite 2 von 5"} {
		if !pageNumber.MatchString(s) {
			t.Errorf("%q isn't a page number", s)
		}
	}
	for _, s := range []string{"Chapter 2", "2024 results", "Total 12"} {
		if pageNumber.MatchString(s) {
			t.Errorf("%q is a page number", s)
		}
	}
}

// Every character the page has is in the text once, where at says, drawn or
// not; only layout's own spaces, breaks and bars have no character.
func TestLayoutKeepsEveryCharacter(t *testing.T) {
	var lines []tline
	for i := 1; i <= 8; i++ {
		y := 680 - float64(i)*12
		lines = append(lines, ln(prose("left", i), 72, y), ln(prose("right", i), 320, y))
	}
	lines = append(lines, ln("Item", 72, 500), ln("Qty", 200, 500), ln("Cost", 320, 500), ln("nails", 72, 486), ln("40", 200, 486), ln("2.00", 320, 486),
		ln("screws", 72, 472), ln("25", 200, 472), ln("3.50", 320, 472), ln("- 7 -", 290, 30))
	chars := page(lines...)
	// A character with no size at all, as hidden text might be.
	chars = slices.Insert(chars, 5, pdfium.Char{Unicode: 'Z', MCID: -1})
	p := lay(chars)
	if n := len([]rune(p.text)); n != len(p.at) {
		t.Fatalf("%d runes, %d indexes", n, len(p.at))
	}
	seen := map[int]bool{}
	for i, r := range []rune(p.text) {
		k := p.at[i]
		if k < 0 {
			if !unicode.IsSpace(r) && r != '|' {
				t.Fatalf("rune %q at %d has no character", r, i)
			}
			continue
		}
		if seen[k] || chars[k].Unicode != r && !chars[k].Generated {
			t.Fatalf("rune %q at %d is character %d %q, seen %v", r, i, k, chars[k].Unicode, seen[k])
		}
		seen[k] = true
	}
	for k, c := range chars {
		if !c.Generated && !seen[k] {
			t.Fatalf("character %d %q isn't in the text", k, c.Unicode)
		}
	}
}

func TestLayoutTrustsATreeOnlyWhereItAgrees(t *testing.T) {
	// Two columns, each line its own marked content, tagged P by P.
	mk := func(order func(left, right []int) []int) ([]pdfium.Char, []pdfium.Tag) {
		var lines []tline
		var left, right []int
		for i := 1; i <= 8; i++ {
			y := 680 - float64(i)*12
			l, r := ln(prose("left", i), 72, y), ln(prose("right", i), 320, y)
			l.mcid, r.mcid = 2*i-2, 2*i-1
			left, right = append(left, l.mcid), append(right, r.mcid)
			lines = append(lines, l, r)
		}
		tags := []pdfium.Tag{{Role: "Document", Parent: -1, MCID: -1}}
		for _, m := range order(left, right) {
			tags = append(tags, pdfium.Tag{Role: "P", Parent: 0, MCID: -1}, pdfium.Tag{Parent: len(tags), MCID: m})
		}
		return page(lines...), tags
	}
	run := func(chars []pdfium.Char, tags []pdfium.Tag) pageLayout {
		return layoutPage(layoutInput{chars: chars, tags: tags, width: 612, height: 792})
	}
	// The tree's order is the columns', but it puts the right column's
	// third line before its second: a small disagreement, so the tree wins.
	chars, tags := mk(func(l, r []int) []int {
		r[1], r[2] = r[2], r[1]
		return append(l, r...)
	})
	p := run(chars, tags)
	if !p.tree || !strings.Contains(p.body(), prose("right", 3)+"\n"+prose("right", 2)) {
		t.Fatalf("agreeing tree: tree %v\n%s", p.tree, p.body())
	}
	// Row by row across the gutter: the geometry contradicts it.
	chars, tags = mk(func(l, r []int) []int {
		var out []int
		for i := range l {
			out = append(out, l[i], r[i])
		}
		return out
	})
	p = run(chars, tags)
	if p.tree || !strings.Contains(p.body(), prose("left", 8)+"\n"+prose("right", 1)) {
		t.Fatalf("contradicted tree: tree %v\n%s", p.tree, p.body())
	}
	// A table the tree gives, by its rows and cells.
	var lines []tline
	cells := [][]string{{"Key", "Value"}, {"alpha", "one"}, {"beta", "two"}}
	tags = []pdfium.Tag{{Role: "Table", Parent: -1, MCID: -1}}
	m := 0
	for r, row := range cells {
		tr := len(tags)
		tags = append(tags, pdfium.Tag{Role: "TR", Parent: 0, MCID: -1})
		for c, cell := range row {
			td := len(tags)
			tags = append(tags, pdfium.Tag{Role: "TD", Parent: tr, MCID: -1}, pdfium.Tag{Parent: td, MCID: m})
			l := ln(cell, 72+float64(c)*150, 600-float64(r)*14)
			l.mcid = m
			lines = append(lines, l)
			m++
		}
	}
	p = run(page(lines...), tags)
	if !p.tree || p.body() != "Key | Value\nalpha | one\nbeta | two" {
		t.Fatalf("tree table: tree %v\n%s", p.tree, p.body())
	}
}

// A page of more fragments than layout works on is read in the engine's
// order, and a dense page is laid out quickly.
func TestLayoutIsBounded(t *testing.T) {
	var lines []tline
	for i := range maxFrags + 1 {
		lines = append(lines, tline{s: "x", x: float64(i%600) * 1.01, y: float64(i / 600), size: 0.4, mcid: -1, noBreak: true})
	}
	chars := page(lines...)
	text, _ := pdfText(chars)
	if p := lay(chars); p.text != text || len(p.parts) != 0 {
		t.Fatal("an oversized page wasn't read in the engine's order")
	}
	// A dense page: three columns of 80 lines of words.
	lines = nil
	for i := range 80 {
		for c := range 3 {
			lines = append(lines, tline{s: "dense words of a column, line by line", x: 36 + float64(c)*190, y: 760 - float64(i)*9, size: 7, mcid: -1})
		}
	}
	chars = page(lines...)
	start := time.Now()
	p := lay(chars)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("a dense page took %v", d)
	}
	if strings.Count(p.body(), "\n") != 2 {
		t.Fatalf("three columns came out as\n%.300s", p.body())
	}
}
