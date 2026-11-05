package docs

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"path"
	"slices"
	"strings"
)

// The bounds DOC-02 reads from the central directory, held here while the
// parts actually inflate: a hostile package can lie in its directory.
const (
	MaxInflated int64 = 512 << 20
	MaxEntries        = 10000
	MaxRatio    int64 = 1000
	// MaxInput is the most a document file can be before it inflates at all.
	MaxInput int64 = 512 << 20
)

const contentTypes = "[Content_Types].xml"

// Sentences for what the check refuses. Each says what the document did, and
// that it was refused, not parsed.
var (
	errNotZip      = errorf(Unreadable, "This file isn't a valid Office document: it isn't a ZIP package.")
	errEntries     = errorf(Refused, "This document has more than 10,000 parts, so it was refused.")
	errInflated    = errorf(Refused, "This document inflates past 512 MiB, so it was refused.")
	errRatio       = errorf(Refused, "A part of this document inflates more than 1,000 times its stored size, so it was refused.")
	errLies        = errorf(Refused, "This document's ZIP directory misstates what its parts hold, so it was refused.")
	errCorrupt     = errorf(Unreadable, "A part of this document is corrupt.")
	errDTD         = errorf(Refused, "This document declares a DTD or entities, which can read other files or expand without limit, so it was refused.")
	errEncoding    = errorf(Refused, "A part of this document is XML in an encoding other than UTF-8, so it was refused.")
	errEncrypted   = errorf(Unreadable, "This document is encrypted or uses a compression method Office files don't, so it can't be opened.")
	errNames       = errorf(Refused, "This document has two parts with the same name, or a part name that isn't valid, so it was refused.")
	errNoTypes     = errorf(Unreadable, "This file isn't an Office document: [Content_Types].xml is missing.")
	errNoMain      = errorf(Unreadable, "This Office document is missing its main part.")
	errWrongFormat = errorf(Unreadable, "This document's contents don't match its extension.")
	errTooBig      = errorf(Refused, "This document is larger than 512 MiB, so it was refused.")
)

// checkPackage inflates every part of data within the bounds, refusing at the
// first breach, and writes to w a package rebuilt from each part's stored
// bytes, with the sizes and checksums it measured. Nothing is kept of a part
// but what Package lists: content types and relationships are read as they
// pass.
func checkPackage(data []byte, format Format, w io.Writer) (*Package, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errNotZip
	}
	if len(z.File) > MaxEntries {
		return nil, errEntries
	}
	// What the directory says is checked first, as DOC-02 does, so an honest
	// bomb costs nothing. The real check is while inflating, below.
	var declared uint64
	seen := map[string]bool{}
	files := slices.Clone(z.File)
	for _, f := range files {
		if f.UncompressedSize64 > uint64(MaxInflated)-declared {
			return nil, errInflated
		}
		declared += f.UncompressedSize64
		if f.UncompressedSize64 > 0 && (f.CompressedSize64 == 0 || (f.UncompressedSize64-1)/f.CompressedSize64 >= uint64(MaxRatio)) {
			return nil, errRatio
		}
		if f.Flags&0x1 != 0 || (f.Method != zip.Store && f.Method != zip.Deflate) {
			return nil, errEncrypted
		}
		name := strings.ToLower(f.Name)
		if seen[name] || !validName(f.Name) {
			return nil, errNames
		}
		seen[name] = true
	}
	if !seen[strings.ToLower(contentTypes)] {
		return nil, errNoTypes
	}
	// Content types first, since they say which other parts are XML.
	slices.SortStableFunc(files, func(a, b *zip.File) int {
		return boolInt(!strings.EqualFold(a.Name, contentTypes)) - boolInt(!strings.EqualFold(b.Name, contentTypes))
	})

	c := &checker{format: format, types: map[string]string{}, defaults: map[string]string{}, pkg: &Package{}}
	out := zip.NewWriter(w)
	for _, f := range files {
		if err := c.part(f); err != nil {
			return nil, err
		}
		if err := c.copyRaw(out, f); err != nil {
			return nil, err
		}
	}
	if err := out.Close(); err != nil {
		return nil, errorf(Failed, "The document worker couldn't write its checked copy.")
	}
	if err := c.main(); err != nil {
		return nil, err
	}
	return c.pkg, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// validName is a part name a package can have: relative, with nothing that
