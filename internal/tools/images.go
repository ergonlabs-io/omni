package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg" // for image.Decode
	_ "image/png"  // for image.Decode
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// What a provider refuses fails the request and every request after it, as the image
// stays in the conversation, so these are the strictest limits either publishes. An
// image comes out of the daemon as base64: this size is 5 MB of that.
const (
	MaxImageBytes  = 3_750_000
	maxImageSide   = 8000
	maxImagePixels = 32 << 20 // what one decode may cost, at 4 bytes each
)

const imagesDir = "images"

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ImageStore keeps the images a session's tools show its model. Root is the
// sessions directory. They live beside the log and not in it, so a client following
// a session isn't sent them, and an image is named by its content, so a request made
// from the log is the same whenever it's made.
type ImageStore struct {
	Root    string
	Session event.SessionID
	// Capture keeps pictures as captures: with the session's captures, for the
	// capture retention, and marked so, so only this session's model sees them.
	Capture bool
}

// Captures is the store for pictures of pages, which are captures. Nil stays nil.
func (s *ImageStore) Captures() *ImageStore {
	if s == nil {
		return nil
	}
	c := *s
	c.Capture = true
	return &c
}

// imageType is the type of what data is, whatever anyone called it. WebP isn't here:
// nothing in the standard library can check one.
func imageType(data []byte) (string, bool) {
	kind := http.DetectContentType(data)
	return kind, slices.Contains([]string{"image/png", "image/jpeg", "image/gif"}, kind)
}

// checkImage reads the whole image, because a provider refuses a broken one.
func checkImage(data []byte, kind string) error {
	if len(data) > MaxImageBytes {
		return fmt.Errorf("it is over %d bytes", MaxImageBytes)
	}
	conf, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return errors.New("it can't be read as an image")
	}
	if conf.Width > maxImageSide || conf.Height > maxImageSide || conf.Width*conf.Height > maxImagePixels {
		return fmt.Errorf("it is too large, at %dx%d", conf.Width, conf.Height)
	}
	if kind == "image/gif" {
		all, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return errors.New("it can't be read as an image")
		}
		if len(all.Image) != 1 {
			return errors.New("it is animated")
		}
		return nil
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return errors.New("it can't be read as an image")
	}
	return nil
}

// CheckImage says what type an image is, or why it can't be shown to a model.
func CheckImage(data []byte) (string, error) {
	kind, ok := imageType(data)
	if !ok {
		return "", errors.New("it isn't a PNG, JPEG or GIF")
	}
	return kind, checkImage(data, kind)
}

// Keep checks an image and stores it. An error says why it can't be shown.
func (s *ImageStore) Keep(data []byte) (event.Image, error) {
	kind, err := CheckImage(data)
	if err != nil {
		return event.Image{}, err
	}
	session, err := sessionlog.Dir(s.Root, s.Session)
	if err != nil {
		return event.Image{}, err
	}
	sum := sha256.Sum256(data)
	img := event.Image{MediaType: kind, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Session: s.Session, Capture: s.Capture}
	if s.Capture {
		if err := keepFile(s.Root, s.Session, CapturesDir, img.SHA256, data); err != nil {
			return event.Image{}, err
		}
		return img, nil
	}
	dir := filepath.Join(session, imagesDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return event.Image{}, err
	}
	tmp, err := os.CreateTemp(dir, ".image-*")
	if err != nil {
		return event.Image{}, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return event.Image{}, err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, img.SHA256)); err != nil {
		return event.Image{}, err
	}
	return img, nil
}

// LoadImage reads an image a log names, under the sessions directory root. The log
// is only trusted as far as the digest: a file that doesn't match isn't sent. Session
// is the one that holds the copy, so a fork's copied entries still find it. A
// capture is found only for the session that took it: see LoadCapture.
func LoadImage(root string, img event.Image) ([]byte, bool) {
	if !digestPattern.MatchString(img.SHA256) {
		return nil, false
	}
	session, err := sessionlog.Dir(root, img.Session)
	if err != nil {
		return nil, false
	}
	dir := imagesDir
	if img.Capture {
		dir = CapturesDir
	}
	data, err := os.ReadFile(filepath.Join(session, dir, img.SHA256))
	if err != nil {
		return nil, false
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]) == img.SHA256
}
