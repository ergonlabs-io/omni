package pdftest

import (
	"fmt"
	"strings"
)

// The files here are for reading order: pages whose content streams draw
// their text in an order other than a person reads it.

// ColumnLine is line i (from 1) of a column of Columns' page p, as a person
// reads it; side is "left" or "right".
func ColumnLine(side string, p, i int) string {
	return fmt.Sprintf("%s column line %02d of page %d reads on", side, i, p)
}

// columnRows is how many lines each column of Columns has.
const columnRows = 12

// Columns is a document of n pages, each with a running header, a page
// number at its foot and two columns of prose, the first page with a title
// across both. Each page draws its text a row at a time across both columns,
// the header and page number last, so the stream's order is not the
// reading order. Tagged, the file has a structure tree: one P a column line,
// in reading order, and the header and page number marked as artifacts;
// lying, the tree's order is the stream's, row by row, which the page's
// geometry contradicts.
func Columns(n int, tagged, lying bool) []byte {
	w := &Writer{}
	font := w.Add(helv)
	// Objects: font, then per page a content stream and a page, then the
	// pages node, the tree's elements, the tree root and the catalog.
	pagesID := 1 + 2*n + 1
	var kids []string
	type mark struct {
		page, mcid int
		text       string
	}
	var marks [][]mark // per page, in reading order
	for p := 1; p <= n; p++ {
		var b strings.Builder
		var pm []mark
		mcid := 0
		put := func(text string, x, y, size float64) {
			if tagged {
				fmt.Fprintf(&b, "/P << /MCID %d >> BDC ", mcid)
				pm = append(pm, mark{p, mcid, text})
				mcid++
			}
			b.WriteString(Text(text, x, y, size, ""))
			if tagged {
				b.WriteString("EMC\n")
			}
		}
		top := 700.0
		if p == 1 {
			put("A Study of Column Order", 72, 730, 16)
			top = 690
		}
		for i := 1; i <= columnRows; i++ {
			y := top - float64(i-1)*12
			put(ColumnLine("left", p, i), 72, y, 10)
			put(ColumnLine("right", p, i), 320, y, 10)
		}
		art := func(text string, x, y float64) {
			if tagged {
				b.WriteString("/Artifact BMC ")
			}
			b.WriteString(Text(text, x, y, 8, ""))
			if tagged {
				b.WriteString("EMC\n")
			}
		}
		art("Journal of Generated Layouts, Volume 1", 72, 770)
		art(fmt.Sprintf("- %d -", p), 296, 30)
		cs := w.AddStream([]byte(b.String()), "", false)
		extra := ""
		if tagged {
			extra = fmt.Sprintf(" /StructParents %d", p-1)
		}
		pg := w.Add(fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R%s >>", pagesID, font, cs, extra))
		kids = append(kids, fmt.Sprintf("%d 0 R", pg))
		if !lying && tagged {
			// Reading order: the title, the left column, then the right.
			var title, left, right []mark
			for _, m := range pm {
				switch {
				case strings.HasPrefix(m.text, "left"):
					left = append(left, m)
				case strings.HasPrefix(m.text, "right"):
					right = append(right, m)
				default:
					title = append(title, m)
				}
			}
			pm = append(append(title, left...), right...)
		}
		marks = append(marks, pm)
	}
	pagesObj := w.Add(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n))
	catalog := ""
	if tagged {
		// Elements are numbered from here: a Document, then a P a mark,
		// then the root.
		doc := len(w.objs) + 1
		count := 0
		for _, pm := range marks {
			count += len(pm)
		}
		root := doc + 1 + count
		parents := make([][]string, n) // per page, by MCID
		for p, pm := range marks {
			parents[p] = make([]string, len(pm))
		}
		w.Add(fmt.Sprintf("<< /Type /StructElem /S /Document /P %d 0 R /K [%s] >>", root, refs(doc+1, count)))
		for p, pm := range marks {
			for _, m := range pm {
				id := w.Add(fmt.Sprintf("<< /Type /StructElem /S /P /P %d 0 R /Pg %s /K %d >>", doc, kids[p], m.mcid))
				parents[p][m.mcid] = fmt.Sprintf("%d 0 R", id)
			}
		}
		var nums []string
		for p := range parents {
			nums = append(nums, fmt.Sprintf("%d [%s]", p, strings.Join(parents[p], " ")))
		}
		w.Add(fmt.Sprintf("<< /Type /StructTreeRoot /K [%d 0 R] /ParentTree << /Nums [%s] >> /ParentTreeNextKey %d >>", doc, strings.Join(nums, " "), n))
		catalog = fmt.Sprintf("/MarkInfo << /Marked true >> /StructTreeRoot %d 0 R", root)
	}
	cat := w.Add(fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R %s >>", pagesObj, catalog))
	return w.Build(cat, false, "")
}

func refs(first, n int) string {
	var s []string
	for i := range n {
		s = append(s, fmt.Sprintf("%d 0 R", first+i))
	}
	return strings.Join(s, " ")
}

// TableRows are RuledTable's rows, as a person reads them.
var TableRows = [][]string{
	{"Item", "Quantity", "Price"},
	{"apples", "3", "1.20"},
	{"pears", "12", "4.80"},
	{"plums", "7", "2.10"},
}

// RuledTable is a page with a table of TableRows ruled above, below and
// under its header, its cells drawn a column at a time, then a paragraph
// below it.
func RuledTable() []byte {
	var b strings.Builder
	xs := []float64{72, 200, 320}
	ys := []float64{688, 668, 654, 640}
	for c := range xs {
		for r, row := range TableRows {
			b.WriteString(Text(row[c], xs[c], ys[r], 10, ""))
		}
	}
	for _, y := range []float64{702, 682, 632} {
		fmt.Fprintf(&b, "%g %g %g %g re f\n", 66.0, y, 340.0, 0.6)
	}
	b.WriteString(Text("The table above lists three kinds of fruit and their prices.", 72, 600, 10, ""))
	return Page(b.String(), "")
}
