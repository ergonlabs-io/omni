package tools

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"strings"
	"time"
	"unicode"
)

// This reads what a picture file says about itself: its size in pixels, and from its
// EXIF block when and where it was taken and on what. It is for a model that can't be
// shown the picture, so that sorting photos still works. Nothing is decoded, every
// offset is checked against what is there, and every walk is bounded, as the file
// can be anybody's.

// photo is what a picture file says. A zero field is one it doesn't say.
type photo struct {
	Width, Height int
	// Taken is "2006-01-02 15:04:05", with the camera's offset from UTC if it wrote one.
	Taken    string
	Camera   string
	Lat, Lon float64
	Placed   bool
	// Orientation is EXIF's: how the pixels are turned from the way up, 0 if unsaid.
	Orientation int
}

const (
	maxBoxes   = 512 // boxes, chunks or segments looked at in one file
	maxTags    = 512 // entries looked at in one EXIF directory
	maxTagText = 64
)

// pictureFormat names the picture format data starts like, or "" if it isn't one.
func PictureFormat(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "JPEG"
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "PNG"
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "GIF"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "WebP"
	case bytes.HasPrefix(data, []byte("II*\x00")), bytes.HasPrefix(data, []byte("MM\x00*")):
		return "TIFF"
	case len(data) >= 12 && string(data[4:8]) == "ftyp":
		switch string(data[8:12]) {
		case "heic", "heix", "heim", "heis", "hevc", "hevx", "hevm", "hevs", "heif", "mif1", "msf1":
			return "HEIC"
		case "avif", "avis":
			return "AVIF"
		}
	case isBMP(data):
		return "BMP"
	case len(data) >= 10 && string(data[:4]) == "\x00\x00\x01\x00" && data[4] != 0 && data[5] == 0 && data[9] == 0:
		return "ICO"
	case bytes.HasPrefix(data, []byte("8BPS\x00\x01")):
		return "PSD"
	case bytes.HasPrefix(data, []byte("\x00\x00\x00\x0cjP  \r\n\x87\n")), bytes.HasPrefix(data, []byte("\xff\x4f\xff\x51")):
		return "JPEG 2000"
	case bytes.HasPrefix(data, []byte("\x00\x00\x00\x0cJXL \r\n\x87\n")), bytes.HasPrefix(data, []byte("\xff\x0a")):
		return "JPEG XL"
	}
	return ""
}

// isBMP asks more of a file than its two letters, which text can start with too.
func isBMP(data []byte) bool {
	if len(data) < 18 || string(data[:2]) != "BM" || string(data[6:10]) != "\x00\x00\x00\x00" {
		return false
	}
	switch binary.LittleEndian.Uint32(data[14:]) { // the size of the header that follows
	case 12, 40, 52, 56, 64, 108, 124:
		return true
	}
	return false
}

// readPhoto reads what a picture of the format pictureFormat named says.
func readPhoto(r io.ReaderAt, size int64, format string) photo {
	var p photo
	switch format {
	case "JPEG":
		p.jpeg(r, size)
	case "PNG":
		p.png(r, size)
	case "GIF":
		if h := readAt(r, 6, 4); h != nil {
			p.Width, p.Height = int(binary.LittleEndian.Uint16(h)), int(binary.LittleEndian.Uint16(h[2:]))
		}
	case "WebP":
		p.webp(r, size)
	case "BMP":
		// A height below zero says the rows run from the top.
		if h := readAt(r, 18, 8); h != nil {
			w, tall := int32(binary.LittleEndian.Uint32(h)), int32(binary.LittleEndian.Uint32(h[4:]))
			p.Width, p.Height = int(w), int(max(tall, -tall))
		}
	case "TIFF":
		p.exif(io.NewSectionReader(r, 0, size))
	case "HEIC", "AVIF":
		p.heif(r, size)
	}
	return p
}

// readAt is n bytes at off, or nil if they aren't all there.
func readAt(r io.ReaderAt, off int64, n int) []byte {
	if off < 0 || n < 0 {
		return nil
	}
	b := make([]byte, n)
	if got, _ := r.ReadAt(b, off); got != n {
		return nil
	}
	return b
}