// climbs out or means something to a file system.
func validName(name string) bool {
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

type checker struct {
	format   Format
	inflated int64
	types    map[string]string // part name, lower case, to its content type
	defaults map[string]string // extension, lower case
	pkg      *Package
	measured map[string]measure
}

type measure struct {
	crc  uint32
	size uint64
}

// part inflates one part within the bounds, and reads what Package needs of it.
func (c *checker) part(f *zip.File) error {
	if c.measured == nil {
		c.measured = map[string]measure{}
	}
	if f.FileInfo().IsDir() {
		c.measured[f.Name] = measure{}
		return nil
	}
	r, err := f.Open()
	if err != nil {
		return errEncrypted
	}
	defer r.Close()
	b := &bounded{r: r, c: c, stored: int64(f.CompressedSize64), crc: crc32.NewIEEE()}
	var src io.Reader = b
	ct := c.contentType(f.Name)
	xmlPart := isXML(f.Name, ct)
	if xmlPart {
		src = &dtdScan{r: b}
	}
	var macro bool
	sum := sha256.New()
	if isMacro(f.Name, ct) {
		macro = true
		src = io.TeeReader(src, sum)
	}
	switch {
	case strings.EqualFold(f.Name, contentTypes):
		err = c.readTypes(src)
	case strings.HasSuffix(strings.ToLower(f.Name), ".rels"):
		err = c.readRels(f.Name, src)
	}
	if err == nil {
		_, err = io.Copy(io.Discard, src)
	}
	if err != nil {
		var e *Error
		switch {
		case errors.As(err, &e):
			return e
		case errors.Is(err, zip.ErrChecksum):
			return errCorrupt
		case errors.Is(err, zip.ErrFormat), errors.Is(err, io.ErrUnexpectedEOF):
			return errLies
		}
		return errCorrupt
	}
	if uint64(b.n) != f.UncompressedSize64 {
		return errLies
	}
	c.measured[f.Name] = measure{crc: b.crc.Sum32(), size: uint64(b.n)}
	c.pkg.Parts = append(c.pkg.Parts, PartInfo{Name: f.Name, Size: b.n, ContentType: ct})
	c.pkg.Inflated = c.inflated
	if macro {
		c.pkg.Macros = append(c.pkg.Macros, Macro{Part: f.Name, SHA256: hex.EncodeToString(sum.Sum(nil)), Size: b.n})
	}
	return nil
}

// copyRaw writes a part to the rebuilt package as it was stored, with the size
// and checksum measured while it inflated. Its bytes don't change, so
// vbaProject.bin reaches the engine byte for byte.
func (c *checker) copyRaw(out *zip.Writer, f *zip.File) error {
	m := c.measured[f.Name]
	raw, err := f.OpenRaw()
	if err != nil {
		return errCorrupt
	}
	h := &zip.FileHeader{
		Name:               f.Name,
		Method:             f.Method,
		CRC32:              m.crc,
		CompressedSize64:   f.CompressedSize64,
		UncompressedSize64: m.size,
		Modified:           f.Modified,
	}
	if f.FileInfo().IsDir() {
		h.Method, h.CompressedSize64 = zip.Store, 0
	}
	w, err := out.CreateRaw(h)
	if err != nil {
		return errorf(Failed, "The document worker couldn't write its checked copy.")
	}
	if _, err := io.Copy(w, io.LimitReader(raw, int64(f.CompressedSize64))); err != nil {
		return errCorrupt
	}
	return nil
}

// bounded counts what a part inflates to, against the whole package's budget
// and the part's own ratio, and stops at the first byte past either.
type bounded struct {
	r      io.Reader
	c      *checker
	stored int64
	n      int64
	crc    hash.Hash32
}

func (b *bounded) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.n += int64(n)
		b.c.inflated += int64(n)
		if b.c.inflated > MaxInflated {
			return 0, errInflated
		}
		if b.n > MaxRatio*b.stored {
			return 0, errRatio
		}
		b.crc.Write(p[:n])
	}
	return n, err
}

