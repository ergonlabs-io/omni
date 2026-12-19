package docs

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A workbook's view: for each sheet in order, an item naming it, then one item
// a row, anchored as Sheet!5:5, holding each cell with its value and formula,
// then the sheet's comments and the text of shapes drawn on it.

type xlStyle struct {
	numFmt string
	font   rgb
	size   float64
	fill   rgb
}

type workbook struct {
	d       *document
	parts   *partReader
	theme   theme
	strings []string
	styles  []xlStyle
	// date1904 is a workbook that counts its dates from 1904, as old Mac Excel did.
	date1904 bool
}

func viewExcel(d *document, parts *partReader) error {
	const main = "xl/workbook.xml"
	wb := &workbook{d: d, parts: parts, theme: theme{}}
	n, err := parts.dom(main)
	if err != nil || n == nil {
		return errorf(Unreadable, "This workbook's main part can't be read.")
	}
	if v := n.child("workbookPr").attr("date1904"); v == "1" || v == "true" {
		wb.date1904 = true
	}
	if t := parts.relOfType(main, "theme"); len(t) > 0 {
		if tn, err := parts.dom(t[0].Target); err == nil && tn != nil {
			wb.theme = readTheme(tn)
		}
	}
	if s := parts.relOfType(main, "sharedStrings"); len(s) > 0 {
		if err := wb.readStrings(s[0].Target); err != nil {
			return err
		}
	}
	if s := parts.relOfType(main, "styles"); len(s) > 0 {
		if err := wb.readStyles(s[0].Target); err != nil {
			return err
		}
	}
	sheets := n.path("sheets").children("sheet")
	for i, s := range sheets {
		name := s.attr("name")
		var label string
		switch s.attr("state") {
		case "hidden":
			label = LabelSheet
		case "veryHidden":
			label = LabelVeryHidden
		}
		r, ok := parts.rel(main, s.rid())
		kind := "sheet"
		if ok && !strings.EqualFold(r.Type, "worksheet") {
			kind = r.Type
		}
		head := ViewItem{Anchor: sheetRef(name), Kind: "sheet", Spans: []Span{{Text: fmt.Sprintf("%s %d of %d", kind, i+1, len(sheets))}}}
		if label != "" {
			head.Spans[0].Labels = []string{label}
		}
		d.items = append(d.items, head)
		if !ok || r.External || !strings.EqualFold(r.Type, "worksheet") {
			continue
		}
		var sheetLabels []string
		if label != "" {
			sheetLabels = []string{label}
		}
		if err := wb.sheet(name, r.Target, sheetLabels); err != nil {
			return err
		}
	}
	return nil
}

// sheetRef is a sheet's name as a formula writes it, quoted when it must be.
func sheetRef(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, name)
	if plainSheet.MatchString(name) {
		return name
	}
	return "'" + strings.ReplaceAll(name, "'", "''") + "'"
}

var plainSheet = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)

// readStrings reads the shared strings as a stream: the table grows with the
// workbook. Phonetic runs are guides for reading, not the text.
func (wb *workbook) readStrings(name string) error {
	data, err := wb.parts.read(name, MaxInflated)
	if err != nil || data == nil {
		return err
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var cur strings.Builder
	in := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errorf(Unreadable, "This workbook's shared strings aren't valid XML.")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				cur.Reset()
				in = true
			case "rPh":
				if err := dec.Skip(); err != nil {
					return errorf(Unreadable, "This workbook's shared strings aren't valid XML.")
				}
			case "t":
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return errorf(Unreadable, "This workbook's shared strings aren't valid XML.")
				}
				if in {
					cur.WriteString(s)
				}
			}
		case xml.EndElement:
			if t.Name.Local == "si" {
				wb.strings = append(wb.strings, cur.String())
				in = false
			}
		}
	}
}

var builtinFormats = map[string]string{"0": "General", "49": "@",
	// The built-in date and time formats, which a file names by id alone.
	"14": "mm-dd-yy", "15": "d-mmm-yy", "16": "d-mmm", "17": "mmm-yy", "18": "h:mm AM/PM", "19": "h:mm:ss AM/PM",
	"20": "h:mm", "21": "h:mm:ss", "22": "m/d/yy h:mm", "45": "mm:ss", "47": "mmss.0"}

