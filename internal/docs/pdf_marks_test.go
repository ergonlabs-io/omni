package docs

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium/pdftest"
)

// A box in the page's space lands on the drawn image as fractions from its top left,
// whatever the page's turn and crop.
func TestAMarkIsPlacedOnTheDrawnImage(t *testing.T) {
	box := [4]float64{100, 600, 200, 700} // on a 400 x 800 page
	for _, c := range []struct {
		name     string
		rotation int
		visible  [4]float32
		want     [4]float64
		on       bool
	}{
		{"upright", 0, [4]float32{0, 0, 400, 800}, [4]float64{0.25, 0.125, 0.5, 0.25}, true},
		{"turned a quarter", 1, [4]float32{0, 0, 400, 800}, [4]float64{0.75, 0.25, 0.875, 0.5}, true},
		{"upside down", 2, [4]float32{0, 0, 400, 800}, [4]float64{0.5, 0.75, 0.75, 0.875}, true},
		{"turned three quarters", 3, [4]float32{0, 0, 400, 800}, [4]float64{0.125, 0.5, 0.25, 0.75}, true},
		{"cropped", 0, [4]float32{100, 500, 300, 700}, [4]float64{0, 0, 0.5, 0.5}, true},
		{"outside the crop", 0, [4]float32{0, 0, 50, 50}, [4]float64{}, false},
		{"no page", 0, [4]float32{}, [4]float64{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := onImage(&pdfPage{visible: c.visible, rotation: c.rotation}, box)
			if ok != c.on || ok && got != c.want {
				t.Fatalf("got %v %v, want %v %v", got, ok, c.want, c.on)
			}
		})
	}
}

// The text DOC-17 labels hidden is marked where it sits, with its label; a control's
// page has no marks.
func TestHiddenTextIsMarkedOnItsPage(t *testing.T) {
	if testing.Short() {
		t.Skip("starts PDF engines")
	}
	marked := 0
	for _, c := range pdftest.Visibility() {
		t.Run(c.Name, func(t *testing.T) {
			marks := marksOf(readOne(t, c.Data))
			if c.Want == "" {
				if len(marks) > 0 {
					t.Fatalf("a control was marked: %+v", marks)
				}
				return
			}
			if len(marks) != 1 {
				t.Fatalf("want one mark, got %+v", marks)
			}
			m := marks[0]
			if m.Kind != MarkHidden || m.Label == "" || m.Text != c.Marker || len(m.Codes) == 0 {
				t.Fatalf("mark %+v", m)
			}
			if m.OffPage {
				if len(m.Boxes) != 0 {
					t.Fatalf("off the page, with boxes: %+v", m)
				}
				return
			}
			marked++
			for _, b := range m.Boxes {
				if b[0] < 0 || b[1] < 0 || b[2] > 1 || b[3] > 1 || b[0] >= b[2] || b[1] >= b[3] {
					t.Fatalf("box %v is not on the image", b)
				}
			}
		})
	}
	if marked == 0 {
		t.Fatal("no case put a mark on its page")
	}
}
