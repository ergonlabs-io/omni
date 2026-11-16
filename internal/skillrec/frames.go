package skillrec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Keyframes (decision 9): on the practice browser, a crop of the target on a step its
// target doesn't describe, and on no other. The crop is the target's box with a
// padding, and everything but the box itself is filled opaque: the padding, and,
// inside the box, whatever is drawn with no text a reader gets (pictures, SVG, canvas,
// frames, CSS content). A box whose own text has a run of digits isn't framed at all.
// Masking happens here, in the daemon, on the driver's crop, so a page can't take it
// off. Only masked bytes are written.
//
// Frames are buffered, and sent only after the person has seen the masked set and
// confirmed it: what is sent is checked byte for byte, by hash, against what they saw.

// Rect is a rectangle in a crop, in CSS pixels.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// fill is the opaque colour masked pixels get.
var fill = color.RGBA{0, 0, 0, 255}

// mask is a crop with everything outside allowed, and every rect of remove, filled
// opaque. width and height are the crop's size in CSS pixels; the picture may be
// bigger, by the screen's scale.
func mask(raw []byte, width, height int, allowed Rect, remove []Rect) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("a keyframe that isn't a PNG: %w", err)
	}
	b := src.Bounds()
	if width <= 0 || height <= 0 || b.Dx() <= 0 || b.Dy() <= 0 || b.Dx() > 8192 || b.Dy() > 8192 {
		return nil, errors.New("a keyframe of no size")
	}
	sx := float64(b.Dx()) / float64(width)
	sy := float64(b.Dy()) / float64(height)
	// What is kept rounds inwards, and what is filled rounds outwards and grows by a
	// pixel each side: a box's edge can fall inside a pixel, and text is anti-aliased.
	inward := func(r Rect) image.Rectangle {
		return image.Rect(b.Min.X+int(math.Ceil(float64(r.X)*sx)), b.Min.Y+int(math.Ceil(float64(r.Y)*sy)),
			b.Min.X+int(math.Floor(float64(r.X+r.W)*sx)), b.Min.Y+int(math.Floor(float64(r.Y+r.H)*sy))).Intersect(b)
	}
	outward := func(r Rect) image.Rectangle {
		return image.Rect(b.Min.X+int(math.Floor(float64(r.X-1)*sx)), b.Min.Y+int(math.Floor(float64(r.Y-1)*sy)),
			b.Min.X+int(math.Ceil(float64(r.X+r.W+1)*sx)), b.Min.Y+int(math.Ceil(float64(r.Y+r.H+1)*sy))).Intersect(b)
	}
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), &image.Uniform{fill}, image.Point{}, draw.Src)
	keep := inward(allowed)
	if !keep.Empty() {
		draw.Draw(out, keep.Sub(b.Min), src, keep.Min, draw.Src)
	}
	for _, r := range remove {
		if g := outward(r); !g.Empty() {
			draw.Draw(out, g.Sub(b.Min), &image.Uniform{fill}, image.Point{}, draw.Src)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Frame is one masked keyframe waiting to be sent.
type Frame struct {
	Seq    int    `json:"seq"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func framesDir(dir string) string { return filepath.Join(dir, "captures", "frames") }

var frameFile = regexp.MustCompile(`^([0-9]+)\.png$`)

// Frames is a recording's masked keyframes, as files the person can open: the set a
// review shows before anything is sent.
func (s *Store) Frames(project event.ProjectID, id string) ([]Frame, error) {
	dir, err := s.path(project, id)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(framesDir(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Frame
	for _, e := range ents {
		m := frameFile.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		path := filepath.Join(framesDir(dir), e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		seq, _ := strconv.Atoi(m[1])
		sum := sha256.Sum256(data)
		out = append(out, Frame{Seq: seq, Path: path, SHA256: hex.EncodeToString(sum[:])})
	}
	slices.SortFunc(out, func(a, b Frame) int { return a.Seq - b.Seq })
	return out, nil
}

// ErrNotConfirmed is sending frames the person hasn't confirmed as they are.
var ErrNotConfirmed = errors.New("the person hasn't confirmed these keyframes as they are now, so none is sent")

// ConfirmFrames records the person's yes to exactly the set they saw, by hash. A set
// that changed since is refused.
func (s *Store) ConfirmFrames(project event.ProjectID, id string, seen []string) error {
	now, err := s.Frames(project, id)
	if err != nil {
		return err
	}
	if len(now) != len(seen) {
		return errors.New("the keyframes changed since they were shown: review them again")
	}
	for i, f := range now {
		if f.SHA256 != seen[i] {
			return errors.New("the keyframes changed since they were shown: review them again")
		}
	}
	dir, _ := s.path(project, id)
	return writeFile(filepath.Join(dir, "captures", "frames.confirmed"), []byte(strings.Join(seen, "\n")))
}

// SendFrames hands each confirmed keyframe to send, in order, and only those bytes
// whose hash is the one the person confirmed. Nothing is sent without a confirmation,
// and a frame that changed after it stops the lot before anything goes.
func (s *Store) SendFrames(project event.ProjectID, id string, send func(seq int, png []byte) error) error {
	dir, err := s.path(project, id)
	if err != nil {
		return err
	}
	confirmed, err := os.ReadFile(filepath.Join(dir, "captures", "frames.confirmed"))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotConfirmed
	}
	if err != nil {
		return err
	}
	want := strings.Split(strings.TrimSpace(string(confirmed)), "\n")
	if len(confirmed) == 0 {
		want = nil
	}
	frames, err := s.Frames(project, id)
	if err != nil {
		return err
	}
	if len(frames) != len(want) {
		return ErrNotConfirmed
	}
	data := make([][]byte, len(frames))
	for i, f := range frames {
		b, err := os.ReadFile(f.Path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != want[i] {
			return ErrNotConfirmed
		}
		data[i] = b
	}
	for i, f := range frames {
		if err := send(f.Seq, data[i]); err != nil {
			return err
		}
	}
	return nil
}

// DropFrames deletes a recording's keyframes: the generator returned valid IR, or the
// person said no.
func (s *Store) DropFrames(project event.ProjectID, id string) error {
	dir, err := s.path(project, id)
	if err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(dir, "captures", "frames.confirmed"))
	if err := os.RemoveAll(framesDir(dir)); err != nil {
		return err
	}
	return os.MkdirAll(framesDir(dir), 0o700)
}