func (wb *workbook) readStyles(name string) error {
	n, err := wb.parts.dom(name)
	if err != nil || n == nil {
		return err
	}
	formats := map[string]string{}
	for k, v := range builtinFormats {
		formats[k] = v
	}
	for _, f := range n.path("numFmts").children("numFmt") {
		formats[f.attr("numFmtId")] = f.attr("formatCode")
	}
	type font struct {
		colour rgb
		size   float64
	}
	var fonts []font
	for _, f := range n.path("fonts").children("font") {
		var x font
		x.colour = wb.colour(f.child("color"))
		x.size, _ = strconv.ParseFloat(f.child("sz").attr("val"), 64)
		fonts = append(fonts, x)
	}
	var fills []rgb
	for _, f := range n.path("fills").children("fill") {
		var c rgb
		if p := f.child("patternFill"); p != nil && p.attr("patternType") == "solid" {
			c = wb.colour(p.child("fgColor"))
		}
		fills = append(fills, c)
	}
	for _, x := range n.path("cellXfs").children("xf") {
		var s xlStyle
		s.numFmt = formats[x.attr("numFmtId")]
		if i, err := strconv.Atoi(x.attr("fontId")); err == nil && i >= 0 && i < len(fonts) {
			s.font, s.size = fonts[i].colour, fonts[i].size
		}
		if i, err := strconv.Atoi(x.attr("fillId")); err == nil && i >= 0 && i < len(fills) {
			s.fill = fills[i]
		}
		wb.styles = append(wb.styles, s)
	}
	return nil
}

// xlTheme is the order SpreadsheetML numbers theme colours in.
var xlTheme = []string{"lt1", "dk1", "lt2", "dk2", "accent1", "accent2", "accent3", "accent4", "accent5", "accent6", "hlink", "folHlink"}

func (wb *workbook) colour(n *node) rgb {
	if n == nil {
		return rgb{}
	}
	if v := n.attr("rgb"); v != "" {
		return parseHex(v)
	}
	if v := n.attr("theme"); v != "" {
		if i, err := strconv.Atoi(v); err == nil && i >= 0 && i < len(xlTheme) {
			if c, ok := wb.theme[xlTheme[i]]; ok {
				return c
			}
			if i == 0 {
				return white
			}
		}
		return rgb{}
	}
	switch n.attr("indexed") {
	case "1", "9", "65":
		return white
	case "0", "8", "64":
		return rgb{0, 0, 0, true}
	}
	return rgb{}
}

type cell struct {
	ref, typ, style string
	formula, value  string
	shared, master  string // a shared formula's group and, for the group, its first cell
	array           bool
	inline          strings.Builder
}

