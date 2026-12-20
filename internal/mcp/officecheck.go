package mcp

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// An Office document from the web is kept only if opening it would run nothing and
// fetch nothing. Its parts are read whole and its XML parsed, never searched as text:
// a quote, a character reference or another encoding would hide a word from a search
// and not from Office. What can't be read, is larger than omni reads, is in another
// encoding than UTF-8, or holds anything that runs or reaches outside the file is
// refused, not passed: a macro, a control, an embedded object, a relationship to
// somewhere else or of a kind that pulls content in, a field that includes or links
// to another file, a DDE link, a formula that reaches the web, a data connection or a
// Power Query.

const (
	officeMaxEntries        = 10000
	officeMaxInflated int64 = 256 << 20
	officeMaxXML      int64 = 64 << 20
	officeMaxRatio    int64 = 1000
	// officeMaxDepth is how deep documents inside documents are checked; deeper is
	// refused.
	officeMaxDepth = 1
)

// Why a document isn't kept, in omni's words.
const (
	whyUnreadable = "it is an archive omni couldn't read"
	whyNotOffice  = "it is an archive, not a document, picture, PDF or text file, which are all omni downloads"
	whyMacros     = "it has macros or controls in it"
	whyEmbedded   = "it has an object from another program embedded in it"
	whyExternal   = "it links to content elsewhere, which opening it would fetch"
	whyLarge      = "it is larger than omni checks"
	whyEncoding   = "a part of it is in an encoding omni doesn't read"
	whyXML        = "a part of it isn't XML omni can read"
	whyRuns       = "it has something in it that Office runs or refreshes when it opens"
)

// errRefused carries why a part was refused.
type errRefused string

func (e errRefused) Error() string { return string(e) }

// officeKind says which Office document a zip is, or why it isn't kept.
func officeKind(data []byte) (ext, why string) { return checkOffice(data, 0) }

func checkOffice(data []byte, depth int) (ext, why string) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", whyUnreadable
	}
	if len(zr.File) > officeMaxEntries {
		return "", whyLarge
	}
	var declared uint64
	names := map[string]bool{}
	var types *zip.File
	for _, f := range zr.File {
		if f.Flags&0x1 != 0 || (f.Method != zip.Store && f.Method != zip.Deflate) {
			return "", whyUnreadable
		}
		lower := strings.ToLower(f.Name)
		if names[lower] || !validPart(f.Name) {
			return "", whyUnreadable
		}
		names[lower] = true
		if f.UncompressedSize64 > uint64(officeMaxInflated)-declared {
			return "", whyLarge
		}
		declared += f.UncompressedSize64
		if lower == "[content_types].xml" {
			types = f
		}
	}
	if types == nil {
		return "", whyNotOffice
	}
	c := &officeCheck{types: map[string]string{}, defaults: map[string]string{}, depth: depth}
	// Content types first: they say which other parts are XML.
	if err := c.part(types); err != nil {
		return "", whyRefused(err)
	}
	for _, f := range zr.File {
		if f == types || f.FileInfo().IsDir() {
			continue
		}
		if err := c.part(f); err != nil {
			return "", whyRefused(err)
		}
	}
	mains := map[string]string{"word/document.xml": ".docx", "xl/workbook.xml": ".xlsx", "ppt/presentation.xml": ".pptx"}
	for part, e := range mains {
		if names[part] {
			if ext != "" {
				return "", whyUnreadable
			}
			ext = e
		}
	}
	if ext == "" {
		return "", whyNotOffice
	}
	return ext, ""
}

func whyRefused(err error) string {
	var r errRefused
	if errors.As(err, &r) {
		return string(r)
	}
	return whyUnreadable
}

// validPart is a part name a package can have: relative, with nothing that climbs
// out or means something to a file system.
func validPart(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return false
	}
	for _, s := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
		if s == "" || s == "." || s == ".." {
			return false
		}
	}
	return true
}

type officeCheck struct {
	types    map[string]string // part name, lower case, to its content type
	defaults map[string]string // extension, lower case
	inflated int64
	depth    int
}

// runWords are in content types and relationship types of what runs or is pulled in.
var runWords = []string{"macroenabled", "vba", "activex", "oleobject", "macrosheet", "externallink", "connections", "querytable", "x-msdownload", "webextension", "taskpane"}