// dtdScan refuses a DTD, and any XML that isn't UTF-8, where a byte scan for
// one couldn't see it. XML can only declare entities in a DTD, so with none
// there are no entities to expand or resolve.
type dtdScan struct {
	r    io.Reader
	head []byte
	tail []byte
}

var dtdMarks = [][]byte{[]byte("<!doctype"), []byte("<!entity")}

func (d *dtdScan) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if n > 0 {
		if len(d.head) < 2 {
			d.head = append(d.head, p[:min(n, 2-len(d.head))]...)
			if len(d.head) == 2 && badEncoding(d.head) {
				return 0, errEncoding
			}
		}
		window := bytes.ToLower(append(d.tail, p[:n]...))
		for _, m := range dtdMarks {
			if bytes.Contains(window, m) {
				return 0, errDTD
			}
		}
		keep := min(len(window), 8)
		d.tail = append(d.tail[:0], window[len(window)-keep:]...)
	}
	return n, err
}

// badEncoding is the start of XML in UTF-16 or UTF-32, with a byte order mark
// or without one. Office writes UTF-8, and a byte scan reads only that.
func badEncoding(head []byte) bool {
	switch {
	case bytes.HasPrefix(head, []byte{0xFE, 0xFF}), bytes.HasPrefix(head, []byte{0xFF, 0xFE}):
		return true
	case head[0] == 0 || head[1] == 0:
		return true
	}
	return false
}

func isXML(name, ct string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, ".xml") || strings.HasSuffix(n, ".rels") || strings.HasSuffix(n, ".vml") || xmlType(ct)
}

// xmlType is a media type that says XML: application/xml, text/xml, or one
// ending in +xml. Office's own binary parts, such as a workbook's printer
// settings, have types that mention "openxmlformats" without being XML.
func xmlType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	_, sub, ok := strings.Cut(ct, "/")
	return ok && (sub == "xml" || strings.HasSuffix(sub, "+xml"))
}

func isMacro(name, ct string) bool {
	return strings.EqualFold(path.Base(name), "vbaProject.bin") || strings.EqualFold(ct, "application/vnd.ms-office.vbaProject")
}

func (c *checker) contentType(name string) string {
	if ct, ok := c.types[strings.ToLower(name)]; ok {
		return ct
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	return c.defaults[ext]
}

// readTypes reads [Content_Types].xml. Go's XML decoder neither fetches nor
// expands anything, and the scan below it has already refused any DTD.
func (c *checker) readTypes(r io.Reader) error {
	d := xml.NewDecoder(r)
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return unwrap(err, errorf(Unreadable, "This document's [Content_Types].xml isn't valid XML."))
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "Default":
			if ext, ct := attr(se, "Extension"), attr(se, "ContentType"); ext != "" {
				c.defaults[strings.ToLower(ext)] = ct
			}
		case "Override":
			if name, ct := attr(se, "PartName"), attr(se, "ContentType"); name != "" {
				c.types[strings.ToLower(strings.TrimPrefix(name, "/"))] = ct
			}
		}
	}
}

// readRels lists a relationships part's external targets.
func (c *checker) readRels(name string, r io.Reader) error {
	d := xml.NewDecoder(r)
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return unwrap(err, errorf(Unreadable, "A relationships part of this document isn't valid XML."))
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "Relationship" {
			continue
		}
		if strings.EqualFold(attr(se, "TargetMode"), "External") {
			c.pkg.External = append(c.pkg.External, External{Part: name, ID: attr(se, "Id"), Type: path.Base(attr(se, "Type")), Target: attr(se, "Target")})
		}
	}
}

// unwrap keeps a bound's own error when the decoder passes it on.
func unwrap(err error, otherwise *Error) error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, zip.ErrChecksum) {
		return err
	}
	return otherwise
}

func attr(se xml.StartElement, name string) string {
	for _, a := range se.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// main checks the package holds the main part its format needs, and no other.
func (c *checker) main() error {
	mains := map[Format]string{Word: "word/document.xml", Excel: "xl/workbook.xml", PowerPoint: "ppt/presentation.xml"}
	var found []Format
	for f, part := range mains {
		if _, ok := c.measured[part]; ok {
			found = append(found, f)
		}
	}
	switch {
	case len(found) == 0:
		return errNoMain
	case len(found) > 1 || found[0] != c.format:
		return errWrongFormat
	}
	return nil
}
