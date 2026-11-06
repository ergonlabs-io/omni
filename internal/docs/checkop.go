package docs

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// OpInspect looks a document over, for `omni doc check`: that the engine opens it,
// what it holds that acts or hides, and, for a workbook, whether every formula has
// a cached value and whether the engine calculates the same value. It changes
// nothing. The post-edit guard is a fuller check than this, run by the daemon on
// every Office file a turn changes; this is what an agent can ask for itself.
const OpInspect Op = "inspect"

// maxChecked bounds how many formulas a check recalculates.
const maxChecked = 2000

// Inspection is what a check found.
type Inspection struct {
	// Opens says the engine opened the document; Unchecked says why that wasn't
	// tried.
	Opens     bool   `json:"opens"`
	Unchecked string `json:"unchecked,omitempty"`
	// Labelled is how many of the view's items hold text a person wouldn't see.
	Labelled int `json:"labelled"`
	// Formulas is how many formula cells the workbook has, Uncached those with no
	// cached value and Disagree those whose cached value the engine calculates
	// differently, up to a bound.
	Formulas    int        `json:"formulas,omitempty"`
	Recomputed  int        `json:"recomputed,omitempty"`
	Uncached    []string   `json:"uncached,omitempty"`
	NUncached   int        `json:"nUncached,omitempty"`
	Disagree    []Disagree `json:"disagree,omitempty"`
	NDisagree   int        `json:"nDisagree,omitempty"`
	Unsupported string     `json:"unsupported,omitempty"`
}

// Disagree is a cell whose cached value isn't what the engine calculates.
type Disagree struct {
	Cell       string `json:"cell"`
	Formula    string `json:"formula"`
	Cached     string `json:"cached"`
	Calculated string `json:"calculated"`
}

const maxNamed = 20

// formulaCell is one formula in a workbook, with the value the file caches.
type formulaCell struct {
	sheet, ref, formula string
	kind                string // the cell's t attribute
	cached              *string
}

// workbookFormulas lists a workbook's formula cells in sheet order.
func workbookFormulas(parts *partReader) ([]formulaCell, error) {
	const main = "xl/workbook.xml"
	n, err := parts.dom(main)
	if err != nil || n == nil {
		return nil, errorf(Unreadable, "This workbook's main part can't be read.")
	}
	var cells []formulaCell
	for _, s := range n.path("sheets").children("sheet") {
		r, ok := parts.rel(main, s.rid())
		if !ok || r.External || !strings.EqualFold(r.Type, "worksheet") {
			continue
		}
		data, err := parts.read(r.Target, MaxInflated)
		if err != nil {
			return nil, err
		}
		dec := xml.NewDecoder(bytes.NewReader(data))
		var (
			c                 *formulaCell
			inF, inV, hasF    bool
			f, v              strings.Builder
			name              = s.attr("name")
			bad               = errorf(Unreadable, "A part of this document isn't valid XML.")
			shared            = map[string]string{}
			sharedSi, sharedT string
		)
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, bad
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "c":
					c = &formulaCell{sheet: name, ref: attrOf(t, "r"), kind: attrOf(t, "t")}
					hasF = false
					f.Reset()
				case "f":
					if c != nil {
						inF, hasF = true, true
						sharedT, sharedSi = attrOf(t, "t"), attrOf(t, "si")
					}
				case "v":
					if c != nil {
						inV = true
						v.Reset()
						empty := ""
						c.cached = &empty
					}
				}
			case xml.CharData:
				if inF {
					f.Write(t)
				}
				if inV {
					v.Write(t)
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "f":
					inF = false
					if sharedT == "shared" {
						if f.Len() > 0 {
							shared[sharedSi] = f.String()
						} else if base, ok := shared[sharedSi]; ok {
							f.WriteString("(the shared formula " + base + ")")
						}
					}
				case "v":
					inV = false
					if c != nil && c.cached != nil {
						s := v.String()
						c.cached = &s
					}
				case "c":
					if c != nil && hasF {
						c.formula = f.String()
						cells = append(cells, *c)
					}
					c = nil
				}
			}
		}
	}
	return cells, nil
}