// pulledIn are relationship types, by their last segment, lower case, whose target
// Office runs, embeds from another program, or pulls content from.
var pulledIn = map[string]bool{
	"oleobject": true, "control": true, "activexcontrol": true, "activexcontrolbinary": true,
	"afchunk": true, "subdocument": true, "attachedtemplate": true, "externallink": true,
	"externallinkpath": true, "connections": true, "querytable": true, "vbaproject": true,
	"wordvbadata": true, "xlmacrosheet": true, "xlintlmacrosheet": true, "frame": true,
	"webextension": true, "webextensiontaskpanes": true, "taskpanes": true,
}

// fetching are Word field codes that include, link to or exchange data with
// something outside the document.
var fetching = map[string]bool{"INCLUDEPICTURE": true, "INCLUDETEXT": true, "INCLUDE": true, "DDE": true, "DDEAUTO": true, "LINK": true, "IMPORT": true, "DATABASE": true, "RD": true}

func hasAny(s string, words []string) bool {
	s = strings.ToLower(s)
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// part reads one part whole, within the bounds, and refuses it or the document.
func (c *officeCheck) part(f *zip.File) error {
	lower := strings.ToLower(f.Name)
	base := path.Base(lower)
	ct := c.contentType(lower)
	switch {
	case ct == "" && lower != "[content_types].xml":
		// Office won't open a part the package gives no type, and what the checks
		// below know of a part they partly learn from its type.
		return errRefused(whyUnreadable)
	case base == "vbaproject.bin" || base == "vbadata.xml" || strings.Contains("/"+lower, "/activex/"):
		return errRefused(whyMacros)
	case strings.HasPrefix(lower, "xl/externallinks/") || strings.HasPrefix(lower, "xl/querytables/") || lower == "xl/connections.xml" || strings.HasPrefix(lower, "xl/macrosheets/"):
		return errRefused(whyRuns)
	case hasAny(ct, runWords):
		return errRefused(whyRuns)
	}
	xmlPart := strings.HasSuffix(lower, ".xml") || strings.HasSuffix(lower, ".rels") || strings.HasSuffix(lower, ".vml") || xmlContent(ct)
	limit := officeMaxInflated - c.inflated
	if xmlPart {
		limit = min(limit, officeMaxXML)
	}
	rc, err := f.Open()
	if err != nil {
		return errRefused(whyUnreadable)
	}
	defer rc.Close()
	// Read to the end, so the zip reader checks the part's checksum.
	body, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return errRefused(whyUnreadable)
	}
	n := int64(len(body))
	if n > limit {
		return errRefused(whyLarge)
	}
	c.inflated += n
	if n > 0 && n > officeMaxRatio*max(int64(f.CompressedSize64), 1) {
		return errRefused(whyLarge)
	}
	if bytes.HasPrefix(body, []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}) {
		// A compound file: an OLE object, or an old binary document.
		return errRefused(whyEmbedded)
	}
	if strings.Contains("/"+lower, "/embeddings/") {
		// A chart's numbers are a workbook inside the document: checked as one, as
		// deep as officeMaxDepth. Anything else embedded is another program's.
		if !bytes.HasPrefix(body, []byte("PK\x03\x04")) || c.depth >= officeMaxDepth {
			return errRefused(whyEmbedded)
		}
		if _, why := checkOffice(body, c.depth+1); why != "" {
			return errRefused(why)
		}
		return nil
	}
	if !xmlPart {
		return nil
	}
	return c.readXML(lower, body)
}