func (p *photo) jpeg(r io.ReaderAt, size int64) {
	off := int64(2)
	for range maxBoxes {
		h := readAt(r, off, 4)
		if h == nil || h[0] != 0xff {
			return
		}
		marker := h[1]
		if marker == 0xff { // fill
			off++
			continue
		}
		length := int64(binary.BigEndian.Uint16(h[2:]))
		switch {
		case marker == 0xda || marker == 0xd9 || length < 2:
			return // the picture itself starts
		case marker == 0xe1 && length >= 8:
			if id := readAt(r, off+4, 6); string(id) == "Exif\x00\x00" {
				p.exif(io.NewSectionReader(r, off+10, length-8))
			}
		case marker >= 0xc0 && marker <= 0xcf && marker != 0xc4 && marker != 0xc8 && marker != 0xcc:
			if f := readAt(r, off+5, 4); f != nil {
				p.Height, p.Width = int(binary.BigEndian.Uint16(f)), int(binary.BigEndian.Uint16(f[2:]))
			}
		}
		if off += 2 + length; off >= size {
			return
		}
	}
}

func (p *photo) png(r io.ReaderAt, size int64) {
	off := int64(8)
	for range maxBoxes {
		h := readAt(r, off, 8)
		if h == nil {
			return
		}
		length := int64(binary.BigEndian.Uint32(h))
		switch string(h[4:]) {
		case "IHDR":
			if d := readAt(r, off+8, 8); d != nil {
				p.Width, p.Height = int(binary.BigEndian.Uint32(d)), int(binary.BigEndian.Uint32(d[4:]))
			}
		case "eXIf":
			p.exif(io.NewSectionReader(r, off+8, length))
		case "IEND":
			return
		}
		if off += 12 + length; off >= size {
			return
		}
	}
}

func (p *photo) webp(r io.ReaderAt, size int64) {
	le24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
	off := int64(12)
	for range maxBoxes {
		h := readAt(r, off, 8)
		if h == nil {
			return
		}
		length := int64(binary.LittleEndian.Uint32(h[4:]))
		data := off + 8
		switch string(h[:4]) {
		case "VP8X":
			if d := readAt(r, data+4, 6); d != nil {
				p.Width, p.Height = 1+le24(d), 1+le24(d[3:])
			}
		case "VP8 ":
			if d := readAt(r, data+6, 4); d != nil && p.Width == 0 {
				p.Width, p.Height = int(binary.LittleEndian.Uint16(d)&0x3fff), int(binary.LittleEndian.Uint16(d[2:])&0x3fff)
			}
		case "VP8L":
			if d := readAt(r, data+1, 4); d != nil && p.Width == 0 {
				bits := binary.LittleEndian.Uint32(d)
				p.Width, p.Height = 1+int(bits&0x3fff), 1+int(bits>>14&0x3fff)
			}
		case "EXIF":
			skip := int64(0)
			if string(readAt(r, data, 6)) == "Exif\x00\x00" {
				skip = 6
			}
			p.exif(io.NewSectionReader(r, data+skip, length-skip))
		}
		if off = data + length + length&1; off >= size {
			return
		}
	}
}

// box is one box of an ISO base media file, such as a HEIC photo.
type box struct {
	kind      string
	from, end int64 // of what it holds
}

// boxes are the boxes between from and end.
func boxes(r io.ReaderAt, from, end int64) []box {
	var got []box
	for off := from; off+8 <= end && len(got) < maxBoxes; {
		h := readAt(r, off, 8)
		if h == nil {
			break
		}
		length, head := int64(binary.BigEndian.Uint32(h)), int64(8)
		switch length {
		case 0:
			length = end - off
		case 1:
			large := readAt(r, off+8, 8)
			if large == nil {
				return got
			}
			length, head = int64(binary.BigEndian.Uint64(large)), 16
		}
		if length < head || length > end-off {
			break
		}
		got = append(got, box{string(h[4:]), off + head, off + length})
		off += length
	}
	return got
}

func inside(r io.ReaderAt, in []box, kind string, skip int64) []box {
	for _, b := range in {
		if b.kind == kind {
			return boxes(r, b.from+skip, b.end)
		}
	}
	return nil
}

