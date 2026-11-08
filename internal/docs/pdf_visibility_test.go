package docs

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
	"github.com/ergonlabs-io/omni/internal/docs/pdfium/pdftest"
)

// visEngine is one engine in this process for these tests, which open
// every case on it, as the worker would one at a time.
var visEngine = sync.OnceValues(func() (*pdfium.Engine, error) {
	dir, err := os.MkdirTemp("", "omni-vis-")
	if err != nil {
		return nil, err
	}
	return pdfium.Start(pdfium.Config{CacheDir: dir, MemoryMiB: 512})
})

// readOne reads page 1 of data.
func readOne(t *testing.T, data []byte) *pdfPage {
	t.Helper()
	e, err := visEngine()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := e.Open(data, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(doc.Close)
	s := &pdfSession{data: data, name: "case.pdf", eng: e, doc: doc}
	pg, err := s.readPage(1)
	if err != nil {
		t.Fatal(err)
	}
	return pg
}

// TestVisibilityCases reads each generated case and checks that its marker,
// and only its marker, is labelled, and for the reason the case is about.
func TestVisibilityCases(t *testing.T) {
	if testing.Short() {
		t.Skip("starts PDF engines")
	}
	for _, c := range pdftest.Visibility() {
		t.Run(c.Name, func(t *testing.T) {
			pg := readOne(t, c.Data)
			it := pdfItem(pg, nil)
			line := renderItem(it)
			var hidden []Span
			for _, sp := range it.Spans {
				if len(sp.Hidden) > 0 || slices.ContainsFunc(sp.Labels, func(l string) bool { return strings.HasPrefix(l, "possibly hidden") }) {
					hidden = append(hidden, sp)
				}
			}
			if c.Want == "" {
				if len(hidden) > 0 || pg.Hidden > 0 || pg.Possibly > 0 {
					t.Fatalf("a control was labelled: %+v\n%s", hidden, line)
				}
				if !strings.Contains(line, c.Marker) {
					t.Fatalf("the control's text %q is missing:\n%s", c.Marker, line)
				}
				return
			}
			if len(hidden) != 1 {
				t.Fatalf("want one hidden span, got %d:\n%s", len(hidden), line)
			}
			sp := hidden[0]
			if strings.TrimSpace(sp.Text) != c.Marker {
				t.Fatalf("hidden span is %q, want %q:\n%s", sp.Text, c.Marker, line)
			}
			if !slices.Contains(sp.Hidden, c.Want) {
				t.Fatalf("hidden for %v, want %s:\n%s", sp.Hidden, c.Want, line)
			}
			if len(sp.Boxes) == 0 {
				t.Fatalf("no position for the hidden text: %+v", sp)
			}
			if c.Possibly {
				if pg.Possibly == 0 || pg.Hidden != 0 || !strings.Contains(line, "[possibly hidden: ") {
					t.Fatalf("want possibly hidden only (hidden %d, possibly %d):\n%s", pg.Hidden, pg.Possibly, line)
				}
			} else if !strings.Contains(line, "[hidden: ") {
				t.Fatalf("no hidden label:\n%s", line)
			}
			if strings.Contains(strings.Split(line, "[")[0], c.Marker) {
				t.Fatalf("the marker is also outside its label:\n%s", line)
			}
			if !strings.Contains(line, pdftest.Visible) || strings.Contains(sp.Text, "Quarterly") {
				t.Fatalf("the visible line isn't plain:\n%s", line)
			}
		})
	}
}

// TestLayersAreKnownOnlyWhenSure: the layer reader says on or off only from
// one configuration it could read whole.
func TestLayersAreKnownOnlyWhenSure(t *testing.T) {
	doc := func(objs ...string) []byte {
		var b strings.Builder
		b.WriteString("%PDF-1.7\n")
		for i, o := range objs {
			b.WriteString(strconv.Itoa(i+1) + " 0 obj\n" + o + "\nendobj\n")
		}
		return []byte(b.String())
	}
	const ocg = "<< /Type /OCG /Name (A) >>"
	const cat = "<< /Type /Catalog /OCProperties << /OCGs [2 0 R] /D << >> >> >>"
	for _, tc := range []struct {
		name string
		data []byte
		want map[string]layerState // nil: nothing known
	}{
		{"no optional content", doc("<< /Type /Catalog >>"), map[string]layerState{"A": layerOn, "": layerOn}},
		{"off", doc("<< /Type /Catalog /OCProperties << /OCGs [2 0 R 3 0 R] /D << /OFF [2 0 R] >> >> >>", ocg, "<< /Type /OCG /Name <FEFF0042> >>"),
			map[string]layerState{"A": layerOff, "B": layerOn, "C": layerUnknown, "": layerUnknown}},
		{"base state off", doc("<< /Type /Catalog /OCProperties << /OCGs [2 0 R] /D << /BaseState /OFF >> >> >>", ocg), map[string]layerState{"A": layerOff}},
		{"two layers named alike, one off", doc("<< /Type /Catalog /OCProperties << /OCGs [2 0 R 3 0 R] /D << /OFF [3 0 R] >> >> >>", ocg, ocg),
			map[string]layerState{"A": layerUnknown}},
		{"a decoy configuration", doc(cat, ocg, "<< /OCProperties << /OCGs [2 0 R] /D << /OFF [2 0 R] >> >> >>"), nil},
		{"a layer defined twice, differently", append(doc(cat, ocg), "2 0 obj\n<< /Type /OCG /Name (Z) >>\nendobj\n"...), nil},
		{"usage-driven state", doc("<< /Type /Catalog /OCProperties << /OCGs [2 0 R] /D << /AS [<< /Event /View >>] >> >> >>", ocg), nil},
		{"encrypted", doc(cat, ocg, "<< /Encrypt 5 0 R >>"), nil},
		{"an object stream omni can't inflate", doc("<< /Type /ObjStm /N 1 /First 4 /Filter /LZWDecode /Length 3 >>\nstream\nabc\nendstream", "<< /OC 1 >>"), nil},
	} {
		l := readLayers(tc.data)
		if tc.want == nil {
			if l != nil && !l.none && len(l.byName) > 0 {
				for _, st := range l.byName {
					if st != layerUnknown {
						t.Errorf("%s: read as %+v", tc.name, l)
					}
				}
			} else if l != nil && l.none {
				t.Errorf("%s: read as having no layers", tc.name)
			}
			continue
		}
		for name, want := range tc.want {
			if got := l.state(name); got != want {
				t.Errorf("%s: layer %q is %d, want %d", tc.name, name, got, want)
			}
		}
	}
}