// checkFormulas fills in what a check says of a workbook's formulas, given
// what the engine calculated for each.
func checkFormulas(r *Inspection, cells []formulaCell, calculated map[string]*Value) {
	r.Formulas = len(cells)
	for _, c := range cells {
		at := sheetRef(c.sheet) + "!" + c.ref
		if c.cached == nil {
			r.NUncached++
			if len(r.Uncached) < maxNamed {
				r.Uncached = append(r.Uncached, at)
			}
			continue
		}
		got, ok := calculated[c.sheet+"!"+c.ref]
		if !ok {
			continue
		}
		r.Recomputed++
		if sameValue(c, got) {
			continue
		}
		r.NDisagree++
		if len(r.Disagree) < maxNamed {
			r.Disagree = append(r.Disagree, Disagree{Cell: at, Formula: "=" + c.formula, Cached: cachedText(c), Calculated: valueText(got)})
		}
	}
}

func cachedText(c formulaCell) string {
	if c.cached == nil {
		return "nothing"
	}
	if c.kind == "str" || c.kind == "inlineStr" || c.kind == "e" {
		return strconv.Quote(*c.cached)
	}
	return *c.cached
}

func valueText(v *Value) string {
	if v == nil {
		return "nothing"
	}
	switch v.Kind {
	case "string", "error":
		return strconv.Quote(fmt.Sprint(v.Value))
	}
	return fmt.Sprint(v.Value)
}

// sameValue compares a cached value with what the engine calculated, as Excel
// stores them: numbers to nine significant places, true and false as 1 and 0.
func sameValue(c formulaCell, v *Value) bool {
	cached := *c.cached
	if v == nil {
		return cached == ""
	}
	switch v.Kind {
	case "number":
		want, err := strconv.ParseFloat(cached, 64)
		got, ok := v.Value.(float64)
		if err != nil || !ok {
			return false
		}
		return math.Abs(want-got) <= 1e-9*math.Max(1, math.Abs(want))
	case "bool":
		got, _ := v.Value.(bool)
		return (cached == "1" || strings.EqualFold(cached, "true")) == got
	default:
		return cached == fmt.Sprint(v.Value)
	}
}

// checkDocument is OpInspect: the view's hidden items, a workbook's formulas,
// and whether the engine opens the document and calculates as the file says.
func checkDocument(j job, res *Result, data []byte, checked string) (*Result, error) {
	parts, err := newPartReader(data)
	if err != nil {
		return nil, err
	}
	view, err := buildView(j.Request.Input, j.Format, res.Hash, res.Package, parts, 0)
	if err != nil {
		return nil, err
	}
	report := &Inspection{Labelled: view.Labelled}
	res.Inspect = report
	var cells []formulaCell
	if j.Format == Excel {
		if cells, err = workbookFormulas(parts); err != nil {
			return nil, err
		}
	}
	if len(j.Engine) == 0 {
		report.Unchecked = "the document engine isn't installed here"
		checkFormulas(report, cells, nil)
		return res, nil
	}
	out := filepath.Join(j.Dir, outDir)
	if err := os.Mkdir(out, 0o700); err != nil {
		return nil, errorf(Failed, "The document worker couldn't make its output directory.")
	}
	ej := j
	ej.Request.Op = OpRead
	if j.Format == Excel {
		ej.Request.Op = OpRecalculate
		ej.Request.Cells = nil
		for _, c := range cells {
			if c.cached == nil || len(ej.Request.Cells) == maxChecked {
				continue
			}
			ej.Request.Cells = append(ej.Request.Cells, CellRange{Sheet: c.sheet, Range: c.ref})
		}
	}
	reply, err := runEngine(ej, checked, out)
	if err != nil {
		var e *Error
		if errors.As(err, &e) && e.Kind == Limit {
			return nil, e
		}
		checkFormulas(report, cells, nil)
		return res, nil
	}
	report.Opens = true
	calculated := map[string]*Value{}
	for _, c := range reply.Cells {
		calculated[c.Sheet+"!"+c.Cell] = c.Value
	}
	checkFormulas(report, cells, calculated)
	if len(cells) > maxChecked {
		report.Unsupported = fmt.Sprintf("only the first %d formulas were recalculated", maxChecked)
	}
	return res, nil
}