func (p *photo) heif(r io.ReaderAt, size int64) {
	// meta, iinf and each infe start with four bytes of version and flags.
	meta := inside(r, boxes(r, 0, size), "meta", 4)
	// The largest size it declares is the whole picture's: the others are its
	// thumbnails and the tiles it is made of.
	for _, b := range inside(r, inside(r, meta, "iprp", 0), "ipco", 0) {
		if b.kind != "ispe" {
			continue
		}
		if d := readAt(r, b.from+4, 8); d != nil {
			w, h := int(binary.BigEndian.Uint32(d)), int(binary.BigEndian.Uint32(d[4:]))
			if float64(w)*float64(h) > float64(p.Width)*float64(p.Height) {
				p.Width, p.Height = w, h
			}
		}
	}
	id, ok := exifItem(r, meta)
	if !ok {
		return
	}
	off, length, ok := itemAt(r, meta, id)
	if !ok {
		return
	}
	// The item starts with how far past these four bytes the TIFF header is.
	h := readAt(r, off, 4)
	if h == nil {
		return
	}
	skip := 4 + int64(binary.BigEndian.Uint32(h))
	if skip < length {
		p.exif(io.NewSectionReader(r, off+skip, length-skip))
	}
}

// exifItem is the ID of the item that holds a HEIF file's EXIF block.
func exifItem(r io.ReaderAt, meta []box) (uint32, bool) {
	var entries []box
	for _, b := range meta {
		if b.kind != "iinf" {
			continue
		}
		v := readAt(r, b.from, 1)
		if v == nil {
			return 0, false
		}
		count := int64(2)
		if v[0] > 0 {
			count = 4
		}
		entries = boxes(r, b.from+4+count, b.end)
	}
	for _, b := range entries {
		v := readAt(r, b.from, 1)
		if b.kind != "infe" || v == nil || v[0] < 2 {
			continue
		}
		width := 2
		if v[0] > 2 {
			width = 4
		}
		d := readAt(r, b.from+4, width+6) // ID, protection index, type
		if d != nil && string(d[width+2:]) == "Exif" {
			return uint32(be(d[:width])), true
		}
	}
	return 0, false
}

// itemAt is where an item's bytes are, from the item location box. Only an item kept
// in one piece in the file itself is found, which is how cameras write EXIF.
func itemAt(r io.ReaderAt, meta []box, id uint32) (off, length int64, ok bool) {
	for _, b := range meta {
		if b.kind != "iloc" || b.end-b.from > 1<<16 {
			continue
		}
		d := readAt(r, b.from, int(b.end-b.from))
		if len(d) < 8 {
			return 0, 0, false
		}
		version := d[0]
		offSize, lenSize := int(d[4]>>4), int(d[4]&15)
		baseSize, indexSize := int(d[5]>>4), int(d[5]&15)
		if version == 0 {
			indexSize = 0
		}
		at := 6
		next := func(n int) uint64 {
			if n > 8 || at+n > len(d) {
				at = len(d) + 1
				return 0
			}
			v := be(d[at : at+n])
			at += n
			return v
		}
		idSize := 2
		if version == 2 {
			idSize = 4
		}
		for range int(min(next(idSize), 1<<14)) {
			item := next(idSize)
			method := uint64(0)
			if version > 0 {
				method = next(2) & 15
			}
			next(2) // data reference
			base := next(baseSize)
			extents := next(2)
			for e := range int(min(extents, 1<<10)) {
				next(indexSize)
				o, l := next(offSize), next(lenSize)
				if uint32(item) == id && e == 0 && at <= len(d) {
					return int64(base + o), int64(l), method == 0 && extents == 1 && int64(base+o) > 0 && int64(l) > 4
				}
			}
			if at > len(d) {
				break
			}
		}
	}
	return 0, 0, false
}

