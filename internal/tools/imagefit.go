package tools

// Every picture a model is shown is made here: decoded, turned the right way up,
// scaled to fit, and written afresh, so that nothing the file says about itself
// goes with it. A provider scales a large picture down anyway and charges for its
// pixels, and a person's photos carry where and when they were taken.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/bmp"
	"golang.org/x/image/webp"
)

const (
	// DefaultImageLongEdge is what a picture's longer side is scaled down to if
	// native.image_long_edge doesn't say. Anthropic's standard tier scales
	// anything longer down to it.
	DefaultImageLongEdge = 1568
	// MaxSourceImageBytes is the largest picture that is read to be scaled.
	MaxSourceImageBytes = 64 << 20

	// What one decode may cost. A 48 megapixel phone photo is under it.
	maxImagePixels = 64 << 20

	photoQuality   = 80
	drawingQuality = 90 // for what was lossless, where edges and text matter
)

// decoding bounds how many pictures are held decoded at once, as calls run side
// by side.
var decoding = make(chan struct{}, 2)

// errUnreadable is a picture whose bytes didn't decode.
var errUnreadable = errors.New("it can't be read as an image")

// FitImage is the picture to send for what data holds: its bytes and their type.
// Scratch is a directory no session's command can write, where a picture Go can't
// decode is converted; empty leaves it to the system's temporary one. An error
// says why the picture can't be shown.
func FitImage(data []byte, longEdge int, scratch string) ([]byte, string, error) {
	if longEdge <= 0 {
		longEdge = DefaultImageLongEdge
	}
	longEdge = min(longEdge, maxImageSide)
	if len(data) > MaxSourceImageBytes {
		return nil, "", fmt.Errorf("it is over %d bytes", MaxSourceImageBytes)
	}
	format := PictureFormat(data)
	switch format {
	case "":
		return nil, "", errors.New("it isn't a picture omni knows")
	case "JPEG", "PNG", "GIF", "WebP", "BMP":
		out, kind, err := fitDecodable(data, format, longEdge, format != "JPEG")
		// Each of these has variants Go doesn't read, such as an animated WebP, that
		// macOS may. A PNG that doesn't decode is broken.
		if !errors.Is(err, errUnreadable) || format == "PNG" || format == "GIF" || runtime.GOOS != "darwin" {
			return out, kind, err
		}
	}
	decoding <- struct{}{}
	converted, err := convertImage(data, format, longEdge, scratch)
	<-decoding
	if err != nil {
		return nil, "", err
	}
	// A format made for drawings and screens may be better kept as a PNG.
	lossless := format == "BMP" || format == "ICO" || format == "PSD"
	return fitDecodable(converted, PictureFormat(converted), longEdge, lossless)
}

// fitDecodable is fitImage for what Go can decode. Lossless says the picture may
// be better kept as a PNG, as a screenshot or a drawing is.
func fitDecodable(data []byte, format string, longEdge int, lossless bool) ([]byte, string, error) {
	img, err := decodeImage(data, format)
	if err != nil {
		return nil, "", err
	}
	// The camera held sideways says so beside the pixels, which are as the sensor
	// lay. Stripping that without turning them would show the picture on its side.
	turn := readPhoto(bytes.NewReader(data), int64(len(data)), format).Orientation
	for edge := longEdge; ; edge = edge * 3 / 4 {
		small := orient(shrink(img, edge), turn)
		out, kind, err := encodeImage(small, lossless)
		if err != nil {
			return nil, "", err
		}
		if len(out) <= MaxImageBytes {
			return out, kind, nil
		}
		if edge < 64 {
			return nil, "", fmt.Errorf("it is over %d bytes however small it is made", MaxImageBytes)
		}
	}
}