// readXML parses an XML part to its end. Go's decoder fetches and expands nothing,
// and with no CharsetReader refuses any encoding it would have to convert.
func (c *officeCheck) readXML(name string, body []byte) error {
	if len(body) >= 2 && (bytes.HasPrefix(body, []byte{0xFE, 0xFF}) || bytes.HasPrefix(body, []byte{0xFF, 0xFE}) || body[0] == 0 || body[1] == 0) {
		return errRefused(whyEncoding)
	}
	if !utf8.Valid(body) {
		return errRefused(whyEncoding)
	}
	low := bytes.ToLower(body)
	if bytes.Contains(low, []byte("<!doctype")) || bytes.Contains(low, []byte("<!entity")) {
		return errRefused(whyXML)
	}
	d := xml.NewDecoder(bytes.NewReader(body))
	types := name == "[content_types].xml"
	rels := strings.HasSuffix(name, ".rels")
	var (
		// views are the ways Word may have read the fields so far. See wordOwn.
		views = []fieldView{{}}
		// scopes has one entry for each element open now, outermost first: the
		// views as they were when it started if it is one Word may skip, else nil.
		scopes [][]fieldView
		// formulas are the formulas being read, outermost first, each whole: the
		// decoder splits text at a comment or a CDATA section, which Excel joins.
		formulas []openFormula
		// instrOpen is how many of Word's own instrText elements are open now.
		instrOpen int
		// wordSpace is the WordprocessingML namespace the part uses, once it has.
		wordSpace string
		// work is what following the fields has cost the part so far.
		work int
		root = true
	)
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return errRefused(whyXML)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := t.Name.Local
			// Office reads an attribute by its own name in its own namespace and, under
			// markup compatibility, ignores one in a namespace it is told to: a decoy
			// of the same name in another would be what omni read. A name omni reads,
			// twice on an element, is refused, whatever the namespaces.
			if twice(t) || foreignRead(t) {
				return errRefused(whyXML)
			}
			// Word's instruction text and Excel's formulas hold text only, but for the
			// one formula Excel 2010 keeps in a container of its own (x14:formula1 >
			// xm:f). Any other element inside one is a decoy Office may skip, or skip
			// while reading what it holds (mc:ProcessContent), either of which would
			// split, end or restart what omni reads of it.
			if instrOpen > 0 || (len(formulas) > 0 && !excelInner(formulas, t.Name)) {
				return errRefused(whyXML)
			}
			// Word's fields are its own elements, in its own namespace. One of their
			// names in any other is a decoy, and so is a part that uses both of Word's
			// namespaces, transitional and strict, which no writer does.
			if wordOwn(t.Name.Space) {
				if wordSpace == "" {
					wordSpace = t.Name.Space
				}
				if t.Name.Space != wordSpace {
					return errRefused(whyXML)
				}
			} else if fieldElement(local) {
				return errRefused(whyXML)
			}
			if f := attrOf(t, "formula"); f != "" && reachingFormula(f) {
				return errRefused(whyExternal)
			}
			// A conditional format's threshold can be a formula.
			if local == "cfvo" {
				// Only one type and one threshold, unqualified, as Excel writes them.
				seen := map[string]bool{}
				for _, a := range t.Attr {
					if a.Name.Local == "type" || a.Name.Local == "val" {
						if a.Name.Space != "" || seen[a.Name.Local] {
							return errRefused(whyXML)
						}
						seen[a.Name.Local] = true
					}
				}
				// Any threshold is read: Excel takes a formula in one whatever its type.
				if reachingFormula(attrOf(t, "val")) {
					return errRefused(whyExternal)
				}
			}
			// Word may skip an element in any other namespace than its own, with all
			// it holds (one in a namespace the document marks ignorable, or in a branch
			// of an mc:AlternateContent it doesn't take), or read it. omni follows both:
			// once such an element ends, the fields are read on as they are with it and
			// as they were without it. A decoy that ends a field, or puts a harmless word
			// first, can then only add to what is refused.
			var before []fieldView
			if !wordOwn(t.Name.Space) {
				before = slices.Clone(views)
			}
			scopes = append(scopes, before)
			if root {
				root = false
				// A Power Query's package, kept in a custom XML part.
				if local == "DataMashup" {
					return errRefused(whyRuns)
				}
			}
			switch {
			case types && local == "Default":
				ct := attrOf(t, "ContentType")
				if hasAny(ct, runWords) {
					return errRefused(whyRuns)
				}
				// A second type for the same parts is one a reader that takes the first
				// would see and omni, taking the last, wouldn't.
				ext := strings.ToLower(attrOf(t, "Extension"))
				if _, again := c.defaults[ext]; again {
					return errRefused(whyXML)
				}
				c.defaults[ext] = ct
			case types && local == "Override":
				ct := attrOf(t, "ContentType")
				if hasAny(ct, runWords) {
					return errRefused(whyRuns)
				}
				// A part name is matched to the zip's as it is written: an escaped one
				// would name a part omni never finds a type for.
				part := strings.ToLower(strings.TrimPrefix(attrOf(t, "PartName"), "/"))
				if _, again := c.types[part]; again || strings.ContainsRune(part, '%') {
					return errRefused(whyXML)
				}
				c.types[part] = ct
			case rels && local == "Relationship":
				if mode := strings.TrimSpace(attrOf(t, "TargetMode")); mode != "" && !strings.EqualFold(mode, "Internal") {
					return errRefused(whyExternal)
				}
				if pulledIn[strings.ToLower(path.Base(strings.TrimSpace(attrOf(t, "Type"))))] {
					return errRefused(whyRuns)
				}
			case local == "ddeLink" || local == "altChunk" || local == "oleObject" || local == "OLEObject" || local == "oleObj":
				return errRefused(whyRuns)
			case local == "fldSimple":
				if fetchingField(attrOf(t, "instr")) || anyUnsettled(views) {
					return errRefused(whyExternal)
				}
			case local == "fldChar":
				kind := attrOf(t, "fldCharType")
				for i, v := range views {
					switch kind {
					case "begin":
						if len(v.fields) >= officeMaxFields {
							return errRefused(whyXML)
						}
						// Word builds an instruction from the results of the fields inside
						// it, so one that starts before the outer field's first word has
						// ended could make that word, which omni can't know.
						if unsettled(v) {
							return errRefused(whyExternal)
						}
						views[i].fields = append(slices.Clip(v.fields), "")
					case "separate", "end":
						if len(v.fields) > 0 {
							if work += viewSize(v); work > officeMaxWork {
								return errRefused(whyLarge)
							}
							if fetchingField(v.fields[len(v.fields)-1]) {
								return errRefused(whyExternal)
							}
							if kind == "end" {
								views[i].fields = slices.Clip(v.fields[:len(v.fields)-1])
							} else if top := v.fields[len(v.fields)-1]; !strings.HasSuffix(top, " ") {
								// What follows is the field's result, not its instruction.
								f := slices.Clone(v.fields)
								f[len(f)-1] = top + " "
								views[i].fields = f
							}
						}
					}
				}
			case local == "instrText" || local == "delInstrText":
				instrOpen++
				views = setInstr(views, true)
			case formulaElement(t.Name):
				formulas = append(formulas, openFormula{name: t.Name, text: &strings.Builder{}})
			}
		case xml.EndElement:
			switch {
			case wordOwn(t.Name.Space) && (t.Name.Local == "instrText" || t.Name.Local == "delInstrText"):
				instrOpen--
				views = setInstr(views, false)
			case len(formulas) > 0 && formulas[len(formulas)-1].name == t.Name:
				if reachingFormula(formulas[len(formulas)-1].text.String()) {
					return errRefused(whyExternal)
				}
				formulas = formulas[:len(formulas)-1]
			}
			if n := len(scopes); n > 0 {
				before := scopes[n-1]
				scopes = scopes[:n-1]
				if before != nil {
					// Following every way Word may read the fields costs a part a
					// little for each view each time; past a budget the part is refused
					// as too large to check, whatever its shape.
					for _, v := range append(slices.Clip(views), before...) {
						work += 2 * viewSize(v)
					}
					if work > officeMaxWork {
						return errRefused(whyLarge)
					}
					if views = joinViews(views, before); len(views) > officeMaxViews {
						return errRefused(whyXML)
					}
				}
			}
		case xml.CharData:
			for _, v := range views {
				if v.inInstr {
					work += viewSize(v) + len(t)
				}
			}
			if work += len(views); work > officeMaxWork {
				return errRefused(whyLarge)
			}
			for i, v := range views {
				if v.inInstr && len(v.fields) > 0 {
					f := slices.Clone(v.fields)
					f[len(f)-1] = firstWord(f[len(f)-1], string(t))
					views[i].fields = f
				}
			}
			if len(formulas) > 0 {
				formulas[len(formulas)-1].text.Write(t)
			}
		}
	}
	for _, v := range views {
		for _, f := range v.fields {
			if fetchingField(f) {
				return errRefused(whyExternal)
			}
		}
	}
	return nil
}