func be(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

// tag is one entry of an EXIF directory.
type tag struct {
	kind  uint16
	count uint32
	value [4]byte
}

type tiff struct {
	r     io.ReaderAt
	order binary.ByteOrder
}

func (t tiff) directory(off uint32) map[uint16]tag {
	got := map[uint16]tag{}
	n := readAt(t.r, int64(off), 2)
	if off == 0 || n == nil {
		return got
	}
	for i := range min(int(t.order.Uint16(n)), maxTags) {
		e := readAt(t.r, int64(off)+2+int64(i)*12, 12)
		if e == nil {
			break
		}
		got[t.order.Uint16(e)] = tag{t.order.Uint16(e[2:]), t.order.Uint32(e[4:]), [4]byte(e[8:])}
	}
	return got
}

// number is a tag that holds one short or long.
func (t tiff) number(g tag) uint32 {
	switch g.kind {
	case 3:
		return uint32(t.order.Uint16(g.value[:]))
	case 4, 13:
		return t.order.Uint32(g.value[:])
	}
	return 0
}

// text is a tag that holds text, cut and with nothing unprintable.
func (t tiff) text(g tag) string {
	if g.kind != 2 || g.count == 0 {
		return ""
	}
	n := int(min(g.count, maxTagText))
	b := g.value[:min(n, 4)]
	if g.count > 4 {
		b = readAt(t.r, int64(t.order.Uint32(g.value[:])), n)
	}
	s, _, _ := strings.Cut(string(b), "\x00")
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsPrint(c) {
			return c
		}
		return -1
	}, strings.ToValidUTF8(s, "")))
}

// degrees is a latitude or longitude, held as degrees, minutes and seconds.
func (t tiff) degrees(g tag) (float64, bool) {
	if g.kind != 5 || g.count != 3 {
		return 0, false
	}
	d := readAt(t.r, int64(t.order.Uint32(g.value[:])), 24)
	if d == nil {
		return 0, false
	}
	var v float64
	for i, unit := range []float64{1, 60, 3600} {
		den := t.order.Uint32(d[i*8+4:])
		if den == 0 {
			return 0, false
		}
		v += float64(t.order.Uint32(d[i*8:])) / float64(den) / unit
	}
	return v, true
}

// exif reads a TIFF block, which is what an EXIF block is.
func (p *photo) exif(r io.ReaderAt) {
	h := readAt(r, 0, 8)
	if h == nil {
		return
	}
	t := tiff{r: r, order: binary.LittleEndian}
	if h[0] == 'M' {
		t.order = binary.BigEndian
	}
	if t.order.Uint16(h[2:]) != 42 {
		return
	}
	first := t.directory(t.order.Uint32(h[4:]))
	sub := t.directory(t.number(first[0x8769]))
	if p.Width == 0 {
		p.Width, p.Height = int(t.number(first[0x0100])), int(t.number(first[0x0101]))
	}
	p.Orientation = int(t.number(first[0x0112]))
	maker, model := t.text(first[0x010f]), t.text(first[0x0110])
	switch {
	case model == "":
		p.Camera = maker
	case maker == "" || strings.HasPrefix(strings.ToLower(model), strings.ToLower(maker)):
		p.Camera = model
	default:
		p.Camera = maker + " " + model
	}
	// When the shutter opened, then when it was digitised, then when the file was
	// last written by whatever wrote the block.
	for _, g := range []tag{sub[0x9003], sub[0x9004], first[0x0132]} {
		at, err := time.Parse("2006:01:02 15:04:05", t.text(g))
		if err != nil {
			continue
		}
		p.Taken = at.Format(time.DateTime)
		if zone, err := time.Parse("-07:00", t.text(sub[0x9011])); err == nil {
			p.Taken += " " + zone.Format("-07:00")
		}
		break
	}
	gps := t.directory(t.number(first[0x8825]))
	lat, latOK := t.degrees(gps[0x0002])
	lon, lonOK := t.degrees(gps[0x0004])
	if t.text(gps[0x0001]) == "S" {
		lat = -lat
	}
	if t.text(gps[0x0003]) == "W" {
		lon = -lon
	}
	// Zero, zero is what a camera with no fix writes.
	if latOK && lonOK && math.Abs(lat) <= 90 && math.Abs(lon) <= 180 && (lat != 0 || lon != 0) {
		p.Lat, p.Lon, p.Placed = lat, lon, true
	}
}
