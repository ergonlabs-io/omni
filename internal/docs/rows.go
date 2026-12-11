package docs

// Inserting and deleting a workbook's rows and columns.
//
// The engine's package moves what it models itself: every cell formula on every
// sheet, defined names, the autofilter, merged cells, hyperlinks, row heights,
// column widths and the ranges of charts. It leaves where they were the parts it
// keeps as they were read: conditional formats, data validation, comments and
// their note boxes, threaded comments, the drawings anchored to the sheet, and
// tables. Those are moved here, in the saved package, as Excel and LibreOffice
// move them, after the engine has made the edits (moveDependents).
//
// Every edit of a call is numbered as the view shows the workbook, before any
// edit of the call, as slides are. toEdits renumbers a row or column edit
// through the ones before it, so the engine and this file see each edit as the
// workbook stands when it is made. A cell edit after a row or column edit is
// refused: its cells, and the cells its formulas name, have moved.

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxRows = 1 << 20
	maxCols = 1 << 14
)

// afterLines is why a cell edit after a row or column edit of the same call is
// refused.
const afterLines = "set and format can't follow a row or column edit in the same call: the cells have moved. Make them first, or in another call after reading the workbook again"

// lineOp says whether op is a row or column edit.
func lineOp(op EditOp) bool {
	return op == InsertRows || op == DeleteRows || op == InsertColumns || op == DeleteColumns
}

// moved says whether an edit so far moves rows or columns.
func moved(edits []Edit) bool {
	for _, e := range edits {
		if lineOp(e.Op) {
			return true
		}
	}
	return false
}

// lineShift is one row or column edit: n lines from at, numbered from 1,
// inserted or deleted on sheet.
type lineShift struct {
	sheet string
	cols  bool
	del   bool
	at, n int
}

func shiftOf(e Edit) lineShift {
	return lineShift{sheet: e.Sheet, cols: e.Op == InsertColumns || e.Op == DeleteColumns, del: e.Op == DeleteRows || e.Op == DeleteColumns, at: e.Index, n: e.Count}
}

func (s lineShift) max() int {
	if s.cols {
		return maxCols
	}
	return maxRows
}

// on says whether a sheet named name is the one the edit is on. Excel compares
// sheet names ignoring case.
func (s lineShift) on(name string) bool { return strings.EqualFold(name, s.sheet) }

// point is where line x is after the edit; false if it was deleted or pushed
// off the end of the sheet.
func (s lineShift) point(x int) (int, bool) {
	switch {
	case x < s.at:
		return x, true
	case s.del && x < s.at+s.n:
		return 0, false
	case s.del:
		return x - s.n, true
	case x+s.n > s.max():
		return 0, false
	}
	return x + s.n, true
}

// span is where lines a to b are after the edit. A deletion inside them
// shrinks them, and an insertion after their first line grows them; false if
// every one of them was deleted.
func (s lineShift) span(a, b int) (int, int, bool) {
	if s.del {
		end := s.at + s.n
		if a >= s.at {
			a = max(s.at, a-s.n)
		}
		if b >= s.at {
			if b < end {
				b = s.at - 1
			} else {
				b -= s.n
			}
		}
		return a, b, a <= b
	}
	if a >= s.at {
		a += s.n
	}
	if b >= s.at {
		b = min(b+s.n, s.max())
	}
	return a, b, a <= s.max()
}

// lines is the rows or columns an edit names: Sheet1!5, Sheet1!5:7, Sheet1!C or
// Sheet1!C:E, with or without $.
var (
	rowLines = regexp.MustCompile(`^\$?([1-9][0-9]{0,6})(?::\$?([1-9][0-9]{0,6}))?$`)
	colLines = regexp.MustCompile(`^\$?([A-Z]{1,3})(?::\$?([A-Z]{1,3}))?$`)
)