// sheet reads one worksheet as a stream.
func (wb *workbook) sheet(name, part string, labels []string) error {
	data, err := wb.parts.read(part, MaxInflated)
	if err != nil || data == nil {
		return err
	}
	ref := sheetRef(name)
	bad := errorf(Unreadable, "A sheet of this workbook isn't valid XML.")
	dec := xml.NewDecoder(bytes.NewReader(data))
	type span struct{ min, max int }
	var (
		hiddenCols []span
		row        *ViewItem
		rowLabels  []string
		rowNum     string
		c          *cell
		masters    = map[string]string{}
		first      bool
	)
	colHidden := func(col int) bool {
		for _, s := range hiddenCols {
			if col >= s.min && col <= s.max {
				return true
			}
		}
		return false
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return bad
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "col":
				if on(attrOf(t, "hidden")) || attrOf(t, "width") == "0" {
					lo, _ := strconv.Atoi(attrOf(t, "min"))
					hi, _ := strconv.Atoi(attrOf(t, "max"))
					hiddenCols = append(hiddenCols, span{lo, hi})
				}
			case "row":
				rowNum = attrOf(t, "r")
				rowLabels = append([]string(nil), labels...)
				if on(attrOf(t, "hidden")) || (attrOf(t, "ht") == "0" && on(attrOf(t, "customHeight"))) {
					rowLabels = append(rowLabels, LabelRow)
				}
				row = &ViewItem{Kind: "row"}
				first = true
			case "c":
				c = &cell{ref: attrOf(t, "r"), typ: attrOf(t, "t"), style: attrOf(t, "s")}
			case "f":
				if c == nil {
					break
				}
				var f string
				ft, si := attrOf(t, "t"), attrOf(t, "si")
				ref := attrOf(t, "ref")
				if err := dec.DecodeElement(&f, &t); err != nil {
					return bad
				}
				c.formula = f
				c.array = ft == "array"
				if ft == "shared" {
					c.shared = si
					if f != "" && ref != "" {
						masters[si] = c.ref
					} else if f == "" {
						c.master = masters[si]
					}
				}
			case "v":
				if c == nil {
					break
				}
				if err := dec.DecodeElement(&c.value, &t); err != nil {
					return bad
				}
			case "t":
				if c == nil {
					break
				}
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil {
					return bad
				}
				c.inline.WriteString(s)
			case "rPh":
				if err := dec.Skip(); err != nil {
					return bad
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "c":
				if c == nil || row == nil {
					c = nil
					break
				}
				text, ok := wb.cellText(c)
				if ok {
					ls := append([]string(nil), rowLabels...)
					if col := colOf(c.ref); col > 0 && colHidden(col) {
						ls = append(ls, LabelColumn)
					}
					ls = append(ls, wb.cellHidden(c)...)
					if !first {
						row.Spans = append(row.Spans, Span{Text: " | ", Labels: rowLabels})
					}
					first = false
					row.Spans = append(row.Spans, Span{Text: c.ref + " " + text, Labels: ls})
				}
				c = nil
			case "row":
				if row != nil && len(row.Spans) > 0 {
					row.Anchor = ref + "!" + rowNum + ":" + rowNum
					wb.d.items = append(wb.d.items, *row)
				}
				row = nil
			}
		}
	}
	if err := wb.comments(ref, part, labels); err != nil {
		return err
	}
	return wb.drawings(ref, part, labels)
}

// cellText is a cell as the view shows it: its value, and its formula before
// the value. A cell with neither is left out.
func (wb *workbook) cellText(c *cell) (string, bool) {
	var v string
	switch c.typ {
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(c.value))
		if err == nil && i >= 0 && i < len(wb.strings) {
			v = wb.strings[i]
		}
	case "inlineStr":
		v = c.inline.String()
	case "b":
		v = map[string]string{"1": "TRUE", "0": "FALSE"}[strings.TrimSpace(c.value)]
	case "", "n":
		v = c.value
		if d := wb.dateText(c); d != "" {
			v = d + " (" + strings.TrimSpace(c.value) + ")"
		}
	default:
		v = c.value
	}
	var f string
	switch {
	case c.formula != "" && c.array:
		f = "{=" + c.formula + "}"
	case c.formula != "":
		f = "=" + c.formula
	case c.shared != "" && c.master != "":
		f = "=(the formula of " + c.master + ", shifted)"
	case c.shared != "":
		f = "=(a shared formula)"
	}
	switch {
	case f != "" && v != "":
		return f + " → " + v, true
	case f != "":
		return f + " → (no value saved)", true
	case v != "":
		return v, true
	}
	return "", false
}

// dateText is a number with a date or time format as a date a person reads,
// 2027-03-15 or 2027-06-30 23:30, so a model need not turn day numbers into dates
// itself: testing caught one comparing them wrongly. Empty for any other cell.
func (wb *workbook) dateText(c *cell) string {
	i, err := strconv.Atoi(c.style)
	if err != nil || i < 0 || i >= len(wb.styles) || !isDateFormat(wb.styles[i].numFmt) {
		return ""
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(c.value), 64)
	if err != nil || n < 0 || n >= 2958466 || math.IsNaN(n) {
		return ""
	}
	day := math.Floor(n)
	secs := int(math.Round((n - day) * 86400))
	if secs == 86400 {
		day, secs = day+1, 0
	}
	clock := fmt.Sprintf("%02d:%02d", secs/3600, secs/60%60)
	if secs%60 != 0 {
		clock += fmt.Sprintf(":%02d", secs%60)
	}
	if day == 0 && !wb.date1904 {
		return clock // a time with no date
	}
	var t time.Time
	switch {
	case wb.date1904:
		t = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(day))
	case day < 60:
		t = time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(day))
	case day == 60:
		return "" // 29 February 1900, a day Excel counts that never was
	default:
		t = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC).AddDate(0, 0, int(day))
	}
	if secs == 0 {
		return t.Format("2006-01-02")
	}
	return t.Format("2006-01-02") + " " + clock
}

