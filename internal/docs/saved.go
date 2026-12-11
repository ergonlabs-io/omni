package docs

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// What an engine saved is mended or refused here, after the edit and before
// omni's checks, for two faults of the engines.
//
// BetterOffice gives a tracked change's deletion and insertion the same w:id,
// which the schema doesn't allow and Word may "repair" on open. Each revision
// that repeats an id seen earlier gets one of its own, above every id in use, so
// nothing that was right is touched.
//
// A workbook must come back with a value cached for every formula: a person
// opening it, and every tool that reads it without calculating, sees the cache.
// BetterOffice recalculates on save, so a formula with none is refused rather
// than passed on empty, as openpyxl leaves every one.

const wordML = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"

// revisionTags are the elements of a tracked change that carry an id of their
// own. Ranges (moveFromRangeStart and the like) pair by id, so they are left be.
var revisionTags = map[string]bool{
	"ins": true, "del": true, "moveFrom": true, "moveTo": true,
	"rPrChange": true, "pPrChange": true, "sectPrChange": true, "tblPrChange": true,
	"trPrChange": true, "tcPrChange": true, "tblGridChange": true, "numberingChange": true,
	"cellIns": true, "cellDel": true, "cellMerge": true,
}

// wordStories are the parts a tracked change can be in.
func wordStory(name string) bool {
	n := strings.ToLower(name)
	if !strings.HasPrefix(n, "word/") || strings.Contains(n[5:], "/") || !strings.HasSuffix(n, ".xml") {
		return false
	}
	base := strings.TrimSuffix(n[5:], ".xml")
	for _, p := range []string{"document", "header", "footer", "footnotes", "endnotes", "comments"} {
		if strings.HasPrefix(base, p) {
			return true
		}
	}
	return false
}

// uniqueRevisions rewrites the Word document at file so that no two tracked
// changes share an id. It reports how many it renumbered. Parts it doesn't change
// are copied byte for byte, compressed as they were.
func uniqueRevisions(file string) (int, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return 0, errNotZip
	}
	var stories []*zip.File
	for _, f := range z.File {
		if wordStory(f.Name) {
			stories = append(stories, f)
		}
	}
	parts := map[string][]byte{}
	highest := 0
	for _, f := range stories {
		b, err := readAll(f)
		if err != nil {
			return 0, err
		}
		parts[f.Name] = b
		ids, err := annotationIDs(b)
		if err != nil {
			return 0, err
		}
		for _, id := range ids {
			highest = max(highest, id)
		}
	}
	seen := map[string]bool{}
	changed := map[string][]byte{}
	renumbered := 0
	for _, f := range stories {
		b, n, err := renumber(parts[f.Name], seen, &highest)
		if err != nil {
			return 0, err
		}
		if n > 0 {
			changed[f.Name] = b
			renumbered += n
		}
	}
	if renumbered == 0 {
		return 0, nil
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for _, f := range z.File {
		b, ok := changed[f.Name]
		if !ok {
			if err := w.Copy(f); err != nil {
				return 0, err
			}
			continue
		}
		h := f.FileHeader
		h.CompressedSize64, h.UncompressedSize64, h.CRC32 = 0, 0, 0
		h.Method = zip.Deflate
		fw, err := w.CreateHeader(&h)
		if err != nil {
			return 0, err
		}
		if _, err := fw.Write(b); err != nil {
			return 0, err
		}
	}
	if err := w.Close(); err != nil {
		return 0, err
	}
	return renumbered, os.WriteFile(file, out.Bytes(), 0o600)
}

func readAll(f *zip.File) ([]byte, error) {
	if f.UncompressedSize64 > uint64(MaxInflated) {
		return nil, errTooBig
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, MaxInflated))
}

// annotationIDs are the numeric w:id values in a part, of any kind of element.
func annotationIDs(b []byte) ([]int, error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var ids []int
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return ids, nil
		}
		if err != nil {
			return nil, errorf(Failed, "What the document engine saved isn't valid XML, so it was discarded.")
		}
		if t, ok := tok.(xml.StartElement); ok {
			if v, ok := wordID(t); ok {
				if n, err := strconv.Atoi(v); err == nil {
					ids = append(ids, n)
				}
			}
		}
	}
}

func wordID(t xml.StartElement) (string, bool) {
	if t.Name.Space != wordML {
		return "", false
	}
	for _, a := range t.Attr {
		if a.Name.Local == "id" && a.Name.Space == wordML {
			return a.Value, true
		}
	}
	return "", false
}

