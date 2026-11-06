package docs

import (
	"fmt"
	"strings"
)

// A diff compares two documents' views item by item: paragraphs, rows, shapes,
// comments and notes. Items are matched by what they say, not by their anchors,
// since inserting a paragraph renumbers every one after it. Each side's anchors
// are shown, so a change can be found in either document.

// maxDiffCells bounds the comparison's table: items before times items after.
const maxDiffCells = 4 << 20

// maxDiffLines bounds what a diff prints.
const maxDiffLines = 2000

// ViewDiff is what changed between two views.
type ViewDiff struct {
	Before string `json:"before"`
	After  string `json:"after"`
	// Hunks are runs of changed items, each with an item of context either side.
	Hunks []Hunk `json:"hunks"`
	// Header lines say what changed in the content a view lists first: links,
	// macros and how much is hidden.
	Header                []string `json:"header,omitempty"`
	beforeHash, afterHash string
	truncated             bool
}

// Hunk is a run of lines: " " for context, "-" for the first document's, "+" for
// the second's.
type Hunk struct {
	Lines []DiffLine `json:"lines"`
}

type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

func diffViews(beforeName, afterName string, a, b *View) (*ViewDiff, error) {
	if len(a.Items)*len(b.Items) > maxDiffCells {
		return nil, errorf(Limit, "These documents are too long to compare item by item (%d and %d items).", len(a.Items), len(b.Items))
	}
	d := &ViewDiff{Before: beforeName, After: afterName, beforeHash: a.Hash, afterHash: b.Hash}
	if a.Labelled != b.Labelled {
		d.Header = append(d.Header, fmt.Sprintf("items holding hidden text: %d before, %d after", a.Labelled, b.Labelled))
	}
	key := func(it ViewItem) string {
		r := renderItem(it)
		if i := strings.IndexByte(r, ' '); i >= 0 && strings.HasPrefix(r, it.Anchor) {
			return it.Kind + "\x00" + r[i:]
		}
		return it.Kind + "\x00" + r
	}
	ka := make([]string, len(a.Items))
	for i, it := range a.Items {
		ka[i] = key(it)
	}
	kb := make([]string, len(b.Items))
	for i, it := range b.Items {
		kb[i] = key(it)
	}
	ops := lcsOps(ka, kb)
	// ops is a script of '=' '-' '+', each with its index on its side. A hunk is
	// a run of changes no more than two items of context apart.
	const context = 1
	var changes []int
	for k, o := range ops {
		if o.op != '=' {
			changes = append(changes, k)
		}
	}
	lines := 0
	for c := 0; c < len(changes); {
		start, last := max(0, changes[c]-context), changes[c]
		for c++; c < len(changes) && changes[c]-last <= 2*context+1; c++ {
			last = changes[c]
		}
		end := min(len(ops), last+context+1)
		var h Hunk
		for _, o := range ops[start:end] {
			if lines == maxDiffLines {
				d.truncated = true
				break
			}
			switch o.op {
			case '=':
				h.Lines = append(h.Lines, DiffLine{Op: " ", Text: renderItem(b.Items[o.j])})
			case '-':
				h.Lines = append(h.Lines, DiffLine{Op: "-", Text: renderItem(a.Items[o.i])})
			case '+':
				h.Lines = append(h.Lines, DiffLine{Op: "+", Text: renderItem(b.Items[o.j])})
			}
			lines++
		}
		d.Hunks = append(d.Hunks, h)
		if d.truncated {
			break
		}
	}
	return d, nil
}

func (d *ViewDiff) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s %s\n+++ %s %s\n", quote(d.Before, 120), d.beforeHash, quote(d.After, 120), d.afterHash)
	for _, h := range d.Header {
		b.WriteString("! " + h + "\n")
	}
	if len(d.Hunks) == 0 {
		b.WriteString("Their views are the same.\n")
		return b.String()
	}
	for _, h := range d.Hunks {
		b.WriteString("@@\n")
		for _, l := range h.Lines {
			b.WriteString(l.Op + " " + strings.ReplaceAll(l.Text, "\n", "\n"+l.Op+" ") + "\n")
		}
	}
	if d.truncated {
		fmt.Fprintf(&b, "The diff was cut at %d lines.\n", maxDiffLines)
	}
	return b.String()
}

type editOp struct {
	op   byte
	i, j int
}

// lcsOps is a shortest edit script from a to b, by longest common subsequence,
// with the common head and tail taken off first.
func lcsOps(a, b []string) []editOp {
	var head []editOp
	for len(head) < len(a) && len(head) < len(b) && a[len(head)] == b[len(head)] {
		head = append(head, editOp{'=', len(head), len(head)})
	}
	p := len(head)
	tail := 0
	for tail < len(a)-p && tail < len(b)-p && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	ma, mb := a[p:len(a)-tail], b[p:len(b)-tail]
	n, m := len(ma), len(mb)
	// l[i][j] is the LCS of ma[i:] and mb[j:].
	l := make([][]int32, n+1)
	for i := range l {
		l[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if ma[i] == mb[j] {
				l[i][j] = l[i+1][j+1] + 1
			} else {
				l[i][j] = max(l[i+1][j], l[i][j+1])
			}
		}
	}
	ops := head
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && ma[i] == mb[j]:
			ops = append(ops, editOp{'=', p + i, p + j})
			i++
			j++
		case i < n && (j == m || l[i+1][j] >= l[i][j+1]):
			ops = append(ops, editOp{'-', p + i, p + j})
			i++
		default:
			ops = append(ops, editOp{'+', p + i, p + j})
			j++
		}
	}
	for k := 0; k < tail; k++ {
		ops = append(ops, editOp{'=', len(a) - tail + k, len(b) - tail + k})
	}
	return ops
}
