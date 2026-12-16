package docs

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
)

// The features the guard counts before and after a turn: the things a person
// would notice if they went, each by a name a person can find.
const (
	FeatureSheets       = "sheets"
	FeatureSlides       = "slides"
	FeatureComments     = "comments"
	FeatureFootnotes    = "footnotes"
	FeatureEndnotes     = "endnotes"
	FeatureTables       = "tables"
	FeatureCondFormats  = "conditional formats"
	FeatureValidations  = "data validations"
	FeatureProtections  = "protections"
	FeatureDefinedNames = "defined names"
	FeatureCharts       = "charts"
	FeatureShapes       = "shapes"
	FeatureNotes        = "speaker notes"
	FeatureMedia        = "media"
	FeatureMacros       = "macros"
	FeatureWatermarks   = "watermarks"
	FeatureEmbedded     = "embedded objects"
)

// maxItemsPerFeature bounds what an inventory keeps of any one feature. Past it
// a feature is still counted, so a drop is still seen, but not every name is.
const maxItemsPerFeature = 5000

// invItem is one thing the inventory found. Key is what identifies it across a
// save; Label is how a person would find it, with the document's own words
// quoted and cut.
type invItem struct {
	Key, Label string
}

// inventory is what a document holds of each feature.
type inventory struct {
	items  map[string][]invItem
	counts map[string]int
	parts  map[string]bool
	// text is the document's paragraphs' text (see inventoryText).
	text []string
}

func newInventory() *inventory {
	return &inventory{items: map[string][]invItem{}, counts: map[string]int{}, parts: map[string]bool{}}
}

func (inv *inventory) add(feature, key, label string) {
	inv.counts[feature]++
	if len(inv.items[feature]) < maxItemsPerFeature {
		inv.items[feature] = append(inv.items[feature], invItem{Key: key, Label: label})
	}
}

// takeInventory reads a checked package's features. It streams every part, so a
// large sheet costs time and not memory.
func takeInventory(format Format, pkg *Package, parts *partReader) (*inventory, error) {
	inv := newInventory()
	types := map[string]string{}
	for _, p := range pkg.Parts {
		inv.parts[p.Name] = true
		types[p.Name] = strings.ToLower(p.ContentType)
	}
	for _, m := range pkg.Macros {
		inv.add(FeatureMacros, m.Part, "macro project "+quote(m.Part, 80))
	}
	names := sortedParts(pkg)
	for _, name := range names {
		low := strings.ToLower(name)
		switch {
		case strings.Contains(low, "/media/"):
			inv.add(FeatureMedia, name, quote(name, 80))
		case strings.Contains(low, "/embeddings/"):
			inv.add(FeatureEmbedded, name, quote(name, 80))
		case strings.Contains(types[name], "drawingml.chart+xml"):
			title, err := chartTitle(parts, name)
			if err != nil {
				return nil, err
			}
			label := "chart " + quote(name, 80)
			if title != "" {
				label = "chart " + quote(title, 60)
			}
			inv.add(FeatureCharts, name, label)
		}
	}
	var err error
	switch format {
	case Excel:
		err = inventoryExcel(inv, types, parts)
	case Word:
		err = inventoryWord(inv, types, names, parts)
	case PowerPoint:
		err = inventoryDeck(inv, types, parts)
	}
	if err != nil {
		return nil, err
	}
	inv.text = inventoryText(format, parts)
	return inv, nil
}

func sortedParts(pkg *Package) []string {
	out := make([]string, 0, len(pkg.Parts))
	for _, p := range pkg.Parts {
		out = append(out, p.Name)
	}
	sort.Strings(out)
	return out
}