// fetchingField says a Word field's instruction includes, links to or exchanges data
// with something outside the document.
func fetchingField(instr string) bool {
	words := strings.FieldsFunc(strings.ToUpper(fieldText(instr)), func(r rune) bool { return !unicode.IsLetter(r) })
	return len(words) > 0 && fetching[words[0]]
}

// formulaElement is an element that holds a formula, in any part: Office finds a
// worksheet by its relationships, not its name, so where it is says nothing. A cell's
// formula, a defined name, and a conditional format's or a validation's formulas.
// Office Math's fraction (m:f) is no formula.
func formulaElement(n xml.Name) bool {
	switch n.Local {
	case "f":
		return !strings.Contains(n.Space, "officeDocument/2006/math") && !strings.Contains(n.Space, "ooxml/officeDocument/math")
	case "definedName", "formula", "formula1", "formula2", "calculatedColumnFormula", "totalsRowFormula":
		return true
	}
	return false
}

// openFormula is a formula element being read and its text so far.
type openFormula struct {
	name xml.Name
	text *strings.Builder
}

// excelMain is the namespace of the formula Excel 2010 and later keep in an
// extension's container (xm:f), such as a list validation's source on another
// sheet.
const excelMain = "http://schemas.microsoft.com/office/excel/2006/main"

