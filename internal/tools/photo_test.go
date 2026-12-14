package tools

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// exifBlock is a TIFF block as a camera writes one, big-endian, with the camera in
// the first directory, the time in the EXIF one and a place in the GPS one.
func exifBlock() []byte {
	be := binary.BigEndian
	b := []byte("MM\x00*\x00\x00\x00\x08")
	var tail []byte
	// Three directories of fixed size come first, and what doesn't fit an entry after.
	const first, sub, gps = 8, 8 + 2 + 4*12 + 4, 8 + 2 + 4*12 + 4 + 2 + 2*12 + 4
	const data = gps + 2 + 4*12 + 4
	entry := func(tag, kind uint16, count, value uint32) {
		b = be.AppendUint16(b, tag)
		b = be.AppendUint16(b, kind)
		b = be.AppendUint32(b, count)
		b = be.AppendUint32(b, value)
	}
	text := func(tag uint16, s string) {
		entry(tag, 2, uint32(len(s)+1), uint32(data+len(tail)))
		tail = append(append(tail, s...), 0)
	}
	ref := func(tag uint16, c byte) { entry(tag, 2, 2, uint32(c)<<24) }
	angle := func(tag uint16, d, m, s uint32) {
		entry(tag, 5, 3, uint32(data+len(tail)))
		for _, v := range []uint32{d, 1, m, 1, s, 1} {
			tail = be.AppendUint32(tail, v)
		}
	}
	b = be.AppendUint16(b, 4)
	text(0x010f, "Apple")
	text(0x0110, "iPhone 17")
	entry(0x8769, 4, 1, sub)
	entry(0x8825, 4, 1, gps)
	b = be.AppendUint32(b, 0)
	b = be.AppendUint16(b, 2)
	text(0x9003, "2026:03:15 14:02:11")
	text(0x9011, "+01:00")
	b = be.AppendUint32(b, 0)
	b = be.AppendUint16(b, 4)
	ref(1, 'S')
	angle(2, 33, 51, 0)
	ref(3, 'E')
	angle(4, 151, 12, 36)
	b = be.AppendUint32(b, 0)
	return append(b, tail...)
}

func boxOf(kind string, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), kind...), body...)
}

// heicBytes is as much of an iPhone's HEIC as readPhoto looks at.
func heicBytes() []byte {
	be := binary.BigEndian
	u32 := func(v uint32) []byte { return be.AppendUint32(nil, v) }
	full := func(version byte) []byte { return []byte{version, 0, 0, 0} }
	ispe := func(w, h uint32) []byte { return boxOf("ispe", full(0), u32(w), u32(h)) }
	item := append(append(u32(6), "Exif\x00\x00"...), exifBlock()...)
	ftyp := boxOf("ftyp", []byte("heic\x00\x00\x00\x00mif1heic"))
	meta := func(at uint32) []byte {
		infe := boxOf("infe", full(2), []byte{0, 7, 0, 0}, []byte("Exif\x00"))
		iinf := boxOf("iinf", full(0), []byte{0, 1}, infe)
		// Version 1, offsets and lengths of four bytes, one item in one extent.
		iloc := boxOf("iloc", full(1), []byte{0x44, 0x00, 0, 1, 0, 7, 0, 0, 0, 0, 0, 1}, u32(at), u32(uint32(len(item))))
		iprp := boxOf("iprp", boxOf("ipco", ispe(512, 512), ispe(4032, 3024)))
		return boxOf("meta", full(0), iinf, iloc, iprp)
	}
	at := uint32(len(ftyp) + len(meta(0)) + 8)
	return bytes.Join([][]byte{ftyp, meta(at), boxOf("mdat", item)}, nil)
}

func jpegBytes() []byte {
	block := append([]byte("Exif\x00\x00"), exifBlock()...)
	b := []byte{0xff, 0xd8, 0xff, 0xe1}
	b = binary.BigEndian.AppendUint16(b, uint16(len(block)+2))
	b = append(b, block...)
	// A start of frame: 3024 high and 4032 wide.
	return append(b, 0xff, 0xc0, 0, 11, 8, 0x0b, 0xd0, 0x0f, 0xc0, 1, 1, 0x11, 0, 0xff, 0xd9)
}