// stream reads a part token by token, calling start with each element and the
// local names of those around it. Character data goes to text, if set.
func stream(parts *partReader, name string, start func(stack []string, se xml.StartElement), text func(stack []string, s string), end func(stack []string)) error {
	data, err := parts.read(name, MaxInflated)
	if err != nil || data == nil {
		return err
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	var stack []string
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errorf(Unreadable, "A part of this document (%s) isn't valid XML.", path.Base(name))
		}
		switch t := tok.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
			if start != nil {
				start(stack, t)
			}
		case xml.CharData:
			if text != nil && len(stack) > 0 {
				text(stack, string(t))
			}
		case xml.EndElement:
			if end != nil {
				end(stack)
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
}

func in(stack []string, name string) bool {
	for _, s := range stack {
		if s == name {
			return true
		}
	}
	return false
}

func chartTitle(parts *partReader, name string) (string, error) {
	var b strings.Builder
	err := stream(parts, name, nil, func(stack []string, s string) {
		if stack[len(stack)-1] == "t" && in(stack, "title") && b.Len() < 200 {
			b.WriteString(s)
		}
	}, nil)
	return oneLine(b.String(), 60), err
}

// --- Excel

func inventoryExcel(inv *inventory, types map[string]string, parts *partReader) error {
	const wbPart = "xl/workbook.xml"
	type sheetRef struct{ name, rid string }
	var sheets []sheetRef
	err := stream(parts, wbPart, func(stack []string, se xml.StartElement) {
		switch se.Name.Local {
		case "sheet":
			sheets = append(sheets, sheetRef{attr(se, "name"), attrNS(se, "id")})
		case "definedName":
			n := attr(se, "name")
			key := n
			if s := attr(se, "localSheetId"); s != "" {
				key = n + "@" + s
			}
			// Excel's own names (_xlnm.Print_Area and the like) follow the sheet.
			inv.add(FeatureDefinedNames, key, "defined name "+quote(n, 60))
		case "workbookProtection":
			inv.add(FeatureProtections, "workbook", "the workbook's protection")
		}
	}, nil, nil)
	if err != nil {
		return err
	}
	for _, sh := range sheets {
		inv.add(FeatureSheets, sh.name, "sheet "+quote(sh.name, 60))
		r, ok := parts.rel(wbPart, sh.rid)
		if !ok || r.External {
			continue
		}
		if err := inventorySheet(inv, parts, sh.name, r.Target); err != nil {
			return err
		}
	}
	for name, ct := range types {
		if strings.Contains(ct, "threadedcomments+xml") {
			if err := stream(parts, name, func(stack []string, se xml.StartElement) {
				if se.Name.Local == "threadedComment" {
					inv.add(FeatureComments, "thread:"+attr(se, "id"), "threaded comment at "+quote(attr(se, "ref"), 20))
				}
			}, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func inventorySheet(inv *inventory, parts *partReader, sheet, part string) error {
	at := func(ref string) string { return quote(sheet+"!"+ref, 80) }
	err := stream(parts, part, func(stack []string, se xml.StartElement) {
		switch se.Name.Local {
		case "conditionalFormatting":
			ref := attr(se, "sqref")
			inv.add(FeatureCondFormats, sheet+"!"+ref, "conditional format on "+at(ref))
		case "dataValidation":
			ref := attr(se, "sqref")
			inv.add(FeatureValidations, sheet+"!"+ref, "data validation on "+at(ref))
		case "sheetProtection":
			inv.add(FeatureProtections, "sheet:"+sheet, "the protection of sheet "+quote(sheet, 60))
		}
	}, nil, nil)
	if err != nil {
		return err
	}
	for _, r := range parts.relOfType(part, "table") {
		if err := stream(parts, r.Target, func(stack []string, se xml.StartElement) {
			if len(stack) == 1 && se.Name.Local == "table" {
				n := attr(se, "displayName")
				if n == "" {
					n = attr(se, "name")
				}
				inv.add(FeatureTables, n, "table "+quote(n, 60)+" on sheet "+quote(sheet, 60))
			}
		}, nil, nil); err != nil {
			return err
		}
	}
	for _, r := range parts.relOfType(part, "comments") {
		if err := stream(parts, r.Target, func(stack []string, se xml.StartElement) {
			if se.Name.Local == "comment" {
				ref := attr(se, "ref")
				inv.add(FeatureComments, sheet+"!"+ref, "comment on "+at(ref))
			}
		}, nil, nil); err != nil {
			return err
		}
	}
	for _, r := range parts.relOfType(part, "drawing") {
		if err := shapesIn(inv, parts, r.Target, " on sheet "+quote(sheet, 60)); err != nil {
			return err
		}
	}
	return nil
}

// shapesIn counts the named shapes of a drawing: a sheet's, or a slide's.
func shapesIn(inv *inventory, parts *partReader, part, where string) error {
	return stream(parts, part, func(stack []string, se xml.StartElement) {
		if se.Name.Local != "cNvPr" || len(stack) < 3 {
			return
		}
		switch stack[len(stack)-3] {
		case "sp", "cxnSp":
		default:
			return
		}
		n := attr(se, "name")
		inv.add(FeatureShapes, part+"#"+attr(se, "id")+"#"+n, "shape "+quote(n, 60)+where)
	}, nil, nil)
}

// attrNS is an attribute by its local name, whatever its namespace: r:id is
// "id" in the relationships namespace.
func attrNS(se xml.StartElement, local string) string {
	for _, a := range se.Attr {
		if a.Name.Local == local && a.Name.Space != "" {
			return a.Value
		}
	}
	return attr(se, local)
}

// --- Word

func inventoryWord(inv *inventory, types map[string]string, names []string, parts *partReader) error {
	for _, name := range names {
		ct := types[name]
		var err error
		switch {
		case strings.Contains(ct, "document.main+xml") || strings.Contains(ct, "document.macroenabled.main+xml") || strings.Contains(ct, "template.main+xml"):
			err = wordBody(inv, parts, name)
		case strings.Contains(ct, "wordprocessingml.comments+xml"):
			err = wordNotes(inv, parts, name, "comment", FeatureComments)
		case strings.Contains(ct, "wordprocessingml.footnotes+xml"):
			err = wordNotes(inv, parts, name, "footnote", FeatureFootnotes)
		case strings.Contains(ct, "wordprocessingml.endnotes+xml"):
			err = wordNotes(inv, parts, name, "endnote", FeatureEndnotes)
		case strings.Contains(ct, "wordprocessingml.settings+xml"):
			err = stream(parts, name, func(stack []string, se xml.StartElement) {
				switch se.Name.Local {
				case "documentProtection":
					inv.add(FeatureProtections, "document", "the document's protection")
				case "writeProtection":
					inv.add(FeatureProtections, "write", "the document's write protection")
				}
			}, nil, nil)
		case strings.Contains(ct, "wordprocessingml.header+xml"):
			err = stream(parts, name, func(stack []string, se xml.StartElement) {
				if se.Name.Local == "textpath" {
					s := attr(se, "string")
					inv.add(FeatureWatermarks, name+"#"+s, "watermark "+quote(s, 60)+" in a header")
				}
			}, nil, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// wordBody counts the body's tables, by their first row's text, and its
// drawings, by name.
func wordBody(inv *inventory, parts *partReader, name string) error {
	type table struct {
		text  strings.Builder
		rows  int
		depth int
	}
	var open []*table
	ordinal := 0
	return stream(parts, name, func(stack []string, se xml.StartElement) {
		switch se.Name.Local {
		case "tbl":
			open = append(open, &table{depth: len(stack)})
		case "tr":
			if len(open) > 0 && len(stack) == open[len(open)-1].depth+1 {
				open[len(open)-1].rows++
			}
		case "docPr":
			n := attr(se, "name")
			inv.add(FeatureShapes, n+"#"+attr(se, "id"), "drawing "+quote(n, 60))
		}
	}, func(stack []string, s string) {
		if len(open) > 0 && stack[len(stack)-1] == "t" {
			t := open[len(open)-1]
			if t.rows <= 1 && t.text.Len() < 200 {
				if t.text.Len() > 0 && in(stack, "tc") {
					t.text.WriteString(" ")
				}
				t.text.WriteString(s)
			}
		}
	}, func(stack []string) {
		if stack[len(stack)-1] != "tbl" || len(open) == 0 {
			return
		}
		t := open[len(open)-1]
		open = open[:len(open)-1]
		ordinal++
		head := oneLine(t.text.String(), 50)
		label := fmt.Sprintf("table %d", ordinal)
		if head != "" {
			label += " (starting " + quote(head, 50) + ")"
		}
		// The first row's text is what identifies a table: tables have no names,
		// and an ordinal moves when one before it goes.
		inv.add(FeatureTables, "tbl:"+head, label)
	})
}

// wordNotes counts comments, footnotes or endnotes by their id, labelled with
// their first words. Word's separator notes aren't a person's.
func wordNotes(inv *inventory, parts *partReader, name, el, feature string) error {
	var id, author string
	var text strings.Builder
	open := false
	return stream(parts, name, func(stack []string, se xml.StartElement) {
		if se.Name.Local == el && len(stack) == 2 {
			if t := attr(se, "type"); t != "" && t != "normal" {
				return
			}
			id, author, open = attr(se, "id"), attr(se, "author"), true
			text.Reset()
		}
	}, func(stack []string, s string) {
		if open && stack[len(stack)-1] == "t" && text.Len() < 200 {
			text.WriteString(s)
		}
	}, func(stack []string) {
		if !open || len(stack) != 2 || stack[1] != el {
			return
		}
		open = false
		label := el
		if author != "" {
			label += " by " + quote(author, 40)
		}
		if t := oneLine(text.String(), 50); t != "" {
			label += " (" + quote(t, 50) + ")"
		}
		inv.add(feature, el+":"+id, label)
	})
}

// --- PowerPoint

func inventoryDeck(inv *inventory, types map[string]string, parts *partReader) error {
	const pres = "ppt/presentation.xml"
	var rids []string
	if err := stream(parts, pres, func(stack []string, se xml.StartElement) {
		if se.Name.Local == "sldId" {
			rids = append(rids, attrNS(se, "id"))
		}
	}, nil, nil); err != nil {
		return err
	}
	for i, rid := range rids {
		r, ok := parts.rel(pres, rid)
		if !ok || r.External {
			continue
		}
		where := fmt.Sprintf(" on slide %d", i+1)
		// A slide is its part: moving one keeps it, deleting one loses it.
		inv.add(FeatureSlides, r.Target, fmt.Sprintf("slide %d", i+1))
		if err := deckSlide(inv, parts, r.Target, where); err != nil {
			return err
		}
		for _, n := range parts.relOfType(r.Target, "notesSlide") {
			inv.add(FeatureNotes, n.Target, fmt.Sprintf("the speaker notes of slide %d", i+1))
		}
		for _, c := range parts.relOfType(r.Target, "comments") {
			if err := stream(parts, c.Target, func(stack []string, se xml.StartElement) {
				if se.Name.Local == "cm" {
					id := attr(se, "idx")
					if id == "" {
						id = attr(se, "id")
					}
					inv.add(FeatureComments, c.Target+"#"+id, "comment"+where)
				}
			}, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func deckSlide(inv *inventory, parts *partReader, part, where string) error {
	var frameKey, frameName string
	return stream(parts, part, func(stack []string, se xml.StartElement) {
		switch {
		case se.Name.Local == "tbl" && in(stack, "graphicFrame"):
			inv.add(FeatureTables, frameKey, "table "+quote(frameName, 60)+where)
		case se.Name.Local != "cNvPr" || len(stack) < 3:
		case stack[len(stack)-3] == "sp" || stack[len(stack)-3] == "cxnSp":
			n := attr(se, "name")
			inv.add(FeatureShapes, part+"#"+attr(se, "id")+"#"+n, "shape "+quote(n, 60)+where)
		case stack[len(stack)-3] == "graphicFrame":
			frameName = attr(se, "name")
			frameKey = part + "#" + attr(se, "id") + "#" + frameName
		}
	}, nil, nil)
}