var elapsed = regexp.MustCompile(`(?i)\[(h+|m+|s+)\]`)

// isDateFormat reports whether a number format's first section draws a date or a
// time. Quoted text, escaped characters, fills, padding and bracketed parts are
// skipped; an elapsed time such as [h]:mm is a duration, not a date.
func isDateFormat(code string) bool {
	section := splitFormat(code)[0]
	if elapsed.MatchString(section) {
		return false
	}
	quoted, bracket, skip := false, false, false
	for _, r := range section {
		switch {
		case skip:
			skip = false
		case quoted:
			quoted = r != '"'
		case bracket:
			bracket = r != ']'
		case r == '"':
			quoted = true
		case r == '[':
			bracket = true
		case r == '\\' || r == '_' || r == '*':
			skip = true
		case strings.ContainsRune("yYdDhHsSmM", r):
			return true
		}
	}
	return false
}

// cellHidden is what about a cell's style hides it: a number format with
// nothing in the section its value falls in, a font the colour of the fill,
// or a font under 2 pt.
func (wb *workbook) cellHidden(c *cell) []string {
	i, err := strconv.Atoi(c.style)
	if err != nil || i < 0 || i >= len(wb.styles) {
		i = 0
		if len(wb.styles) == 0 {
			return nil
		}
	}
	s := wb.styles[i]
	var out []string
	if emptySection(s.numFmt, c) {
		out = append(out, LabelNumFmt)
	}
	if s.size > 0 && s.size < 2 {
		out = append(out, LabelTiny)
	}
	if l := colourLabel(s.font, s.fill); l != "" {
		out = append(out, l)
	}
	return out
}

// emptySection reports whether a number format draws nothing for the cell's
// value: ";;;" hides everything, and an empty section hides what falls in it.
func emptySection(code string, c *cell) bool {
	if !strings.Contains(code, ";") {
		return false
	}
	sections := splitFormat(code)
	text := c.typ == "s" || c.typ == "inlineStr" || c.typ == "str" || c.typ == "e"
	var s string
	switch {
	case text:
		if len(sections) < 4 {
			return false
		}
		s = sections[3]
	default:
		n, err := strconv.ParseFloat(strings.TrimSpace(c.value), 64)
		switch {
		case err != nil:
			return false
		case n > 0:
			s = sections[0]
		case n < 0 && len(sections) > 1:
			s = sections[1]
		case n == 0 && len(sections) > 2:
			s = sections[2]
		default:
			s = sections[0]
		}
	}
	return strings.TrimSpace(s) == ""
}

