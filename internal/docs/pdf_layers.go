package docs

import (
	"bytes"
	"compress/zlib"
	"io"
	"regexp"
	"strconv"
	"unicode/utf16"
)

// Optional content: a PDF can put what it draws in layers a viewer turns on
// and off, and say which are off when the file opens. PDFium tells omni
// which layer each object is in, by the layer's name, but not whether that
// layer is on, which is in the catalog's /OCProperties. So omni reads that
// much of the file itself, and no more: the indirect objects, those in
// Flate-compressed object streams too, and from them the default
// configuration's /BaseState, /ON and /OFF.
//
// It reports only what it is sure of. A layer is on or off only when the
// file holds one /OCProperties, every object it names is defined once (or
// the same way each time), the layer's name is unique or all layers of that
// name agree, and nothing it would need is somewhere omni can't read: an
// encrypted file, an object stream compressed some other way, or a
// configuration that turns layers on and off by how the file is used
// (/AS). Anything else is a layer whose state is unknown, which the view
// labels as possibly hidden.

// layerState is whether a layer shows.
type layerState uint8

const (
	layerUnknown layerState = iota
	layerOn
	layerOff
)

// layers is what a document says of its layers, by name.
type layers struct {
	// none is a file with no /OCProperties anywhere omni can read, so a
	// viewer shows every layer.
	none   bool
	byName map[string]layerState
}

func (l *layers) state(name string) layerState {
	if l == nil {
		return layerUnknown
	}
	if l.none {
		return layerOn
	}
	if name == "" {
		return layerUnknown
	}
	return l.byName[name]
}

// Bounds on the reading: how much an object stream may inflate to, and all
// of them together.
const (
	maxObjStm    = 16 << 20
	maxObjStmAll = 64 << 20
)

var objHeader = regexp.MustCompile(`(?:^|[^0-9])(\d{1,10})\s+(\d{1,5})\s+obj\b`)

// readLayers reads a PDF's layer configuration from its bytes. Nil is a file
// it couldn't read for sure.
func readLayers(data []byte) *layers {
	if !bytes.Contains(data, []byte("/OC")) {
		// No optional content of any kind, written plainly; but it may be in
		// a compressed stream, which is read below.
		if !bytes.Contains(data, []byte("/ObjStm")) {
			return &layers{none: true}
		}
	}
	if bytes.Contains(data, []byte("/Encrypt")) {
		return nil
	}
	objs := map[int][][]byte{}
	sure := true
	for _, m := range objHeader.FindAllSubmatchIndex(data, -1) {
		num, _ := strconv.Atoi(string(data[m[2]:m[3]]))
		body := data[m[1]:]
		if end := bytes.Index(body, []byte("endobj")); end >= 0 {
			body = body[:end]
		}
		objs[num] = append(objs[num], body)
	}
	inflated := 0
	for _, bodies := range objs {
		for _, body := range bodies {
			if !bytes.Contains(body, []byte("/ObjStm")) {
				continue
			}
			v, end := parseValue(body, 0)
			d, ok := v.(pdfDict)
			if !ok || d["Type"] != pdfName("ObjStm") {
				continue
			}
			stream, ok := streamData(body[min(end, len(body)):])
			n, nok := d["N"].(float64)
			first, fok := d["First"].(float64)
			if !ok || !nok || !fok || !flate(d["Filter"]) || d["DecodeParms"] != nil {
				sure = false
				continue
			}
			z, err := zlib.NewReader(bytes.NewReader(stream))
			if err != nil {
				sure = false
				continue
			}
			out, err := io.ReadAll(io.LimitReader(z, maxObjStm+1))
			z.Close()
			inflated += len(out)
			if err != nil || len(out) > maxObjStm || inflated > maxObjStmAll || int(first) > len(out) {
				sure = false
				continue
			}
			head := out[:int(first)]
			var nums []int
			for p := 0; ; {
				var a, b any
				a, p = parseValue(head, p)
				b, p = parseValue(head, p)
				an, aok := a.(float64)
				bn, bok := b.(float64)
				if !aok || !bok {
					break
				}
				nums = append(nums, int(an), int(first)+int(bn))
			}
			if len(nums)/2 != int(n) {
				sure = false
			}
			for k := 0; k+1 < len(nums); k += 2 {
				if nums[k+1] < len(out) {
					objs[nums[k]] = append(objs[nums[k]], out[nums[k+1]:])
				}
			}
		}
	}
	get := func(v any) (any, bool) {
		ref, ok := v.(pdfRef)
		if !ok {
			return v, true
		}
		bodies := objs[int(ref)]
		if len(bodies) == 0 {
			return nil, false
		}
		val, _ := parseValue(bodies[0], 0)
		for _, b := range bodies[1:] {
			other, _ := parseValue(b, 0)
			if !samePDF(val, other) {
				return nil, false
			}
		}
		return val, true
	}
	// The catalog's /OCProperties, wherever it is.
	var props []any
	for _, bodies := range objs {
		for _, b := range bodies {
			if !bytes.Contains(b, []byte("/OCProperties")) {
				continue
			}
			v, _ := parseValue(b, 0)
			if d, ok := v.(pdfDict); ok && d["OCProperties"] != nil {
				props = append(props, d["OCProperties"])
			}
		}
	}
	switch {
	case len(props) == 0 && sure && !bytes.Contains(data, []byte("/OCProperties")):
		return &layers{none: true}
	case len(props) == 0:
		return nil
	}
	for _, p := range props[1:] {
		if !samePDF(p, props[0]) {
			return nil
		}
	}
	pv, ok := get(props[0])
	oc, isDict := pv.(pdfDict)
	if !ok || !isDict {
		return nil
	}
	dv, ok := get(oc["D"])
	d, isDict := dv.(pdfDict)
	if !ok || !isDict || d["AS"] != nil {
		return nil
	}
	refs := func(v any) (map[pdfRef]bool, bool) {
		out := map[pdfRef]bool{}
		if v == nil {
			return out, true
		}
		av, ok := get(v)
		arr, isArr := av.(pdfArray)
		if !ok || !isArr {
			return nil, false
		}
		for _, x := range arr {
			r, ok := x.(pdfRef)
			if !ok {
				return nil, false
			}
			out[r] = true
		}
		return out, true
	}
	on, ok1 := refs(d["ON"])
	off, ok2 := refs(d["OFF"])
	all, ok3 := refs(oc["OCGs"])
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	base := layerOn
	switch d["BaseState"] {
	case nil, pdfName("ON"), pdfName("Unchanged"):
	case pdfName("OFF"):
		base = layerOff
	default:
		return nil
	}
	l := &layers{byName: map[string]layerState{}}
	seen := map[string]bool{}
	for r := range all {
		gv, ok := get(r)
		g, isDict := gv.(pdfDict)
		if !ok || !isDict {
			return nil
		}
		name, ok := g["Name"].(pdfString)
		if !ok {
			continue
		}
		st := base
		switch {
		case off[r]:
			st = layerOff
		case on[r]:
			st = layerOn
		}
		n := string(name)
		if seen[n] && l.byName[n] != st {
			st = layerUnknown
		}
		seen[n] = true
		l.byName[n] = st
	}
	return l
}

