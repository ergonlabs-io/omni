package docs

import (
	"encoding/json"
	"encoding/xml"
	"strings"
)

// Cell meaning is read inside OpDiff as well as its labelled view. In
// particular, Excel's numeric 1 and text "1" have the same view text but behave
// differently in formulas. Cached values are compared as saved, never silently
// replaced by a recalculation.
type semanticCell struct {
	Value       *Value `json:"value"`
	Formula     string `json:"formula,omitempty"`
	FormulaKind string `json:"formulaKind,omitempty"`
	Shared      string `json:"shared,omitempty"`
}

func semanticCells(parts *partReader, part string, shared []string) (map[string]semanticCell, error) {
	cells := map[string]semanticCell{}
	var ref, typ string
	var value, formula, inline strings.Builder
	var cur semanticCell
	has, hasFormula := false, false
	err := stream(parts, part, func(stack []string, se xml.StartElement) {
		switch se.Name.Local {
		case "c":
			ref, typ = attr(se, "r"), attr(se, "t")
			cur = semanticCell{}
			has, hasFormula = false, false
			value.Reset()
			formula.Reset()
			inline.Reset()
		case "f":
			hasFormula = true
			cur.FormulaKind = attr(se, "t")
			cur.Shared = attr(se, "si")
		case "v":
			has = true
		}
	}, func(stack []string, s string) {
		if len(stack) == 0 {
			return
		}
		switch stack[len(stack)-1] {
		case "v":
			value.WriteString(s)
		case "f":
			formula.WriteString(s)
		case "t":
			if !in(stack, "rPh") {
				inline.WriteString(s)
			}
		}
	}, func(stack []string) {
		if len(stack) == 0 || stack[len(stack)-1] != "c" || ref == "" {
			return
		}
		if typ == "inlineStr" {
			cur.Value = &Value{Kind: "text", Value: inline.String()}
		} else if has {
			v := savedValue(typ, value.String(), true, shared)
			cur.Value = &v
		}
		if hasFormula {
			cur.Formula = "=" + formula.String()
		}
		cells[ref] = cur
	})
	return cells, err
}
func sameSemanticCell(a, b semanticCell) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