// renumber gives each revision element whose id was seen before, as any kind of
// annotation, the next id above highest. Everything else in the part stays as
// the engine wrote it, byte for byte.
func renumber(b []byte, seen map[string]bool, highest *int) ([]byte, int, error) {
	dec := xml.NewDecoder(bytes.NewReader(b))
	var out bytes.Buffer
	last, n := 0, 0
	for {
		start := int(dec.InputOffset())
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, errorf(Failed, "What the document engine saved isn't valid XML, so it was discarded.")
		}
		t, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		id, ok := wordID(t)
		if !ok {
			continue
		}
		if !seen[id] || !revisionTags[t.Name.Local] {
			seen[id] = true
			continue
		}
		end := int(dec.InputOffset())
		tag := b[start:end]
		loc := idAttr(tag, id)
		if loc == nil {
			return nil, 0, errorf(Failed, "omni couldn't give the document's tracked changes ids of their own, so the edit was discarded.")
		}
		*highest++
		fresh := strconv.Itoa(*highest)
		seen[fresh] = true
		out.Write(b[last : start+loc[0]])
		out.WriteString(fresh)
		last = start + loc[1]
		n++
	}
	if n == 0 {
		return b, 0, nil
	}
	out.Write(b[last:])
	return out.Bytes(), n, nil
}

var idAttrPattern = regexp.MustCompile(`\s[A-Za-z_][\w.-]*:id\s*=\s*["']([^"']*)["']`)

// idAttr is where, in a start tag, the value of its prefixed id attribute is.
func idAttr(tag []byte, value string) []int {
	for _, m := range idAttrPattern.FindAllSubmatchIndex(tag, -1) {
		if string(tag[m[2]:m[3]]) == value {
			return []int{m[2], m[3]}
		}
	}
	return nil
}

// uncachedFormulas counts the formula cells in a saved workbook that have no
// cached value, and names the first.
func uncachedFormulas(file string) (int, string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, "", err
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return 0, "", errNotZip
	}
	count, first := 0, ""
	for _, f := range z.File {
		if !strings.HasPrefix(f.Name, "xl/worksheets/") || path.Ext(f.Name) != ".xml" || strings.Contains(f.Name[len("xl/worksheets/"):], "/") {
			continue
		}
		b, err := readAll(f)
		if err != nil {
			return 0, "", err
		}
		dec := xml.NewDecoder(bytes.NewReader(b))
		var (
			ref        string
			inCell     bool
			formula, v bool
		)
		for {
			tok, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return 0, "", errorf(Failed, "What the document engine saved isn't valid XML, so it was discarded.")
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "c":
					inCell, formula, v, ref = true, false, false, attrOf(t, "r")
				case "f":
					formula = formula || inCell
				case "v":
					v = v || inCell
				}
			case xml.EndElement:
				if t.Name.Local == "c" {
					if formula && !v {
						count++
						if first == "" {
							first = path.Base(f.Name) + " " + ref
						}
					}
					inCell = false
				}
			}
		}
	}
	return count, first, nil
}

// mendSaved gives an edited document's tracked changes ids of their own, moves
// what a workbook's row and column edits left behind (rows.go), and refuses a
// workbook that came back with a formula and no value. See saved.go.
func mendSaved(saved string, format Format, edits []Edit) error {
	switch format {
	case Word:
		if !slices.ContainsFunc(edits, func(e Edit) bool { return e.Tracked }) {
			return nil
		}
		if _, err := uniqueRevisions(saved); err != nil {
			var e *Error
			if errors.As(err, &e) {
				return e
			}
			return errorf(Failed, "omni couldn't give the document's tracked changes ids of their own, so the edit was discarded.")
		}
	case Excel:
		if err := moveDependents(saved, edits); err != nil {
			var e *Error
			if errors.As(err, &e) {
				return e
			}
			return errorf(Failed, "omni couldn't move the workbook's rules, comments, drawings and tables with its rows and columns, so the edit was discarded.")
		}
		n, first, err := uncachedFormulas(saved)
		if err != nil {
			var e *Error
			if errors.As(err, &e) {
				return e
			}
			return errorf(Failed, "The document worker couldn't read back what the engine saved.")
		}
		if n > 0 {
			return errorf(Failed, "The edit left %d formulas with no calculated value (the first is %s), so it was discarded: a workbook is never saved with empty formula values.", n, first)
		}
	}
	return nil
}