func TestReadPhoto(t *testing.T) {
	png := pngBytes(t, 4, 4)
	chunk := append(binary.BigEndian.AppendUint32(nil, uint32(len(exifBlock()))), append(append([]byte("eXIf"), exifBlock()...), 0, 0, 0, 0)...)
	png = append(png[:33:33], append(chunk, png[33:]...)...) // after IHDR
	for name, c := range map[string]struct {
		data []byte
		w, h int
	}{
		"JPEG": {jpegBytes(), 4032, 3024},
		"HEIC": {heicBytes(), 4032, 3024},
		"PNG":  {png, 4, 4},
	} {
		t.Run(name, func(t *testing.T) {
			if got := pictureFormat(c.data); got != name {
				t.Fatalf("format = %q", got)
			}
			p := readPhoto(bytes.NewReader(c.data), int64(len(c.data)), name)
			if p.Width != c.w || p.Height != c.h || p.Taken != "2026-03-15 14:02:11 +01:00" || p.Camera != "Apple iPhone 17" {
				t.Errorf("%+v", p)
			}
			if !p.Placed || math.Abs(p.Lat+33.85) > 1e-9 || math.Abs(p.Lon-151.21) > 1e-9 {
				t.Errorf("place = %v, %v", p.Lat, p.Lon)
			}
		})
	}
}

// A picture can be anybody's file: whatever is cut off or changed, reading it ends
// and says no more than the file does.
func TestReadPhotoTakesDamage(t *testing.T) {
	for _, data := range [][]byte{jpegBytes(), heicBytes()} {
		format := pictureFormat(data)
		for i := range data {
			readPhoto(bytes.NewReader(data[:i]), int64(i), format)
			bad := bytes.Clone(data)
			for j := i; j < min(i+4, len(bad)); j++ {
				bad[j] = 0xff
			}
			readPhoto(bytes.NewReader(bad), int64(len(bad)), format)
		}
	}
}

func TestReadTellsWhatAPictureSaysToAModelThatCantSee(t *testing.T) {
	for name, data := range map[string][]byte{"a.jpg": jpegBytes(), "a.heic": heicBytes()} {
		res := readFor(t, name, data, nil)
		var out readOutput
		if err := json.Unmarshal(res.Output, &out); err != nil || res.IsError || len(res.Images) != 0 {
			t.Fatalf("%s: %s, %v", name, res.Output, err)
		}
		for _, want := range []string{"pixels: 4032 x 3024", "date taken: 2026-03-15 14:02:11", "camera: Apple iPhone 17", "place (latitude, longitude): -33.85000, 151.21000", "file size: "} {
			if !strings.Contains(out.Content, want) {
				t.Errorf("%s: no %q in %q", name, want, out.Content)
			}
		}
		if !strings.Contains(out.Note, "can't look at pictures") {
			t.Errorf("note = %q", out.Note)
		}
	}
	res := readFor(t, "shot.png", pngBytes(t, 2, 2), nil)
	if !strings.Contains(string(res.Output), "date taken: not recorded in the file") || !strings.Contains(string(res.Output), "file last changed: ") {
		t.Errorf("%s", res.Output)
	}
}

// A model that sees is shown what it can be, and told the facts of what it can't.
func TestReadTellsAModelThatSeesAboutAFormatItCantBeShown(t *testing.T) {
	res := readFor(t, "a.heic", heicBytes(), &ImageStore{Root: t.TempDir(), Session: "s"})
	if res.IsError || len(res.Images) != 0 || !strings.Contains(string(res.Output), "can't be shown to you") || !strings.Contains(string(res.Output), "date taken: 2026-03-15") {
		t.Errorf("%s", res.Output)
	}
}