// streamData is a stream's bytes after its dictionary, by its "stream"
// keyword and the "endstream" after it.
func streamData(rest []byte) ([]byte, bool) {
	i := bytes.Index(rest, []byte("stream"))
	if i < 0 || i > 64 {
		return nil, false
	}
	s := rest[i+len("stream"):]
	switch {
	case bytes.HasPrefix(s, []byte("\r\n")):
		s = s[2:]
	case bytes.HasPrefix(s, []byte("\n")), bytes.HasPrefix(s, []byte("\r")):
		s = s[1:]
	}
	end := bytes.LastIndex(s, []byte("endstream"))
	if end < 0 {
		return nil, false
	}
	return s[:end], true
}

// The values of PDF syntax this reads: dictionaries, arrays, names, strings
// (decoded), numbers, references, booleans and null (as nil).
type (
	pdfDict   map[string]any
	pdfArray  []any
	pdfName   string
	pdfString string
	pdfRef    int
)

func samePDF(a, b any) bool {
	switch x := a.(type) {
	case pdfDict:
		y, ok := b.(pdfDict)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if !samePDF(v, y[k]) {
				return false
			}
		}
		return true
	case pdfArray:
		y, ok := b.(pdfArray)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !samePDF(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	return a == b
}

const maxPDFDepth = 32

func parseValue(b []byte, p int) (any, int) { return parseAt(b, p, 0) }

func skipSpace(b []byte, p int) int {
	for p < len(b) {
		switch c := b[p]; {
		case c == '%':
			for p < len(b) && b[p] != '\n' && b[p] != '\r' {
				p++
			}
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0:
			p++
		default:
			return p
		}
	}
	return p
}

func isRegular(c byte) bool { return !isPDFDelimiter(c) }

// parseAt reads one value at p. A value it can't read is a pdfName of ""
// with p past what it looked at, so a caller never loops.
func parseAt(b []byte, p, depth int) (any, int) {
	p = skipSpace(b, p)
	if p >= len(b) || depth > maxPDFDepth {
		return nil, len(b)
	}
	switch c := b[p]; {
	case c == '<' && p+1 < len(b) && b[p+1] == '<':
		d := pdfDict{}
		p += 2
		for {
			p = skipSpace(b, p)
			if p >= len(b) {
				return d, p
			}
			if b[p] == '>' {
				return d, min(p+2, len(b))
			}
			k, np := parseAt(b, p, depth+1)
			name, ok := k.(pdfName)
			if !ok || np <= p {
				return d, len(b)
			}
			var v any
			v, p = parseAt(b, np, depth+1)
			if v != nil {
				d[string(name)] = v
			}
		}
	case c == '[':
		var a pdfArray
		p++
		for {
			p = skipSpace(b, p)
			if p >= len(b) {
				return a, p
			}
			if b[p] == ']' {
				return a, p + 1
			}
			v, np := parseAt(b, p, depth+1)
			if np <= p {
				return a, len(b)
			}
			a = append(a, v)
			p = np
		}
	case c == '/':
		q := p + 1
		for q < len(b) && isRegular(b[q]) {
			q++
		}
		return pdfName(unescapeName(b[p+1 : q])), q
	case c == '(':
		return literalString(b, p)
	case c == '<':
		q := bytes.IndexByte(b[p:], '>')
		if q < 0 {
			return nil, len(b)
		}
		return hexString(b[p+1 : p+q]), p + q + 1
	case c == '-' || c == '+' || c == '.' || c >= '0' && c <= '9':
		q := p + 1
		for q < len(b) && (b[q] == '.' || b[q] >= '0' && b[q] <= '9') {
			q++
		}
		n, err := strconv.ParseFloat(string(b[p:q]), 64)
		if err != nil {
			return pdfName(""), q
		}
		// "12 0 R" is a reference.
		if r := skipSpace(b, q); r < len(b) && b[r] >= '0' && b[r] <= '9' {
			s := r
			for s < len(b) && b[s] >= '0' && b[s] <= '9' {
				s++
			}
			if t := skipSpace(b, s); t < len(b) && b[t] == 'R' && (t+1 == len(b) || !isRegular(b[t+1])) {
				return pdfRef(int(n)), t + 1
			}
		}
		return n, q
	default:
		q := p
		for q < len(b) && isRegular(b[q]) {
			q++
		}
		if q == p {
			return pdfName(""), p + 1
		}
		switch string(b[p:q]) {
		case "true":
			return true, q
		case "false":
			return false, q
		case "null":
			return nil, q
		}
		return pdfName(""), q
	}
}

func unescapeName(b []byte) string {
	var out []byte
	for i := 0; i < len(b); i++ {
		if b[i] == '#' && i+2 < len(b) {
			if v, err := strconv.ParseUint(string(b[i+1:i+3]), 16, 8); err == nil {
				out = append(out, byte(v))
				i += 2
				continue
			}
		}
		out = append(out, b[i])
	}
	return string(out)
}

func literalString(b []byte, p int) (any, int) {
	var out []byte
	depth := 0
	for q := p + 1; q < len(b); q++ {
		switch c := b[q]; c {
		case '\\':
			q++
			if q >= len(b) {
				return decodeText(out), q
			}
			switch e := b[q]; e {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '\r':
				if q+1 < len(b) && b[q+1] == '\n' {
					q++
				}
			case '\n':
			default:
				if e >= '0' && e <= '7' {
					v, k := 0, 0
					for ; k < 3 && q+k < len(b) && b[q+k] >= '0' && b[q+k] <= '7'; k++ {
						v = v*8 + int(b[q+k]-'0')
					}
					out = append(out, byte(v))
					q += k - 1
				} else {
					out = append(out, e)
				}
			}
		case '(':
			depth++
			out = append(out, c)
		case ')':
			if depth == 0 {
				return decodeText(out), q + 1
			}
			depth--
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return decodeText(out), len(b)
}

func hexString(h []byte) pdfString {
	var digits []byte
	for _, c := range h {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
			digits = append(digits, c)
		}
	}
	if len(digits)%2 == 1 {
		digits = append(digits, '0')
	}
	out := make([]byte, len(digits)/2)
	for i := range out {
		v, _ := strconv.ParseUint(string(digits[2*i:2*i+2]), 16, 8)
		out[i] = byte(v)
	}
	return decodeText(out)
}

// decodeText is a PDF text string as PDFium gives it: UTF-16 with a byte
// order mark, UTF-8 with one, or PDFDocEncoding, read here as Latin-1 for
// the ASCII names layers almost always have.
func decodeText(b []byte) pdfString {
	switch {
	case len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF, len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE:
		be := b[0] == 0xFE
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			if be {
				u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
			} else {
				u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
			}
		}
		return pdfString(string(utf16.Decode(u)))
	case len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF:
		return pdfString(b[3:])
	}
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return pdfString(string(r))
}

// flate is a stream's /Filter that is Flate alone.
func flate(f any) bool {
	if a, ok := f.(pdfArray); ok && len(a) == 1 {
		f = a[0]
	}
	return f == pdfName("FlateDecode")
}
