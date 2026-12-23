package approvalview

import (
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Split is how a previewed table of cells too long for the dialog could be asked about
// instead: parts, in order, each of which Fits by itself, as words for the agent ("rows
// 1 to 3 of the sheet "Hours""). A part is as many whole rows as fit, or, of a row that
// doesn't fit alone, as many of its cells. tooLong names a cell that doesn't fit even
// by itself, for which there is no split; parts is then nil. Both are empty for a
// request that isn't such a table.
//
// It only words a refusal. Nothing here is asked or allowed: each part comes back as an
// edit of its own, previewed, measured and asked about like any other.
func Split(r event.ApprovalRequest, tainted bool) (parts []string, tooLong string) {
	if !Previewed(r) {
		return nil, ""
	}
	cells := r.Subject.Document.Cells
	rows, ok := cellRows(cells)
	if !ok {
		return nil, ""
	}
	fits := func(first, past int) bool {
		doc := *r.Subject.Document
		doc.Cells, doc.Changes = cells[first:past], past-first
		part := r
		part.Subject.Document = &doc
		return Fits(part, tainted)
	}
	for i := 0; i < len(rows); {
		j := i
		for j < len(rows) && rows[j].sheet == rows[i].sheet && fits(rows[i].first, rows[j].past) {
			j++
		}
		if j > i {
			parts = append(parts, rowWords(rows[i], rows[j-1]))
			i = j
			continue
		}
		for c := rows[i].first; c < rows[i].past; {
			d := c
			for d < rows[i].past && fits(c, d+1) {
				d++
			}
			if d == c {
				return nil, fmt.Sprintf("%s of the sheet %q", cells[c].Cell, cells[c].Sheet)
			}
			parts = append(parts, fmt.Sprintf("%s to %s of the sheet %q", cells[c].Cell, cells[d-1].Cell, cells[c].Sheet))
			c = d
		}
		i++
	}
	return parts, ""
}

func rowWords(first, last cellRow) string {
	if first.row == last.row {
		return fmt.Sprintf("row %s of the sheet %q", first.row, first.sheet)
	}
	return fmt.Sprintf("rows %s to %s of the sheet %q", first.row, last.row, first.sheet)
}
