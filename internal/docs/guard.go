package docs

import (
	"bufio"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Check is what the guard found in one document a turn changed. It only
// reports: nothing here changes the file.
type Check struct {
	// Opens says the saved file passed omni's own check and reopened in the
	// engine. False with no finding of kind NotOpened means the engine didn't run.
	Opens bool `json:"opens"`
	// Reopened says the engine ran on the file at all.
	Reopened bool `json:"reopened"`
	// New says there was no document before the turn to compare with.
	New bool `json:"new,omitempty"`
	// Formulas is how many formula cells were recalculated with both engines.
	Formulas int `json:"formulas,omitempty"`
	// Features is how many of each feature the document holds now.
	Features map[string]int `json:"features,omitempty"`
	Findings []Finding      `json:"findings,omitempty"`
}

// FindingKind is what a check caught.
type FindingKind string

const (
	// NotOpened: the saved file doesn't pass omni's check, or the engine can't open it.
	NotOpened FindingKind = "not_opened"
	// Dropped: a feature the document had before the turn is gone.
	Dropped FindingKind = "dropped"
	// LostParts: parts of the package are gone.
	LostParts FindingKind = "lost_parts"
	// AddedMacros: the turn added macros.
	AddedMacros FindingKind = "added_macros"
	// AddedLinks: the turn added links Office follows when the file is opened.
	AddedLinks FindingKind = "added_links"
	// EmptyValues: formula cells with no saved value, which Office shows as
	// empty or 0 until it recalculates (what openpyxl leaves).
	EmptyValues FindingKind = "empty_values"
	// StaleValues: formula cells whose saved value isn't what both engines get.
	StaleValues FindingKind = "stale_values"
	// Disagreement: the two engines got different values, so neither is trusted.
	Disagreement FindingKind = "disagreement"
	// NotChecked: part of the check couldn't run, and says why.
	NotChecked FindingKind = "not_checked"
)

// Finding is one thing a check caught, in omni's words. Items name what it is
// about; any of the document's own words in them are quoted and cut.
type Finding struct {
	Kind    FindingKind `json:"kind"`
	Feature string      `json:"feature,omitempty"`
	// Count is how many there are; Items names up to maxFindingItems of them.
	Count int      `json:"count,omitempty"`
	Items []string `json:"items,omitempty"`
	// Before and After are the feature's counts, for a Dropped.
	Before int `json:"before,omitempty"`
	After  int `json:"after,omitempty"`
	// Recalculate says recalculating the workbook would put this right.
	Recalculate bool   `json:"recalculate,omitempty"`
	Text        string `json:"text"`
}

const (
	maxFindingItems = 10
	// maxGuardCells bounds what the guard recalculates: past it, a workbook is
	// reported as too large to recalculate rather than slowing every turn.
	maxGuardCells = 200000
)

// ignoredParts are parts a save may drop with nothing lost: Excel rebuilds its
// calculation chain from the formulas.
var ignoredParts = map[string]bool{"xl/calcChain.xml": true}

// checkWork is the worker's side of OpCheck. A file that fails omni's check is a
// finding, not an error: telling the agent it no longer opens is the point.
func checkWork(j job, data []byte, hash string) (*Result, error) {
	res := &Result{Format: j.Format, Hash: hash}
	ck := &Check{}
	res.Check = ck
	checked := filepath.Join(j.Dir, checkedName+"."+string(j.Format))
	f, err := os.OpenFile(checked, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, errorf(Failed, "The document worker couldn't write its checked copy.")
	}
	w := bufio.NewWriter(f)
	after, err := checkPackage(data, j.Format, w)
	if err == nil {
		err = w.Flush()
	}
	f.Close()
	if err != nil {
		ck.Findings = append(ck.Findings, Finding{Kind: NotOpened, Text: "It no longer opens: " + sentenceOf(err)})
		return res, nil
	}
	afterParts, err := newPartReader(data)
	if err != nil {
		ck.Findings = append(ck.Findings, Finding{Kind: NotOpened, Text: "It no longer opens: " + sentenceOf(err)})
		return res, nil
	}
	afterInv, err := takeInventory(j.Format, after, afterParts)
	if err != nil {
		ck.Findings = append(ck.Findings, Finding{Kind: NotOpened, Text: "It no longer opens: " + sentenceOf(err)})
		return res, nil
	}
	ck.Features = afterInv.counts

	var beforeCells map[string]guardCell
	if j.Request.Before == "" {
		ck.New = true
	} else if bdata, err := readInput(j.Request.Before); err != nil {
		ck.Findings = append(ck.Findings, Finding{Kind: NotChecked, Text: "Its earlier version couldn't be read, so it wasn't compared with it."})
	} else if before, err := checkPackage(bdata, j.Format, io.Discard); err != nil {
		// What it was doesn't pass the check: there is nothing to compare with.
		ck.New = true
	} else {
		beforeParts, err := newPartReader(bdata)
		if err == nil {
			var beforeInv *inventory
			if beforeInv, err = takeInventory(j.Format, before, beforeParts); err == nil {
				ck.Findings = append(ck.Findings, compareInventories(beforeInv, afterInv, before, after)...)
			}
			if err == nil && j.Format == Excel {
				beforeCells, _, err = formulaCells(beforeParts)
			}
		}
		if err != nil {
			ck.Findings = append(ck.Findings, Finding{Kind: NotChecked, Text: "Its earlier version couldn't be read, so it wasn't compared with it."})
		}
	}

	var cells map[string]guardCell
	var order []string
	if j.Format == Excel {
		if cells, order, err = formulaCells(afterParts); err != nil {
			ck.Findings = append(ck.Findings, Finding{Kind: NotChecked, Text: "Its formulas couldn't be read, so they weren't checked."})
			cells = nil
		}
	}
	data = nil

	if len(j.Engine) == 0 {
		ck.Findings = append(ck.Findings, Finding{Kind: NotChecked, Text: "The document engine isn't installed here, so the file wasn't reopened or recalculated."})
		ck.Findings = append(ck.Findings, emptyFindings(cells, order)...)
		return res, nil
	}
	out := filepath.Join(j.Dir, outDir)
	if err := os.Mkdir(out, 0o700); err != nil {
		return nil, errorf(Failed, "The document worker couldn't make its output directory.")
	}
	reply, err := runEngine(j, checked, out)
	if err != nil {
		// Opening is all the engine did before the formulas, so anything but
		// running out of time or memory, or there being no engine, is that.
		if !IsKind(err, Limit) && !IsKind(err, Unavailable) {
			ck.Findings = append(ck.Findings, Finding{Kind: NotOpened, Text: "The document engine can't open it any more, so Office may not either."})
		} else {
			ck.Findings = append(ck.Findings, Finding{Kind: NotChecked, Text: "It wasn't reopened or recalculated: " + sentenceOf(err)})
		}
		ck.Findings = append(ck.Findings, emptyFindings(cells, order)...)
		return res, nil
	}
	ck.Reopened, ck.Opens = true, true
	if cells != nil {
		ck.Findings = append(ck.Findings, formulaFindings(cells, order, beforeCells, reply)...)
		ck.Formulas = len(reply.Formulas)
	}
	return res, nil
}

func sentenceOf(err error) string {
	if e, ok := err.(*Error); ok {
		return e.Sentence
	}
	return "the document worker failed."
}

// --- what a turn dropped

func compareInventories(before, after *inventory, bpkg, apkg *Package) []Finding {
	var out []Finding
	features := make([]string, 0, len(before.counts))
	for f := range before.counts {
		features = append(features, f)
	}
	sort.Strings(features)
	for _, f := range features {
		b, a := before.counts[f], after.counts[f]
		if a >= b {
			continue
		}
		left := map[string]int{}
		for _, it := range after.items[f] {
			left[it.Key]++
		}
		var gone []string
		for _, it := range before.items[f] {
			if left[it.Key] > 0 {
				left[it.Key]--
				continue
			}
			gone = append(gone, it.Label)
		}
		n := b - a
		fd := Finding{Kind: Dropped, Feature: f, Count: n, Before: b, After: a, Items: cut(gone)}
		fd.Text = fmt.Sprintf("It has %d fewer %s than before this turn (%d, now %d)", n, f, b, a)
		if len(gone) > 0 {
			fd.Text += ": " + listed(gone, len(gone))
		}
		fd.Text += "."
		out = append(out, fd)
	}
	var lost []string
	for p := range before.parts {
		if !after.parts[p] && !ignoredParts[p] {
			lost = append(lost, p)
		}
	}
	if len(lost) > 0 {
		sort.Strings(lost)
		quoted := make([]string, len(lost))
		for i, p := range lost {
			quoted[i] = quote(p, 80)
		}
		out = append(out, Finding{Kind: LostParts, Count: len(lost), Items: cut(quoted),
			Text: fmt.Sprintf("%d %s of the package %s gone: %s.", len(lost), plural(len(lost), "part", "parts"), plural(len(lost), "is", "are"), listed(quoted, len(quoted)))})
	}
	out = append(out, removedFinding(before.text, after.text)...)
	if len(apkg.Macros) > 0 && len(bpkg.Macros) == 0 {
		out = append(out, Finding{Kind: AddedMacros, Count: len(apkg.Macros),
			Text: "This turn added macros to it. Office runs macros only if a person allows them, but a person may not expect any here."})
	}
	known := map[string]bool{}
	for _, e := range bpkg.External {
		known[e.Target] = true
	}
	var added []string
	for _, e := range apkg.External {
		if !known[e.Target] {
			known[e.Target] = true
			added = append(added, quote(e.Target, 100))
		}
	}
	if len(added) > 0 {
		out = append(out, Finding{Kind: AddedLinks, Count: len(added), Items: cut(added),
			Text: fmt.Sprintf("This turn added %d %s to outside the file, which Office may fetch when a person opens it: %s.", len(added), plural(len(added), "link", "links"), listed(added, len(added)))})
	}
	return out
}

func cut(items []string) []string {
	if len(items) > maxFindingItems {
		return items[:maxFindingItems]
	}
	return items
}

func listed(items []string, total int) string {
	shown := cut(items)
	s := strings.Join(shown, ", ")
	if total > len(shown) {
		s += fmt.Sprintf(" and %d more", total-len(shown))
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// --- formulas

// guardCell is a formula cell as the file saved it.
type guardCell struct {
	Sheet, Ref string
	Formula    string // empty for a follower of a shared formula
	Kind       string // array, dataTable, shared or normal
	// Has says the file saved a value; Value is it.
	Has   bool
	Value Value
}

func (c guardCell) name() string { return c.Sheet + "!" + c.Ref }

// formulaCells reads every formula cell of a checked workbook, with the value
// the file saved for it. It is omni's own reading: BetterOffice recalculates as
// it opens, so it can't say what the file holds.
func formulaCells(parts *partReader) (map[string]guardCell, []string, error) {
	const wbPart = "xl/workbook.xml"
	type sheetRef struct{ name, rid string }
	var sheets []sheetRef
	if err := stream(parts, wbPart, func(stack []string, se xml.StartElement) {
		if se.Name.Local == "sheet" {
			sheets = append(sheets, sheetRef{attr(se, "name"), attrNS(se, "id")})
		}
	}, nil, nil); err != nil {
		return nil, nil, err
	}
	wb := &workbook{parts: parts}
	for _, r := range parts.relOfType(wbPart, "sharedStrings") {
		if err := wb.readStrings(r.Target); err != nil {
			return nil, nil, err
		}
	}
	cells := map[string]guardCell{}
	var order []string
	for _, sh := range sheets {
		r, ok := parts.rel(wbPart, sh.rid)
		if !ok || r.External {
			continue
		}
		var cur guardCell
		var t string
		var inF, inV, isF bool
		var f, v strings.Builder
		err := stream(parts, r.Target, func(stack []string, se xml.StartElement) {
			switch se.Name.Local {
			case "c":
				cur = guardCell{Sheet: sh.name, Ref: attr(se, "r")}
				t = attr(se, "t")
				isF = false
				f.Reset()
				v.Reset()
			case "f":
				isF, inF = true, true
				cur.Kind = attr(se, "t")
				if cur.Kind == "" {
					cur.Kind = "normal"
				}
			case "v":
				inV, cur.Has = true, true
			}
		}, func(stack []string, s string) {
			switch {
			case inF:
				f.WriteString(s)
			case inV:
				v.WriteString(s)
			}
		}, func(stack []string) {
			switch stack[len(stack)-1] {
			case "f":
				inF = false
			case "v":
				inV = false
			case "c":
				if !isF || cur.Ref == "" || len(cells) >= maxGuardCells {
					return
				}
				cur.Formula = f.String()
				cur.Value = savedValue(t, v.String(), cur.Has, wb.strings)
				if cur.Has && t == "str" && v.Len() == 0 {
					// An empty string Excel saved is a value; openpyxl saves none.
					cur.Value = Value{Kind: "text", Value: ""}
				}
				key := cur.name()
				if _, dup := cells[key]; !dup {
					order = append(order, key)
				}
				cells[key] = cur
			}
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return cells, order, nil
}

func savedValue(t, v string, has bool, strs []string) Value {
	if !has {
		return Value{Kind: "empty"}
	}
	switch t {
	case "b":
		return Value{Kind: "bool", Value: v == "1" || strings.EqualFold(v, "true")}
	case "e":
		return Value{Kind: "error", Value: v}
	case "s":
		if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(strs) {
			return Value{Kind: "text", Value: strs[i]}
		}
		return Value{Kind: "text", Value: v}
	case "str", "inlineStr":
		return Value{Kind: "text", Value: v}
	}
	if n, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
		return Value{Kind: "number", Value: n}
	}
	return Value{Kind: "text", Value: v}
}

// volatile functions change on every calculation, so no two engines, and no
// saved value, can be held to agree on them.
var volatile = regexp.MustCompile(`(?i)\b(RAND|RANDBETWEEN|RANDARRAY|NOW|TODAY|INFO|CELL|OFFSET|INDIRECT)\s*\(`)

// engineFormula is a formula cell's value as each engine computed it.
type engineFormula struct {
	Sheet   string `json:"sheet"`
	Cell    string `json:"cell"`
	Formula string `json:"formula"`
	BO      *Value `json:"bo"`
	IC      *Value `json:"ic"`
}

// emptyFindings reports formula cells with no saved value, which needs no engine.
func emptyFindings(cells map[string]guardCell, order []string) []Finding {
	var empty []string
	for _, k := range order {
		if !cells[k].Has {
			empty = append(empty, quote(k, 80))
		}
	}
	if len(empty) == 0 {
		return nil
	}
	return []Finding{emptyFinding(empty)}
}

func emptyFinding(empty []string) Finding {
	return Finding{Kind: EmptyValues, Count: len(empty), Items: cut(empty), Recalculate: true,
		Text: fmt.Sprintf("%d formula %s no saved value, so Office and anything that reads the file shows %s empty or 0 until it recalculates: %s.",
			len(empty), plural(len(empty), "cell has", "cells have"), plural(len(empty), "it", "them"), listed(empty, len(empty)))}
}

func formulaFindings(cells map[string]guardCell, order []string, before map[string]guardCell, reply *engineReply) []Finding {
	if reply.TooLarge {
		f := emptyFindings(cells, order)
		return append(f, Finding{Kind: NotChecked, Text: fmt.Sprintf("Its formulas weren't recalculated: at %d cells it is larger than the guard recalculates after a turn.", reply.CellCount)})
	}
	computed := map[string]engineFormula{}
	for _, f := range reply.Formulas {
		computed[f.Sheet+"!"+f.Cell] = f
	}
	var empty, stale, disagree []string
	known := 0
	for _, k := range order {
		c := cells[k]
		e, ok := computed[k]
		formula := c.Formula
		if formula == "" && ok {
			formula = e.Formula
		}
		skip := c.Kind == "array" || c.Kind == "dataTable" || volatile.MatchString(formula)
		if !c.Has {
			empty = append(empty, quote(k, 80))
			continue
		}
		if !ok || skip {
			continue
		}
		bo, ic := valueOr(e.BO), valueOr(e.IC)
		switch {
		case guardSameValue(bo, ic):
			if !guardSameValue(c.Value, bo) {
				stale = append(stale, fmt.Sprintf("%s holds %s, should be %s", quote(k, 80), showValue(c.Value), showValue(bo)))
			}
		default:
			// A disagreement the turn didn't touch was there before it: counted,
			// not listed, so an engine's gap isn't repeated every turn.
			if b, had := before[k]; had && b.Formula == c.Formula && b.Has && guardSameValue(b.Value, c.Value) {
				known++
				continue
			}
			disagree = append(disagree, fmt.Sprintf("%s: BetterOffice %s, IronCalc %s, saved %s", quote(k, 80), showValue(bo), showValue(ic), showValue(c.Value)))
		}
	}
	var out []Finding
	if len(empty) > 0 {
		out = append(out, emptyFinding(empty))
	}
	if len(stale) > 0 {
		out = append(out, Finding{Kind: StaleValues, Count: len(stale), Items: cut(stale), Recalculate: true,
			Text: fmt.Sprintf("%d formula %s a saved value that is out of date, so the file shows the wrong number until it recalculates: %s.",
				len(stale), plural(len(stale), "cell has", "cells have"), listed(stale, len(stale)))})
	}
	if len(disagree) > 0 {
		text := fmt.Sprintf("The two calculators disagree on %d formula %s, so neither value can be trusted there; check %s by hand: %s.",
			len(disagree), plural(len(disagree), "cell", "cells"), plural(len(disagree), "it", "them"), listed(disagree, len(disagree)))
		if known > 0 {
			text += fmt.Sprintf(" %d more %s unchanged by this turn.", known, plural(known, "disagreement was there before and is", "disagreements were there before and are"))
		}
		out = append(out, Finding{Kind: Disagreement, Count: len(disagree), Items: cut(disagree), Text: text})
	}
	return out
}

func valueOr(v *Value) Value {
	if v == nil {
		return Value{Kind: "empty"}
	}
	return *v
}

// guardSameValue compares values: numbers within a relative 1e-9,
// booleans and dates by their numbers, and empty text the same as empty.
func guardSameValue(a, b Value) bool {
	na, aNum := asNumber(a)
	nb, bNum := asNumber(b)
	if aNum && bNum {
		if na == nb {
			return true
		}
		return math.Abs(na-nb) <= 1e-9*math.Max(math.Abs(na), math.Abs(nb)) || math.Abs(na-nb) < 1e-9
	}
	if isEmpty(a) && isEmpty(b) {
		return true
	}
	if a.Kind != b.Kind {
		return false
	}
	return fmt.Sprint(a.Value) == fmt.Sprint(b.Value)
}

func isEmpty(v Value) bool {
	return v.Kind == "empty" || v.Kind == "" || (v.Kind == "text" && fmt.Sprint(v.Value) == "")
}

func asNumber(v Value) (float64, bool) {
	switch v.Kind {
	case "number":
		switch n := v.Value.(type) {
		case float64:
			return n, true
		case int:
			return float64(n), true
		case string:
			f, err := strconv.ParseFloat(n, 64)
			return f, err == nil
		}
	case "bool":
		if b, ok := v.Value.(bool); ok {
			if b {
				return 1, true
			}
			return 0, true
		}
	}
	return 0, false
}

func showValue(v Value) string {
	switch v.Kind {
	case "empty", "":
		return "nothing"
	case "text":
		return quote(fmt.Sprint(v.Value), 40)
	case "number":
		if n, ok := asNumber(v); ok {
			return strconv.FormatFloat(n, 'g', 12, 64)
		}
	case "bool":
		if b, ok := v.Value.(bool); ok && b {
			return "TRUE"
		}
		return "FALSE"
	}
	return clip(visible(fmt.Sprint(v.Value)), 40)
}