// lineEdit is a row or column edit as the worker takes it, from the edit the
// command was given and the edits of the call before it.
func lineEdit(op, at string, earlier []Edit) (Edit, error) {
	cols := strings.HasSuffix(op, "-columns")
	what, example := "rows", "Sheet1!5 or Sheet1!5:7"
	if cols {
		what, example = "columns", "Sheet1!C or Sheet1!C:E"
	}
	sheet, rest, ok := splitSheet(at)
	if !ok {
		return Edit{}, fmt.Errorf("%s isn't %s on a sheet: name them as %s, or 'My Sheet'!5", quote(at, 60), what, example)
	}
	rest = strings.ToUpper(rest)
	var first, last int
	if cols {
		m := colLines.FindStringSubmatch(rest)
		if m == nil {
			return Edit{}, fmt.Errorf("%s takes columns such as %s, and %s isn't", op, example, quote(rest, 40))
		}
		first, _ = splitRef(m[1])
		last = first
		if m[2] != "" {
			last, _ = splitRef(m[2])
		}
	} else {
		m := rowLines.FindStringSubmatch(rest)
		if m == nil {
			return Edit{}, fmt.Errorf("%s takes rows such as %s, and %s isn't", op, example, quote(rest, 40))
		}
		first, _ = strconv.Atoi(m[1])
		last = first
		if m[2] != "" {
			last, _ = strconv.Atoi(m[2])
		}
	}
	limit := maxRows
	if cols {
		limit = maxCols
	}
	if first > last {
		return Edit{}, fmt.Errorf("%s names its %s backwards: write the first one first", quote(at, 60), what)
	}
	if last > limit {
		return Edit{}, fmt.Errorf("%s is past the last of a sheet's %s", quote(at, 60), what)
	}
	e := Edit{Sheet: sheet, Index: first, Count: last - first + 1, Range: strings.ReplaceAll(rest, "$", "")}
	switch op {
	case "insert-rows":
		e.Op = InsertRows
	case "delete-rows":
		e.Op = DeleteRows
	case "insert-columns":
		e.Op = InsertColumns
	default:
		e.Op = DeleteColumns
	}
	del := e.Op == DeleteRows || e.Op == DeleteColumns
	// Renumber through the earlier edits of the call on the same sheet's rows
	// or columns. A place an earlier edit inserted, deleted or cut through
	// isn't one the view showed.
	refuse := fmt.Errorf("%s names %s an earlier edit of this call inserted or deleted, or %s it split: make it in another call, after reading the workbook again", quote(at, 60), what, what)
	a, b := e.Index, e.Index+e.Count-1
	for _, x := range earlier {
		if !lineOp(x.Op) {
			continue
		}
		s := shiftOf(x)
		if !s.on(sheet) || s.cols != cols {
			continue
		}
		if s.del {
			end := s.at + s.n
			switch {
			case del && b >= s.at && a < end, !del && a >= s.at && a < end:
				return Edit{}, refuse
			case a >= end:
				a, b = a-s.n, b-s.n
			}
			continue
		}
		switch {
		case del && a < s.at && s.at <= b:
			return Edit{}, refuse
		case a >= s.at:
			a, b = a+s.n, b+s.n
		}
	}
	if b > limit || (!del && a > limit) {
		return Edit{}, fmt.Errorf("%s would be past the last of a sheet's %s after the earlier edits of this call", quote(at, 60), what)
	}
	e.Index = a
	return e, nil
}

// splitSheet splits Sheet1!B2 or 'My Sheet'!B2 at its last !, with the sheet's
// name unquoted.
func splitSheet(at string) (string, string, bool) {
	i := strings.LastIndexByte(at, '!')
	if i <= 0 || i == len(at)-1 {
		return "", "", false
	}
	sheet, rest := at[:i], at[i+1:]
	if strings.HasPrefix(sheet, "'") {
		if len(sheet) < 3 || !strings.HasSuffix(sheet, "'") {
			return "", "", false
		}
		sheet = strings.ReplaceAll(sheet[1:len(sheet)-1], "''", "'")
	}
	return sheet, rest, true
}

// ---- A1 references ----

// a1 is one end of a reference. A whole-column end (A:C) has no row, and a
// whole-row end (2:5) no column.
type a1 struct {
	col, row       int
	colAbs, rowAbs bool
}

var a1End = regexp.MustCompile(`^(\$?)([A-Za-z]{1,3})?(\$?)([0-9]{1,7})?$`)

func parseEnd(s string) (a1, bool) {
	m := a1End.FindStringSubmatch(s)
	if m == nil || m[2] == "" && m[4] == "" || m[2] == "" && m[1] == "$" && m[3] == "" || m[4] == "" && m[3] == "$" {
		return a1{}, false
	}
	var e a1
	if m[2] != "" {
		e.col, _ = splitRef(strings.ToUpper(m[2]))
		e.colAbs = m[1] == "$"
		if e.col > maxCols {
			return a1{}, false
		}
	}
	if m[4] != "" {
		e.row, _ = strconv.Atoi(m[4])
		e.rowAbs = m[3] == "$"
		if m[2] == "" {
			e.rowAbs = m[1] == "$"
		}
		if e.row < 1 || e.row > maxRows {
			return a1{}, false
		}
	}
	return e, true
}

func (e a1) String() string {
	var b strings.Builder
	if e.col > 0 {
		if e.colAbs {
			b.WriteByte('$')
		}
		b.WriteString(colLetters(e.col))
	}
	if e.row > 0 {
		if e.rowAbs {
			b.WriteByte('$')
		}
		b.WriteString(strconv.Itoa(e.row))
	}
	return b.String()
}