// excelInner says an element may start inside the formulas open now: only xm:f, as
// the first and only thing in a container that holds nothing else yet.
func excelInner(open []openFormula, n xml.Name) bool {
	if len(open) != 1 || n.Space != excelMain || n.Local != "f" {
		return false
	}
	switch open[0].name.Local {
	case "formula", "formula1", "formula2":
		return strings.TrimSpace(open[0].text.String()) == ""
	}
	return false
}

// fieldElement is the name of one of Word's field elements.
func fieldElement(local string) bool {
	switch local {
	case "fldChar", "fldSimple", "instrText", "delInstrText":
		return true
	}
	return false
}

// reachingFormula says a cell's formula reaches outside the workbook: the web, or
// another program by DDE (program|topic!item).
func reachingFormula(f string) bool {
	// A formula is stored with characters XML can't hold escaped as _xHHHH_, which
	// Excel reads back. It is read both as written and with them undone, so whether
	// Excel undoes them or not, what it reads is checked.
	return reachingText(f) || (strings.Contains(f, "_x") && reachingText(unescapeXString(f)))
}

// reachingText says a formula's text names something that reaches outside the
// workbook anywhere in it, in a string or not: what Excel takes as a string, a
// sheet's or a column's name can hold a quote, so omni doesn't try to tell.
func reachingText(f string) bool {
	// Excel reads a function's name up to its bracket across spaces, as in "RTD (".
	// Case is folded both ways, so letters whose capital is a plain one (ſ, ı) read
	// as it.
	f = strings.ToLower(strings.ToUpper(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, fieldText(f))))
	return strings.ContainsRune(f, '|') ||
		// Functions that reach the web or another program, called or passed by name
		// (LET, MAP). Newer ones are written with Excel's _xlfn. prefix.
		hasAny(f, []string{"webservice", "filterxml", "stockhistory", "importcsv", "importtext", "_xlfn.image", "rtd(", "call(", "register(", "register.id(", "exec(", "image("}) ||
		slices.ContainsFunc([]string{"rtd", "call", "register", "register.id", "exec", "image"}, func(name string) bool { return namesAlone(f, name) }) ||
		otherWorkbook(f)
}

// namesAlone says a formula has a name on its own, as a function passed to another
// (LET, MAP) is. A sheet or a name of the workbook's own called the same is
// refused too, which is the safe side.
func namesAlone(f, name string) bool {
	for i := 0; ; {
		j := strings.Index(f[i:], name)
		if j < 0 {
			return false
		}
		j += i
		if (j == 0 || !nameChar(f[j-1])) && (j+len(name) == len(f) || !nameChar(f[j+len(name)])) {
			return true
		}
		i = j + len(name)
	}
}

// nameChar is a character that makes a name longer. A dot is not one: a prefix as
// in _xlfn.RTD leaves the name on its own.
func nameChar(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b >= 0x80
}