// splitFormat splits a number format at the semicolons outside quotes.
func splitFormat(code string) []string {
	var out []string
	var cur strings.Builder
	quoted, escaped := false, false
	for _, r := range code {
		switch {
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true
		case r == '"':
			quoted = !quoted
		case r == ';' && !quoted:
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	return append(out, cur.String())
}

// colOf is a cell reference's column, from 1.
func colOf(ref string) int {
	n := 0
	for _, r := range ref {
		if r >= 'A' && r <= 'Z' {
			n = n*26 + int(r-'A'+1)
		} else if r >= 'a' && r <= 'z' {
			n = n*26 + int(r-'a'+1)
		} else {
			break
		}
	}
	return n
}

// comments are the sheet's notes and comments, each anchored at its cell.
func (wb *workbook) comments(ref, part string, labels []string) error {
	for _, r := range wb.parts.relOfType(part, "comments") {
		n, err := wb.parts.dom(r.Target)
		if err != nil || n == nil {
			return err
		}
		var authors []string
		for _, a := range n.path("authors").children("author") {
			authors = append(authors, a.text)
		}
		for _, c := range n.path("commentList").children("comment") {
			text := textOf(c.child("text"), "rPh")
			if i, err := strconv.Atoi(c.attr("authorId")); err == nil && i >= 0 && i < len(authors) && authors[i] != "" {
				text = authors[i] + ": " + text
			}
			ls := append(append([]string(nil), labels...), LabelComment)
			wb.d.items = append(wb.d.items, ViewItem{Anchor: ref + "!" + sheetCell(c.attr("ref")), Kind: "comment", Spans: []Span{{Text: text, Labels: ls}}})
		}
	}
	return nil
}

func sheetCell(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// drawings are text boxes and shapes drawn over the sheet.
func (wb *workbook) drawings(ref, part string, labels []string) error {
	for _, r := range wb.parts.relOfType(part, "drawing") {
		n, err := wb.parts.dom(r.Target)
		if err != nil || n == nil {
			return err
		}
		var walk func(n *node, hidden bool)
		walk = func(n *node, hidden bool) {
			for _, k := range n.kids {
				switch k.name {
				case "sp", "pic", "grpSp", "graphicFrame", "cxnSp":
				default:
					walk(k, hidden)
					continue
				}
				nv := firstDesc(k, "cNvPr")
				h := hidden || on(nv.attr("hidden"))
				ls := append([]string(nil), labels...)
				if h {
					ls = append(ls, LabelShape)
				}
				var spans []Span
				if body := k.child("txBody"); body != nil {
					spans = drawingText(body, ls, nil)
				}
				if alt := strings.TrimSpace(nv.attr("descr") + " " + nv.attr("title")); alt != "" {
					spans = append(spans, altSpans(alt, ls))
				}
				if hasText(spans) {
					wb.d.items = append(wb.d.items, ViewItem{Anchor: ref + ".shape" + nv.attr("id"), Kind: "shape", Style: nv.attr("name"), Spans: spans})
				}
				if k.name == "graphicFrame" {
					if text := wb.chartText(r.Target, k); text != "" {
						wb.d.items = append(wb.d.items, ViewItem{Anchor: ref + ".chart" + nv.attr("id"), Kind: "chart", Style: nv.attr("name"), Spans: []Span{{Text: text, Labels: ls}}})
					}
				}
				if k.name == "grpSp" {
					walk(k, h)
				}
			}
		}
		walk(n, false)
	}
	return nil
}

// chartText says a chart in a drawing in words: its kind, its title and the cells it
// draws, so a person and the model both see that the sheet has one, and a diff can say it
// was added. A frame that isn't a chart, or whose chart can't be read, says nothing.
func (wb *workbook) chartText(drawing string, frame *node) string {
	c := firstDesc(frame, "chart")
	if c == nil {
		return ""
	}
	r, ok := wb.parts.rel(drawing, c.rid())
	if !ok || r.External {
		return ""
	}
	cn, err := wb.parts.dom(r.Target)
	if err != nil || cn == nil {
		return ""
	}
	kind := "chart"
	var cells []string
	cn.walk(func(x *node) bool {
		switch x.name {
		case "barChart":
			kind = "column chart"
			if x.child("barDir").attr("val") == "bar" {
				kind = "bar chart"
			}
		case "lineChart", "line3DChart":
			kind = "line chart"
		case "pieChart", "pie3DChart", "doughnutChart":
			kind = "pie chart"
		case "areaChart":
			kind = "area chart"
		case "scatterChart":
			kind = "scatter chart"
		case "f":
			if f := strings.TrimSpace(x.text); f != "" {
				cells = append(cells, strings.ReplaceAll(f, "$", ""))
			}
		}
		return true
	})
	out := kind
	if t := firstDesc(cn, "title"); t != nil {
		if title := strings.TrimSpace(textOf(t)); title != "" {
			out += " “" + title + "”"
		}
	}
	if len(cells) > 0 {
		out += " of " + strings.Join(cells, ", ")
	}
	return out
}

// textOf is the text of every t under n, leaving out the elements named.
func textOf(n *node, skip ...string) string {
	var b strings.Builder
	n.walk(func(x *node) bool {
		for _, s := range skip {
			if x.name == s {
				return false
			}
		}
		if x.name == "t" {
			b.WriteString(x.text)
		}
		return true
	})
	return b.String()
}

func firstDesc(n *node, name string) *node {
	var found *node
	n.walk(func(x *node) bool {
		if found != nil {
			return false
		}
		if x.name == name {
			found = x
			return false
		}
		return true
	})
	return found
}