func colLetters(n int) string {
	var s []byte
	for ; n > 0; n = (n - 1) / 26 {
		s = append([]byte{byte('A' + (n-1)%26)}, s...)
	}
	return string(s)
}

// ref is a reference: one cell, or a range of cells, rows or columns.
type ref struct {
	lo, hi a1
	pair   bool
}

// parseRef reads A1, A1:C3, A:C or 2:5. A lone column or row isn't a reference.
func parseRef(s string) (ref, bool) {
	a, b, pair := strings.Cut(s, ":")
	lo, ok := parseEnd(a)
	if !ok {
		return ref{}, false
	}
	if !pair {
		return ref{lo: lo, hi: lo}, lo.col > 0 && lo.row > 0
	}
	hi, ok := parseEnd(b)
	if !ok || (lo.col > 0) != (hi.col > 0) || (lo.row > 0) != (hi.row > 0) {
		return ref{}, false
	}
	return ref{lo: lo, hi: hi, pair: true}, true
}

func (r ref) String() string {
	if !r.pair {
		return r.lo.String()
	}
	return r.lo.String() + ":" + r.hi.String()
}

// move is where r is after s, on the sheet s edits; false if every cell it
// names was deleted. A lone cell that was deleted is gone; a range shrinks.
func (r ref) move(s lineShift) (ref, bool) {
	lo, hi := &r.lo.row, &r.hi.row
	if s.cols {
		lo, hi = &r.lo.col, &r.hi.col
	}
	if *lo == 0 {
		// A whole column under a row edit, or a whole row under a column edit.
		return r, true
	}
	if !r.pair {
		x, ok := s.point(*lo)
		*lo, *hi = x, x
		return r, ok
	}
	a, b := min(*lo, *hi), max(*lo, *hi)
	a, b, ok := s.span(a, b)
	*lo, *hi = a, b
	return r, ok
}

// moveSqref moves a space-separated list of ranges, as sqref holds them,
// dropping those that are gone. It is empty if all are.
func moveSqref(sqref string, s lineShift) string {
	var out []string
	for _, part := range strings.Fields(sqref) {
		r, ok := parseRef(part)
		if !ok {
			out = append(out, part)
			continue
		}
		if r, ok = r.move(s); ok {
			out = append(out, r.String())
		}
	}
	return strings.Join(out, " ")
}