// otherWorkbook says a formula refers to another workbook by its file, as in
// '\\server\share\[Book.xlsx]Sheet1'!A1 or 'http://e.example/Book.xlsx'!Total,
// which Excel opens to update: a dot or a path anywhere inside brackets, a bracket
// after a path, or an Excel file's extension before a sheet's "!". A table's column
// with a dot in its name is refused too, which is the safe side. One pass, so its
// cost grows only with the formula's length.
func otherWorkbook(f string) bool {
	depth, dotted := 0, false
	for i := 0; i < len(f); i++ {
		switch c := f[i]; {
		case c == '[':
			if i > 0 && (f[i-1] == '/' || f[i-1] == '\\') {
				return true
			}
			depth++
		case c == ']' && depth > 0:
			if dotted {
				return true
			}
			if depth--; depth == 0 {
				dotted = false
			}
		case depth > 0 && (c == '.' || c == '/' || c == '\\'):
			dotted = true
		}
	}
	// A quoted sheet name holding a path's characters: a sheet's own name can't hold
	// \ / or :, so '\\srv\share\Book'!A1, 'http://e.example/Book.csv'!A1 or
	// 'C:\x\Book.ods'!A1 names a file whatever its extension. A string in double
	// quotes is skipped: it is text, not a reference.
	for i := 0; i < len(f); i++ {
		switch f[i] {
		case '"':
			for i++; i < len(f) && f[i] != '"'; i++ {
			}
		case '\'':
			path := false
			for i++; i < len(f); i++ {
				if f[i] == '\'' {
					if i+1 < len(f) && f[i+1] == '\'' {
						i++
						continue
					}
					break
				}
				if c := f[i]; c == '\\' || c == '/' || c == ':' {
					path = true
				}
			}
			if path && i+1 < len(f) && f[i+1] == '!' {
				return true
			}
		}
	}
	// An Excel file's extension with no operator between it and a sheet's "!".
	extension := false
	for i := 0; i < len(f); i++ {
		switch c := f[i]; {
		case c == '.' && strings.HasPrefix(f[i:], ".xl"):
			extension = true
		case c == '!' && extension:
			return true
		case strings.IndexByte(`(),;&+-*/^=<>"`, c) >= 0:
			extension = false
		}
	}
	return false
}

// unescapeXString undoes _xHHHH_ escapes.
func unescapeXString(f string) string {
	var b strings.Builder
	for i := 0; i < len(f); {
		if i+7 <= len(f) && f[i] == '_' && (f[i+1] == 'x' || f[i+1] == 'X') && f[i+6] == '_' {
			if r, err := strconv.ParseUint(f[i+2:i+6], 16, 32); err == nil {
				b.WriteRune(rune(r))
				i += 7
				continue
			}
		}
		b.WriteByte(f[i])
		i++
	}
	return b.String()
}

func (c *officeCheck) contentType(lower string) string {
	if ct, ok := c.types[lower]; ok {
		return ct
	}
	return c.defaults[strings.TrimPrefix(path.Ext(lower), ".")]
}

// xmlContent is a media type that says XML.
func xmlContent(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	_, sub, ok := strings.Cut(ct, "/")
	return ok && (sub == "xml" || strings.HasSuffix(sub, "+xml"))
}

// fieldView is one way Word may have read a part's fields so far: the
// instructions of the fields open, innermost last, and whether an instruction's text
// is being read. Its slices are never written in place, as views share them.
type fieldView struct {
	fields  []string
	inInstr bool
}

// officeMaxViews is how many ways of reading a part's fields omni follows at once. A
// document only has more than one where a field's instruction runs across an element
// Word may skip, which a document that is only text and fields has no need for.
const officeMaxViews = 16

// officeMaxFields is how many of Word's fields may be open inside one another. Word
// documents nest a few; many more would only make the check slow.
const officeMaxFields = 16

// officeMaxWork is what following a part's fields may cost, in bytes of the views
// copied and compared, before the part is refused as too large to check: well under a second, and far
// more than any document a person writes needs.
const officeMaxWork = 64 << 20

// unsettled says a view's innermost field is still reading the first word of its
// instruction, and that word could yet become one that fetches.
func unsettled(v fieldView) bool {
	n := len(v.fields)
	if n == 0 || strings.HasSuffix(v.fields[n-1], " ") {
		return false
	}
	word := strings.ToUpper(v.fields[n-1])
	for f := range fetching {
		if strings.HasPrefix(f, word) {
			return true
		}
	}
	return false
}

