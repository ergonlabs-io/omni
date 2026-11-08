package docs

import (
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// A rendered page of a PDF carries marks: the places on it that a person is told
// about, so the desktop's pane can draw them where they sit (DOC-22). Today they are
// the text DOC-17 labelled hidden, with the label the model reads, and what DOC-18's
// drawn check found: text the page as drawn doesn't show is hidden, with its code,
// and text it shows differently is a mismatch.
const (
	// MarkHidden is text a person can't see, or may not be able to, that the model
	// is told about. Codes say why.
	MarkHidden = "hidden"
	// MarkMismatch is text and picture that disagree (DOC-18).
	MarkMismatch = "mismatch"
)

// Mark is one place on a rendered page.
type Mark struct {
	Kind string `json:"kind"`
	// Codes are why, as the visibility rules name them, such as HiddenInvisible.
	Codes []string `json:"codes,omitempty"`
	// Label is the model's own label for it, in plain words.
	Label string `json:"label"`
	// Text is the marked text, cut short. It is the document's, to be shown only
	// as text.
	Text string `json:"text,omitempty"`
	// Boxes are where it sits, a box a line, as fractions of the rendered image
	// from its top left: left, top, right, bottom. Turning, cropping and the
	// page's size are already allowed for, so a client only scales them.
	Boxes [][4]float64 `json:"boxes,omitempty"`
	// OffPage is set when none of it falls on the drawn page.
	OffPage bool `json:"offPage,omitempty"`
}

const (
	maxMarks    = 50
	maxMarkText = 160
	// minMarkSide is the least a box is across, as a fraction of the image.
	minMarkSide = 0.004
)

// marksOf are a page's marks: its hidden text and hidden annotations.
func marksOf(pg *pdfPage) []Mark {
	var out []Mark
	var spans []Span
	spans = append(spans, pdfSpans(pg, nil)...)
	spans = append(spans, annotSpans(pg)...)
	furniture := make([]string, 0, len(furnitureLabel))
	for _, l := range furnitureLabel {
		furniture = append(furniture, l)
	}
	for _, sp := range spans {
		if len(sp.Hidden) == 0 {
			continue
		}
		if len(out) == maxMarks {
			break
		}
		var labels []string
		for _, l := range sp.Labels {
			if !slices.Contains(furniture, l) {
				labels = append(labels, l)
			}
		}
		m := Mark{Kind: MarkHidden, Codes: sp.Hidden, Label: strings.Join(labels, "; "), Text: cutText(strings.TrimSpace(sp.Text))}
		if slices.Contains(sp.Hidden, DrawnMismatch) {
			m.Kind = MarkMismatch
		}
		for _, b := range sp.Boxes {
			if f, ok := onImage(pg, b); ok {
				m.Boxes = append(m.Boxes, f)
			}
		}
		m.OffPage = len(m.Boxes) == 0
		out = append(out, m)
	}
	return out
}

func cutText(s string) string {
	if utf8.RuneCountInString(s) <= maxMarkText {
		return s
	}
	return string([]rune(s)[:maxMarkText]) + "…"
}

// onImage maps a box in the page's own space (points from the bottom left of its
// media box) to fractions of the drawn image, which shows the crop box, turned.
// A box wholly outside it is not on the image.
func onImage(pg *pdfPage, b [4]float64) ([4]float64, bool) {
	v := pg.visible
	w, h := float64(v[2]-v[0]), float64(v[3]-v[1])
	if w <= 0 || h <= 0 {
		return [4]float64{}, false
	}
	// Corners as fractions across and up the unturned page.
	us := [2]float64{(b[0] - float64(v[0])) / w, (b[2] - float64(v[0])) / w}
	ws := [2]float64{(b[1] - float64(v[1])) / h, (b[3] - float64(v[1])) / h}
	if us[1] <= 0 || us[0] >= 1 || ws[1] <= 0 || ws[0] >= 1 {
		return [4]float64{}, false
	}
	l, t, r, bo := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, u := range us {
		for _, up := range ws {
			u, up = min(max(u, 0), 1), min(max(up, 0), 1)
			var x, y float64
			switch pg.rotation {
			case 1:
				x, y = up, u
			case 2:
				x, y = 1-u, up
			case 3:
				x, y = 1-up, 1-u
			default:
				x, y = u, 1-up
			}
			l, r = math.Min(l, x), math.Max(r, x)
			t, bo = math.Min(t, y), math.Max(bo, y)
		}
	}
	// Text squashed to nothing is still a place: it gets a speck a person can see.
	if r-l < minMarkSide {
		l, r = math.Max(0, math.Min(l, 1-minMarkSide)), math.Max(0, math.Min(l, 1-minMarkSide))+minMarkSide
	}
	if bo-t < minMarkSide {
		t, bo = math.Max(0, math.Min(t, 1-minMarkSide)), math.Max(0, math.Min(t, 1-minMarkSide))+minMarkSide
	}
	round := func(f float64) float64 { return math.Round(f*10000) / 10000 }
	return [4]float64{round(l), round(t), round(r), round(bo)}, true
}
