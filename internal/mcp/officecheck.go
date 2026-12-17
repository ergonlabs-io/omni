package mcp

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"path"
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
var fetching = map[string]bool{"INCLUDEPICTURE": true, "INCLUDETEXT": true, "INCLUDE": true, "DDE": true, "DDEAUTO": true, "LINK": true, "IMPORT": true, "DATABASE": true}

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
		fields  []*strings.Builder // Word's complex fields, open now, innermost last
		inInstr bool
		// formula is the text of a formula being read, whole: the decoder splits
		// text at a comment or a CDATA section, which Excel joins.
		formula *strings.Builder
		root    = true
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
			if twice(t) {
				return errRefused(whyXML)
			}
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
				if fetchingField(attrOf(t, "instr")) {
					return errRefused(whyExternal)
				}
			case local == "fldChar":
				switch attrOf(t, "fldCharType") {
				case "begin":
					fields = append(fields, &strings.Builder{})
				case "separate", "end":
					if len(fields) > 0 {
						if fetchingField(fields[len(fields)-1].String()) {
							return errRefused(whyExternal)
						}
						if attrOf(t, "fldCharType") == "end" {
							fields = fields[:len(fields)-1]
						}
					}
				}
			case local == "instrText":
				inInstr = true
			case formulaElement(t.Name):
				formula = &strings.Builder{}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "instrText":
				inInstr = false
			default:
				if formula != nil && formulaElement(t.Name) {
					if reachingFormula(formula.String()) {
						return errRefused(whyExternal)
					}
					formula = nil
				}
			}
		case xml.CharData:
			if inInstr && len(fields) > 0 {
				fields[len(fields)-1].Write(t)
			}
			if formula != nil {
				formula.Write(t)
			}
		}
	}
	for _, f := range fields {
		if fetchingField(f.String()) {
			return errRefused(whyExternal)
		}
	}
	return nil
}

// fetchingField says a Word field's instruction includes, links to or exchanges data
// with something outside the document.
func fetchingField(instr string) bool {
	words := strings.FieldsFunc(strings.ToUpper(instr), func(r rune) bool { return !unicode.IsLetter(r) })
	return len(words) > 0 && fetching[words[0]]
}

// formulaElement is an element that holds a formula, in any part: Office finds a
// worksheet by its relationships, not its name, so where it is says nothing. A cell's
// formula, a defined name, and a conditional format's or a validation's formulas.
// Office Math's fraction (m:f) is no formula.
func formulaElement(n xml.Name) bool {
	switch n.Local {
	case "f":
		return !strings.Contains(n.Space, "officeDocument/2006/math")
	case "definedName", "formula", "formula1", "formula2":
		return true
	}
	return false
}

// reachingFormula says a cell's formula reaches outside the workbook: the web, or
// another program by DDE (program|topic!item).
func reachingFormula(f string) bool {
	return strings.ContainsRune(f, '|') || hasAny(f, []string{"webservice", "filterxml", "rtd(", "call(", "register(", "exec(", "image("})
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

// readAttrs are the attributes the check reads (attrOf).
var readAttrs = map[string]bool{"ContentType": true, "Extension": true, "PartName": true, "TargetMode": true, "Type": true, "Target": true, "instr": true, "fldCharType": true}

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