func anyUnsettled(views []fieldView) bool {
	return slices.ContainsFunc(views, unsettled)
}

// wordOwn says a namespace is WordprocessingML's own, transitional or strict, whose
// elements Word never skips.
func wordOwn(space string) bool {
	return space == "http://schemas.openxmlformats.org/wordprocessingml/2006/main" ||
		space == "http://purl.oclc.org/ooxml/wordprocessingml/main"
}

func setInstr(views []fieldView, on bool) []fieldView {
	out := make([]fieldView, len(views))
	for i, v := range views {
		out[i] = fieldView{fields: v.fields, inInstr: on}
	}
	return out
}

// firstWord adds text to what is kept of a field's instruction: only what decides
// its first word, as fetchingField reads it, and no more, so a long instruction in
// many pieces costs nothing to follow. A word once ended is kept with a space after
// it; one longer than any word that fetches is cut there.
func firstWord(kept, text string) string {
	if strings.HasSuffix(kept, " ") {
		return kept
	}
	s := kept + fieldText(text)
	// A formula field ("= 2 + 2", "= { NUMPAGES } - 1") starts with its sign. Only
	// first: a word after anything else is read as it was before.
	if kept == "" && strings.HasPrefix(strings.TrimLeftFunc(s, unicode.IsSpace), "=") {
		return "= "
	}
	s = strings.TrimLeftFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
	if i := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }); i >= 0 {
		return s[:i] + " "
	}
	if len(s) > 64 {
		return s[:64] + " "
	}
	return s
}

// fieldText is an instruction's text as omni reads its words: without invisible
// format characters (a soft hyphen, a joiner), which would split a word Word may read
// whole, and with fullwidth Latin letters as plain ones.
func fieldText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r):
			return -1
		case r >= 'Ａ' && r <= 'Ｚ', r >= 'ａ' && r <= 'ｚ':
			return r - 'Ａ' + 'A'
		}
		return r
	}, s)
}

// viewKey says what a view holds, the same for two views only when they are.
func viewKey(v fieldView) string {
	return fmt.Sprint(v.inInstr, len(v.fields)) + "\x00" + strings.Join(v.fields, "\x00")
}

// viewSize is what a view holds, in bytes: what it costs to copy or compare.
func viewSize(v fieldView) int {
	n := len(v.fields) + 1
	for _, f := range v.fields {
		n += len(f)
	}
	return n
}

// joinViews is the views read with an element and those from before it, each once.
func joinViews(with, without []fieldView) []fieldView {
	if len(with) == len(without) && slices.EqualFunc(with, without, func(a, b fieldView) bool {
		return a.inInstr == b.inInstr && slices.Equal(a.fields, b.fields)
	}) {
		return with
	}
	seen := map[string]bool{}
	var out []fieldView
	for _, v := range append(slices.Clip(with), without...) {
		key := viewKey(v)
		if !seen[key] {
			seen[key] = true
			out = append(out, v)
		}
	}
	return out
}

// foreignRead says an element has an attribute the check reads in another namespace
// than its own. Office reads w:fldCharType on w:fldChar, and an unqualified
// Target on a Relationship; one of the same name in another namespace is one Office
// may ignore and omni would have read.
func foreignRead(se xml.StartElement) bool {
	for _, a := range se.Attr {
		if !readAttrs[a.Name.Local] || a.Name.Space == se.Name.Space {
			continue
		}
		// Word's elements take their attributes in Word's namespace: one unqualified
		// is one Word doesn't read.
		if a.Name.Space != "" || wordOwn(se.Name.Space) {
			return true
		}
	}
	return false
}

// readAttrs are the attributes the check reads (attrOf).
var readAttrs = map[string]bool{"ContentType": true, "Extension": true, "PartName": true, "TargetMode": true, "Type": true, "Target": true, "instr": true, "fldCharType": true, "formula": true}

// twice says an element has an attribute the check reads twice, in any namespaces.
func twice(se xml.StartElement) bool {
	seen := map[string]bool{}
	for _, a := range se.Attr {
		if !readAttrs[a.Name.Local] {
			continue
		}
		if seen[a.Name.Local] {
			return true
		}
		seen[a.Name.Local] = true
	}
	return false
}

func attrOf(se xml.StartElement, name string) string {
	for _, a := range se.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}