// decodeImage reads the whole picture, having refused by its header one that would
// cost too much to read.
func decodeImage(data []byte, format string) (image.Image, error) {
	var config func(io.Reader) (image.Config, error)
	var decode func(io.Reader) (image.Image, error)
	switch format {
	case "JPEG":
		config, decode = jpeg.DecodeConfig, jpeg.Decode
	case "PNG":
		config, decode = png.DecodeConfig, png.Decode
	case "GIF": // of an animation, the first frame
		config, decode = gif.DecodeConfig, gif.Decode
	case "WebP":
		config, decode = webp.DecodeConfig, webp.Decode
	case "BMP":
		config, decode = bmp.DecodeConfig, bmp.Decode
	default:
		return nil, errors.New("it isn't a picture omni knows")
	}
	conf, err := config(bytes.NewReader(data))
	if err != nil {
		return nil, errUnreadable
	}
	if tooLarge(conf.Width, conf.Height, conf.ColorModel) {
		return nil, fmt.Errorf("it is too large, at %dx%d", conf.Width, conf.Height)
	}
	decoding <- struct{}{}
	defer func() { <-decoding }()
	img, err := decode(bytes.NewReader(data))
	if err != nil {
		return nil, errUnreadable
	}
	return img, nil
}

func tooLarge(w, h int, model color.Model) bool {
	limit := maxImagePixels
	if model == color.RGBA64Model || model == color.NRGBA64Model {
		limit /= 2 // eight bytes a pixel
	}
	return w <= 0 || h <= 0 || w > limit/h
}

// shrink is img with its longer side at most edge, each pixel the average of the
// area it stands for. It is never made larger. It holds a row of the source at a
// time, so a large photo costs what its decode did and little more.
func shrink(img image.Image, edge int) *image.RGBA {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	long := max(sw, sh)
	if long <= edge {
		out := image.NewRGBA(image.Rect(0, 0, sw, sh))
		draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
		return out
	}
	dw, dh := max(1, (sw*edge+long/2)/long), max(1, (sh*edge+long/2)/long)
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	row := image.NewRGBA(image.Rect(0, 0, sw, 1))
	// Measured in units of 1/(sw*dw) of the width, a source pixel is dw long and a
	// result's is sw long, so every share is a whole number. The same down.
	across := make([]uint64, dw*4)
	sum := make([]uint64, dw*4)
	at, filled := 0, 0 // the result's row, and how much of its sh is summed
	for y := range sh {
		draw.Draw(row, row.Bounds(), img, image.Pt(b.Min.X, b.Min.Y+y), draw.Src)
		clear(across)
		x, room := 0, sw
		for i := range sw {
			px := row.Pix[i*4 : i*4+4]
			for left := dw; left > 0; {
				n := min(left, room)
				for c, v := range px {
					across[x*4+c] += uint64(v) * uint64(n)
				}
				left, room = left-n, room-n
				if room == 0 {
					x, room = x+1, sw
				}
			}
		}
		for left := dh; left > 0; {
			n := min(left, sh-filled)
			for i, v := range across {
				sum[i] += v * uint64(n)
			}
			left, filled = left-n, filled+n
			if filled == sh {
				line := out.Pix[at*out.Stride:]
				area := uint64(sw) * uint64(sh)
				for i, v := range sum {
					line[i] = uint8((v + area/2) / area)
				}
				clear(sum)
				at, filled = at+1, 0
			}
		}
	}
	return out
}

// orient turns img the way an EXIF orientation says it is meant to be seen.
func orient(img *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return img
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	ow, oh := w, h
	if orientation > 4 {
		ow, oh = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	for y := range oh {
		for x := range ow {
			var sx, sy int
			switch orientation {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			copy(out.Pix[out.PixOffset(x, y):][:4], img.Pix[img.PixOffset(sx, sy):][:4])
		}
	}
	return out
}

// encodeImage writes img as a JPEG, or for a lossless source as whichever of JPEG
// and PNG is smaller. A picture with transparency stays a PNG while it fits, as
// what is drawn on nothing can vanish on any one ground.
func encodeImage(img *image.RGBA, lossless bool) ([]byte, string, error) {
	var asPNG []byte
	if lossless {
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			return nil, "", err
		}
		asPNG = b.Bytes()
		if !img.Opaque() && len(asPNG) <= MaxImageBytes {
			return asPNG, "image/png", nil
		}
	}
	quality := photoQuality
	if lossless {
		quality = drawingQuality
	}
	if !img.Opaque() {
		img = onWhite(img)
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, "", err
	}
	if asPNG != nil && len(asPNG) <= b.Len() {
		return asPNG, "image/png", nil
	}
	return b.Bytes(), "image/jpeg", nil
}

func onWhite(img *image.RGBA) *image.RGBA {
	out := image.NewRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Over)
	return out
}