// moveFormula moves the references in a formula written on sheet own that
// point at the lines s inserts or deletes: unqualified ones when own is the
// sheet s edits, and those that name it. A lone cell that was deleted becomes
// #REF!, as it does in Excel. Strings, external references, 3-D references
// and structured references are left as they are.
func moveFormula(f, own string, s lineShift) string {
	var b strings.Builder
	n := len(f)
	identChar := func(c byte) bool {
		return c == '_' || c == '.' || c == '\\' || c == '$' || c == '?' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80
	}
	refChar := func(c byte) bool {
		return c == '$' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
	}
	// takeRef writes the reference at i, moved if sheet is the one s edits,
	// and says where it ends; or copies nothing and gives i back.
	takeRef := func(i int, sheet string, skip bool) int {
		j := i
		for j < n && refChar(f[j]) {
			j++
		}
		if j < n && f[j] == ':' {
			k := j + 1
			for k < n && refChar(f[k]) {
				k++
			}
			if k > j+1 {
				j = k
			}
		}
		if j == i || j < n && (f[j] == '(' || identChar(f[j]) || f[j] == '!') {
			return i
		}
		r, ok := parseRef(f[i:j])
		if !ok {
			return i
		}
		if skip || !s.on(sheet) {
			b.WriteString(f[i:j])
			return j
		}
		if r, ok = r.move(s); ok {
			b.WriteString(r.String())
		} else {
			b.WriteString("#REF!")
		}
		return j
	}
	ext := false
	for i := 0; i < n; {
		c := f[i]
		switch {
		case c == '"':
			j := i + 1
			for j < n {
				if f[j] == '"' {
					if j+1 < n && f[j+1] == '"' {
						j += 2
						continue
					}
					j++
					break
				}
				j++
			}
			b.WriteString(f[i:min(j, n)])
			i = j
		case c == '[':
			// [1]Sheet!A1 is another workbook's; Table1[Col] a table's column.
			ext = i == 0 || !identChar(f[i-1])
			j, depth := i, 0
			for j < n {
				if f[j] == '[' {
					depth++
				} else if f[j] == ']' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			b.WriteString(f[i:j])
			i = j
		case c == '\'':
			j := i + 1
			var name strings.Builder
			for j < n {
				if f[j] == '\'' {
					if j+1 < n && f[j+1] == '\'' {
						name.WriteByte('\'')
						j += 2
						continue
					}
					break
				}
				name.WriteByte(f[j])
				j++
			}
			if j+1 < n && f[j+1] == '!' {
				b.WriteString(f[i : j+2])
				i = takeRef(j+2, name.String(), ext || strings.Contains(name.String(), ":"))
				ext = false
				continue
			}
			b.WriteString(f[i:min(j+1, n)])
			i = j + 1
		case identChar(c) && (i == 0 || !identChar(f[i-1])):
			j := i
			for j < n && identChar(f[j]) {
				j++
			}
			switch {
			case j < n && f[j] == '!':
				b.WriteString(f[i : j+1])
				i = takeRef(j+1, f[i:j], ext)
				ext = false
			case j < n && f[j] == ':':
				// A:C, 2:5, A1:C3, or a 3-D Sheet1:Sheet3!A1.
				k := j + 1
				for k < n && identChar(f[k]) {
					k++
				}
				if k < n && f[k] == '!' {
					b.WriteString(f[i : k+1])
					i = takeRef(k+1, "", true)
					continue
				}
				if e := takeRef(i, own, ext); e != i {
					i = e
					continue
				}
				b.WriteString(f[i:j])
				i = j
			default:
				if e := takeRef(i, own, ext); e != i {
					i = e
					continue
				}
				b.WriteString(f[i:j])
				i = j
			}
			ext = false
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// ---- before the engine: what a row or column edit may not touch ----

// sheetPart is each worksheet's part, by the sheet's name.
func sheetParts(parts *partReader) (map[string]string, error) {
	const main = "xl/workbook.xml"
	n, err := parts.dom(main)
	if err != nil || n == nil {
		return nil, errorf(Unreadable, "This workbook's main part can't be read.")
	}
	out := map[string]string{}
	for _, s := range n.path("sheets").children("sheet") {
		if r, ok := parts.rel(main, s.rid()); ok && !r.External && strings.EqualFold(r.Type, "worksheet") {
			out[s.attr("name")] = r.Target
		}
	}
	return out, nil
}

// partOfSheet is the part of the sheet named name, compared as Excel does.
func partOfSheet(sheets map[string]string, name string) (string, string) {
	if p, ok := sheets[name]; ok {
		return name, p
	}
	for n, p := range sheets {
		if strings.EqualFold(n, name) {
			return n, p
		}
	}
	return "", ""
}

// tableSpan is a table on a sheet, as rows and columns from 1.
type tableSpan struct {
	name                 string
	r1, r2, c1, c2       int
	header, totals       int
	headerRow, totalsRow bool
}

// linesLocked refuses a row or column edit Excel would refuse: on a sheet
// protected against it, or through a table's header, totals or columns, which
// would need the table itself changed. Excel names those protections the other
// way round: insertRows="1", or left out, protects the sheet against it.
func linesLocked(format Format, parts *partReader, edits []Edit) error {
	if format != Excel || !moved(edits) {
		return nil
	}
	sheets, err := sheetParts(parts)
	if err != nil {
		return err
	}
	tables := map[string][]*tableSpan{}
	checked := map[string]bool{}
	for _, e := range edits {
		if !lineOp(e.Op) {
			continue
		}
		name, part := partOfSheet(sheets, e.Sheet)
		if part == "" {
			return errorf(Invalid, "The workbook has no worksheet named %s, so nothing was changed.", quote(e.Sheet, 40))
		}
		s := shiftOf(e)
		if !checked[part] {
			checked[part] = true
			var protected map[string]string
			if err := stream(parts, part, func(stack []string, se xml.StartElement) {
				if len(stack) == 2 && se.Name.Local == "sheetProtection" {
					protected = map[string]string{}
					for _, a := range se.Attr {
						protected[a.Name.Local] = a.Value
					}
				}
			}, nil, nil); err != nil {
				return err
			}
			if protected != nil && on(protected["sheet"]) {
				for _, op := range []EditOp{InsertRows, DeleteRows, InsertColumns, DeleteColumns} {
					key := map[EditOp]string{InsertRows: "insertRows", DeleteRows: "deleteRows", InsertColumns: "insertColumns", DeleteColumns: "deleteColumns"}[op]
					v, ok := protected[key]
					if (!ok || on(v)) && sheetHas(edits, name, op) {
						return &Error{Kind: Invalid, Code: "LOCKED_TARGET", Sentence: fmt.Sprintf("%s is protected against having its %s %s, so nothing was changed.", sheetRef(name), map[bool]string{true: "columns", false: "rows"}[op == InsertColumns || op == DeleteColumns], map[bool]string{true: "deleted", false: "inserted"}[op == DeleteRows || op == DeleteColumns])}
					}
				}
			}
			for _, t := range parts.relOfType(part, "table") {
				n, err := parts.dom(t.Target)
				if err != nil || n == nil {
					continue
				}
				r, ok := parseRef(n.attr("ref"))
				if !ok || !r.pair {
					continue
				}
				ts := &tableSpan{name: n.attr("displayName"), r1: r.lo.row, r2: r.hi.row, c1: r.lo.col, c2: r.hi.col, header: 1}
				if v := n.attr("headerRowCount"); v != "" {
					ts.header, _ = strconv.Atoi(v)
				}
				ts.totals, _ = strconv.Atoi(n.attr("totalsRowCount"))
				tables[part] = append(tables[part], ts)
			}
		}
		where := sheetRef(name) + "!" + e.Range
		for _, t := range tables[part] {
			if s.cols {
				if (s.del && s.at <= t.c2 && s.at+s.n > t.c1) || (!s.del && s.at > t.c1 && s.at <= t.c2) {
					return errorf(Invalid, "%s cuts through the table %s, and omni can't add or remove a table's columns, so nothing was changed.", where, t.name)
				}
			} else if s.del {
				first, last := s.at, s.at+s.n-1
				body1, body2 := t.r1+t.header, t.r2-t.totals
				if first <= body1 && last >= body2 || t.header > 0 && first < body1 && last >= t.r1 || t.totals > 0 && last > body2 && first <= t.r2 {
					return errorf(Invalid, "%s would delete the header, totals or every row of the table %s, so nothing was changed.", where, t.name)
				}
			}
			// Keep the table where the edit leaves it, for the edits after it.
			lo, hi := &t.r1, &t.r2
			if s.cols {
				lo, hi = &t.c1, &t.c2
			}
			*lo, *hi, _ = s.span(*lo, *hi)
		}
	}
	return nil
}

// sheetHas says whether an edit of op is on the sheet named name.
func sheetHas(edits []Edit, name string, op EditOp) bool {
	for _, e := range edits {
		if e.Op == op && strings.EqualFold(e.Sheet, name) {
			return true
		}
	}
	return false
}

// ---- after the engine: what its package left where it was ----

// Each of these finds one kind of element whole, in a part's own bytes. None of
// them can hold another of its kind, and markup can't be in a part's text, so a
// pattern finds the elements a parser would.
var (
	cfBlock      = regexp.MustCompile(`(?s)<conditionalFormatting\b[^>]*>.*?</conditionalFormatting>`)
	cfBlockX14   = regexp.MustCompile(`(?s)<[A-Za-z0-9]+:conditionalFormatting\b[^>]*>.*?</[A-Za-z0-9]+:conditionalFormatting>`)
	dvBlock      = regexp.MustCompile(`(?s)<dataValidation\b[^>]*?/>|<dataValidation\b[^>]*[^/]>.*?</dataValidation>`)
	dvBlockX14   = regexp.MustCompile(`(?s)<[A-Za-z0-9]+:dataValidation\b[^>]*>.*?</[A-Za-z0-9]+:dataValidation>`)
	formulaText  = regexp.MustCompile(`(?s)(<(?:formula|formula1|formula2|[A-Za-z0-9]+:f)>)(.*?)(</)`)
	sqrefText    = regexp.MustCompile(`(?s)(<[A-Za-z0-9]+:sqref>)(.*?)(</)`)
	dvContainer  = regexp.MustCompile(`(?s)<((?:[A-Za-z0-9]+:)?dataValidations)\b([^>]*)>(.*?)</(?:[A-Za-z0-9]+:)?dataValidations>`)
	emptyCFs     = regexp.MustCompile(`(?s)<[A-Za-z0-9]+:conditionalFormattings\b[^>]*>\s*</[A-Za-z0-9]+:conditionalFormattings>`)
	emptyExt     = regexp.MustCompile(`(?s)<ext\b[^>]*>\s*</ext>`)
	emptyExtLst  = regexp.MustCompile(`(?s)<extLst>\s*</extLst>`)
	commentEl    = regexp.MustCompile(`(?s)<comment\b[^>]*?/>|<comment\b[^>]*[^/]>.*?</comment>`)
	threadedEl   = regexp.MustCompile(`(?s)<threadedComment\b[^>]*?/>|<threadedComment\b[^>]*[^/]>.*?</threadedComment>`)
	vmlShape     = regexp.MustCompile(`(?s)<[A-Za-z0-9]+:shape\b[^>]*>.*?</[A-Za-z0-9]+:shape>`)
	vmlNumber    = regexp.MustCompile(`(<[A-Za-z0-9]+:(Row|Column)>)\s*([0-9]+)\s*(</)`)
	vmlAnchor    = regexp.MustCompile(`(<[A-Za-z0-9]+:Anchor>)([^<]*)(</)`)
	anchorEl     = regexp.MustCompile(`(?s)<[A-Za-z0-9]+:(?:twoCellAnchor|oneCellAnchor)\b[^>]*>.*?</[A-Za-z0-9]+:(?:twoCellAnchor|oneCellAnchor)>`)
	markerEl     = regexp.MustCompile(`(?s)<([A-Za-z0-9]+):(from|to)>(.*?)</[A-Za-z0-9]+:(?:from|to)>`)
	tableRefTags = regexp.MustCompile(`<(?:table|autoFilter|sortState|sortCondition)\b[^>]*>`)
	firstTag     = regexp.MustCompile(`^<[^>]*>`)
)

// attrValue is the value of the attribute name in a start tag, as written.
func attrValue(tag, name string) (string, bool) {
	re := regexp.MustCompile(`\s` + regexp.QuoteMeta(name) + `\s*=\s*("([^"]*)"|'([^']*)')`)
	m := re.FindStringSubmatch(tag)
	if m == nil {
		return "", false
	}
	return m[2] + m[3], true
}

// withAttr is a start tag with the attribute name's value replaced.
func withAttr(tag, name, value string) string {
	re := regexp.MustCompile(`(\s` + regexp.QuoteMeta(name) + `\s*=\s*)("[^"]*"|'[^']*')`)
	done := false
	return re.ReplaceAllStringFunc(tag, func(m string) string {
		if done {
			return m
		}
		done = true
		sub := re.FindStringSubmatch(m)
		return sub[1] + `"` + value + `"`
	})
}

// xmlText is a part's escaped text as the characters it stands for.
func xmlText(s string) (string, bool) {
	if !strings.Contains(s, "&") {
		return s, true
	}
	d := xml.NewDecoder(strings.NewReader("<x>" + s + "</x>"))
	var out strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		if c, ok := tok.(xml.CharData); ok {
			out.Write(c)
		}
	}
	return out.String(), true
}

func escapeText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// moveFormulas moves the formulas of every formula, formula1, formula2 and
// xm:f element in x.
func moveFormulas(x, own string, s lineShift) string {
	return formulaText.ReplaceAllStringFunc(x, func(m string) string {
		sub := formulaText.FindStringSubmatch(m)
		f, _ := xmlText(sub[2])
		g := moveFormula(f, own, s)
		if g == f {
			return m
		}
		return sub[1] + escapeText(g) + sub[3]
	})
}

// moveRules moves a worksheet's conditional formats and data validation: their
// ranges when the edit is on this sheet, and the references of their formulas
// that point at the sheet it is on. A rule whose every cell was deleted goes.
func moveRules(x []byte, own string, s lineShift) []byte {
	here := s.on(own)
	str := string(x)
	block := func(re *regexp.Regexp, x14 bool) {
		str = re.ReplaceAllStringFunc(str, func(m string) string {
			if here {
				if x14 {
					gone := false
					m = sqrefText.ReplaceAllStringFunc(m, func(t string) string {
						sub := sqrefText.FindStringSubmatch(t)
						v := moveSqref(sub[2], s)
						gone = gone || v == ""
						return sub[1] + v + sub[3]
					})
					if gone {
						return ""
					}
				} else {
					tag := firstTag.FindString(m)
					if v, ok := attrValue(tag, "sqref"); ok {
						nv := moveSqref(v, s)
						if nv == "" {
							return ""
						}
						m = withAttr(tag, "sqref", nv) + m[len(tag):]
					}
				}
			}
			return moveFormulas(m, own, s)
		})
	}
	block(cfBlock, false)
	block(cfBlockX14, true)
	block(dvBlock, false)
	block(dvBlockX14, true)
	str = dvContainer.ReplaceAllStringFunc(str, func(m string) string {
		sub := dvContainer.FindStringSubmatch(m)
		var count int
		if strings.Contains(sub[1], ":") {
			count = len(dvBlockX14.FindAllString(sub[3], -1))
		} else {
			count = len(dvBlock.FindAllString(sub[3], -1))
		}
		if count == 0 {
			return ""
		}
		tag := firstTag.FindString(m)
		if _, ok := attrValue(tag, "count"); ok {
			return withAttr(tag, "count", strconv.Itoa(count)) + m[len(tag):]
		}
		return m
	})
	str = emptyCFs.ReplaceAllString(str, "")
	str = emptyExt.ReplaceAllString(str, "")
	str = emptyExtLst.ReplaceAllString(str, "")
	return []byte(str)
}

// moveComments moves the comments in a comments or threaded comments part,
// and drops those on cells that were deleted.
func moveComments(x []byte, s lineShift, re *regexp.Regexp) []byte {
	return re.ReplaceAllFunc(x, func(m []byte) []byte {
		tag := firstTag.Find(m)
		v, ok := attrValue(string(tag), "ref")
		r, valid := parseRef(v)
		if !ok || !valid {
			return m
		}
		if r, ok = r.move(s); !ok {
			return nil
		}
		return append([]byte(withAttr(string(tag), "ref", r.String())), m[len(tag):]...)
	})
}

// moveNotes moves the note boxes of a sheet's comments with their cells, as a
// drawing that keeps its size, and drops those of cells that were deleted. A
// form control, with an anchor and no cell, moves as a drawing does.
func moveNotes(x []byte, s lineShift) []byte {
	return vmlShape.ReplaceAllFunc(x, func(m []byte) []byte {
		nums := map[string]int{}
		for _, sub := range vmlNumber.FindAllSubmatch(m, -1) {
			nums[string(sub[2])], _ = strconv.Atoi(string(sub[3]))
		}
		row, hasRow := nums["Row"]
		col, hasCol := nums["Column"]
		if hasRow && hasCol {
			line := row
			if s.cols {
				line = col
			}
			to, ok := s.point(line + 1)
			if !ok {
				return nil
			}
			delta := to - 1 - line
			if delta == 0 {
				return m
			}
			m = vmlNumber.ReplaceAllFunc(m, func(t []byte) []byte {
				sub := vmlNumber.FindSubmatch(t)
				if string(sub[2]) == map[bool]string{true: "Column", false: "Row"}[s.cols] {
					n, _ := strconv.Atoi(string(sub[3]))
					return []byte(string(sub[1]) + strconv.Itoa(n+delta) + string(sub[4]))
				}
				return t
			})
			return vmlAnchor.ReplaceAllFunc(m, func(t []byte) []byte {
				return moveVMLAnchor(t, s, delta)
			})
		}
		return vmlAnchor.ReplaceAllFunc(m, func(t []byte) []byte { return moveVMLAnchor(t, s, 0) })
	})
}

// moveVMLAnchor moves an x:Anchor: left column, its offset, top row, its
// offset, right column, offset, bottom row, offset, all from 0. With a delta
// the box moves by it and keeps its size; with none its edges move as a
// drawing's do.
func moveVMLAnchor(t []byte, s lineShift, delta int) []byte {
	sub := vmlAnchor.FindSubmatch(t)
	fields := strings.Split(string(sub[2]), ",")
	if len(fields) != 8 {
		return t
	}
	v := make([]int, 8)
	for i, f := range fields {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil {
			return t
		}
		v[i] = n
	}
	i, j := 2, 6
	if s.cols {
		i, j = 0, 4
	}
	if delta != 0 {
		v[i], v[j] = max(0, v[i]+delta), max(0, v[j]+delta)
	} else {
		v[i], v[i+1] = moveMarker(v[i], v[i+1], s, false)
		v[j], v[j+1] = moveMarker(v[j], v[j+1], s, true)
	}
	out := make([]string, 8)
	for k, n := range v {
		out[k] = strconv.Itoa(n)
	}
	return []byte(string(sub[1]) + strings.Join(out, ", ") + string(sub[3]))
}

// moveMarker moves a drawing's corner, at line m from 0 and off into it. The
// top or left corner moves when its line does; the bottom or right one when
// any of it is past the edit, so an insertion inside a drawing stretches it.
// A corner on a deleted line goes to the line after the deletion.
func moveMarker(m, off int, s lineShift, end bool) (int, int) {
	line := m + 1
	if s.del {
		switch {
		case line < s.at:
			return m, off
		case line < s.at+s.n:
			return s.at - 1, 0
		}
		return m - s.n, off
	}
	if line > s.at || line == s.at && (!end || off > 0) {
		return min(m+s.n, s.max()-1), off
	}
	return m, off
}

var (
	markerRow = regexp.MustCompile(`(<[A-Za-z0-9]+:row>)\s*([0-9]+)\s*(</)`)
	markerCol = regexp.MustCompile(`(<[A-Za-z0-9]+:col>)\s*([0-9]+)\s*(</)`)
	markerOff = map[bool]*regexp.Regexp{
		false: regexp.MustCompile(`<[A-Za-z0-9]+:rowOff>\s*(-?[0-9]+)\s*</`),
		true:  regexp.MustCompile(`<[A-Za-z0-9]+:colOff>\s*(-?[0-9]+)\s*</`),
	}
)

// moveDrawing moves the objects of a sheet's drawing as Excel does: with
// editAs="absolute" not at all, with "oneCell" by as much as its top left
// corner moves, keeping its size, and otherwise corner by corner.
func moveDrawing(x []byte, s lineShift) []byte {
	lineRe := markerRow
	if s.cols {
		lineRe = markerCol
	}
	return anchorEl.ReplaceAllFunc(x, func(m []byte) []byte {
		tag := string(firstTag.Find(m))
		editAs, _ := attrValue(tag, "editAs")
		if editAs == "absolute" {
			return m
		}
		oneCell := editAs == "oneCell" || strings.Contains(tag, "oneCellAnchor")
		delta, seen := 0, false
		return markerEl.ReplaceAllFunc(m, func(mk []byte) []byte {
			idx := markerEl.FindSubmatchIndex(mk)
			end := string(mk[idx[4]:idx[5]]) == "to"
			inner := mk[idx[6]:idx[7]]
			lm := lineRe.FindSubmatch(inner)
			if lm == nil {
				return mk
			}
			line, _ := strconv.Atoi(string(lm[2]))
			offRe := markerOff[s.cols]
			off, hasOff := 0, false
			if om := offRe.FindSubmatch(inner); om != nil {
				off, _ = strconv.Atoi(string(om[1]))
				hasOff = true
			}
			to, noff := line, off
			if end && oneCell && seen {
				to = max(0, line+delta)
			} else {
				to, noff = moveMarker(line, off, s, end)
				if !end {
					delta, seen = to-line, true
				}
			}
			inner = lineRe.ReplaceAllFunc(inner, func(t []byte) []byte {
				ls := lineRe.FindSubmatch(t)
				return []byte(string(ls[1]) + strconv.Itoa(to) + string(ls[3]))
			})
			if hasOff && noff != off {
				inner = offRe.ReplaceAllFunc(inner, func(o []byte) []byte {
					i := offRe.FindSubmatchIndex(o)
					return []byte(string(o[:i[2]]) + strconv.Itoa(noff) + string(o[i[3]:]))
				})
			}
			out := append([]byte{}, mk[:idx[6]]...)
			out = append(out, inner...)
			return append(out, mk[idx[7]:]...)
		})
	})
}

// moveTable moves a table's range, its filter's and its sort's.
func moveTable(x []byte, s lineShift) []byte {
	return tableRefTags.ReplaceAllFunc(x, func(tag []byte) []byte {
		v, ok := attrValue(string(tag), "ref")
		r, valid := parseRef(v)
		if !ok || !valid {
			return tag
		}
		if r, ok = r.move(s); !ok {
			return tag
		}
		return []byte(withAttr(string(tag), "ref", r.String()))
	})
}

// moveDependents moves, in the workbook the engine saved, what the engine's
// package left where it was when the edits inserted or deleted rows or
// columns. Parts it doesn't change are copied byte for byte.
func moveDependents(file string, edits []Edit) error {
	if !moved(edits) {
		return nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	parts, err := newPartReader(data)
	if err != nil {
		return err
	}
	sheets, err := sheetParts(parts)
	if err != nil {
		return err
	}
	// Parts are named as the package's directory has them, in any case.
	changed := map[string][]byte{}
	get := func(name string) ([]byte, error) {
		if b, ok := changed[strings.ToLower(name)]; ok {
			return b, nil
		}
		b, err := parts.read(name, MaxInflated)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	for _, e := range edits {
		if !lineOp(e.Op) {
			continue
		}
		s := shiftOf(e)
		for name, part := range sheets {
			b, err := get(part)
			if err != nil || b == nil {
				if err != nil {
					return err
				}
				continue
			}
			if nb := moveRules(b, name, s); !bytes.Equal(nb, b) {
				changed[strings.ToLower(part)] = nb
			}
			if !s.on(name) {
				continue
			}
			for _, rel := range parts.relsOf(part) {
				if rel.External {
					continue
				}
				var move func([]byte) []byte
				switch strings.ToLower(rel.Type) {
				case "comments":
					move = func(b []byte) []byte { return moveComments(b, s, commentEl) }
				case "threadedcomment":
					move = func(b []byte) []byte { return moveComments(b, s, threadedEl) }
				case "vmldrawing":
					move = func(b []byte) []byte { return moveNotes(b, s) }
				case "drawing":
					move = func(b []byte) []byte { return moveDrawing(b, s) }
				case "table":
					move = func(b []byte) []byte { return moveTable(b, s) }
				default:
					continue
				}
				b, err := get(rel.Target)
				if err != nil {
					return err
				}
				if b == nil {
					continue
				}
				if nb := move(b); !bytes.Equal(nb, b) {
					changed[strings.ToLower(rel.Target)] = nb
				}
			}
		}
	}
	if len(changed) == 0 {
		return nil
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return errNotZip
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for _, f := range z.File {
		b, ok := changed[strings.ToLower(f.Name)]
		if !ok {
			if err := w.Copy(f); err != nil {
				return err
			}
			continue
		}
		h := f.FileHeader
		h.CompressedSize64, h.UncompressedSize64, h.CRC32 = 0, 0, 0
		h.Method = zip.Deflate
		fw, err := w.CreateHeader(&h)
		if err != nil {
			return err
		}
		if _, err := fw.Write(b); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	return os.WriteFile(file, out.Bytes(), 0o600)
}