// sipsPath is macOS's own image converter, by full path so PATH can't swap it.
const sipsPath = "/usr/bin/sips"

const sipsTimeout = 30 * time.Second

// convertImage has the system turn a picture Go can't decode into a PNG, already
// no longer than longEdge. It works on a copy of the bytes in its own directory
// under scratch, never on the person's file, and nothing leaves the machine.
func convertImage(data []byte, format string, longEdge int, scratch string) ([]byte, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("omni can only read %s pictures on a Mac", format)
	}
	if scratch != "" {
		if err := os.MkdirAll(scratch, 0o700); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp(scratch, ".convert-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in."+sipsExtension(format))
	if err := os.WriteFile(in, data, 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), sipsTimeout)
	defer cancel()
	sips := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, sipsPath, args...)
		cmd.Dir = dir
		cmd.Env = []string{"TMPDIR=" + dir}
		return cmd.Output()
	}
	// Asked of the header first, so that a picture too large to decode isn't.
	said, err := sips("-g", "pixelWidth", "-g", "pixelHeight", in)
	if err != nil {
		return nil, errUnreadable
	}
	var w, h int
	for _, line := range strings.Split(string(said), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), ": "); ok {
			n, _ := strconv.Atoi(value)
			switch key {
			case "pixelWidth":
				w = n
			case "pixelHeight":
				h = n
			}
		}
	}
	if w <= 0 || h <= 0 {
		return nil, errUnreadable
	}
	if tooLarge(w, h, color.RGBAModel) {
		return nil, fmt.Errorf("it is too large, at %dx%d", w, h)
	}
	// A tiled or HDR photo can come out of one route as a black picture with no error,
	// which a model then describes as black. So what comes out is looked at, and the
	// next way of asking tried: first scaled by the system, then at full size and
	// scaled here, then as a JPEG with its colours matched to sRGB.
	type route struct {
		name string
		args []string
	}
	scaled := []string{"-s", "format", "png"}
	if max(w, h) > longEdge { // -Z would also make a small picture larger
		scaled = append(scaled, "-Z", strconv.Itoa(longEdge))
	}
	routes := []route{
		{"out.png", scaled},
		{"out.png", []string{"-s", "format", "png"}},
		{"out.jpg", []string{"-s", "format", "jpeg", "-m", "/System/Library/ColorSync/Profiles/sRGB Profile.icc"}},
	}
	var failed error = errUnreadable
	for i, r := range routes {
		if i == 1 && len(scaled) == 3 { // the first route was already full size
			continue
		}
		out := filepath.Join(dir, r.name)
		_ = os.Remove(out)
		if _, err := sips(append(append([]string(nil), r.args...), in, "--out", out)...); err != nil {
			continue
		}
		converted, err := os.ReadFile(out)
		if err != nil {
			continue
		}
		if blank(converted) {
			failed = errBlack
			continue
		}
		return converted, nil
	}
	return nil, failed
}

// errBlack is a conversion that came out as one flat black picture on every way tried.
var errBlack = errors.New("the Mac turned it into an all-black picture, so omni can't show it as it looks")

// blank says a converted picture is all black, or all clear: nothing of a photo. It
// samples a grid of its pixels, so a large one costs a decode and no more.
func blank(data []byte) bool {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return false // fitDecodable says what is wrong with it
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return false
	}
	const grid = 48
	for gy := range grid {
		for gx := range grid {
			x, y := b.Min.X+(2*gx+1)*b.Dx()/(2*grid), b.Min.Y+(2*gy+1)*b.Dy()/(2*grid)
			r, g, bl, a := img.At(x, y).RGBA()
			if a>>8 > 8 && (r>>8 > 3 || g>>8 > 3 || bl>>8 > 3) {
				return false
			}
		}
	}
	return true
}

// sipsExtension is the file name ending macOS knows a format by.
func sipsExtension(format string) string {
	switch format {
	case "JPEG 2000":
		return "jp2"
	case "JPEG XL":
		return "jxl"
	}
	return strings.ToLower(format)
}
