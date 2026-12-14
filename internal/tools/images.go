package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// What a provider refuses fails the request and every request after it, as the image
// stays in the conversation, so these are the strictest limits either publishes. An
// image comes out of the daemon as base64: this size is 5 MB of that.
const (
	MaxImageBytes = 3_750_000
	maxImageSide  = 8000
)

const imagesDir = "images"

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ImageStore keeps the images a session's tools show its model. Root is the
// sessions directory. They live beside the log and not in it, so a client following
// a session isn't sent them, and an image is named by its content, so a request made
// from the log is the same whenever it's made. What is stored is what is sent: each
// is scaled and stripped once, as it comes in, so the sizes in the log are the
// request's and no later build or setting changes a request already cached.
type ImageStore struct {
	Root    string
	Session event.SessionID
	// Capture keeps pictures as captures: with the session's captures, for the
	// capture retention, and marked so, so only this session's model sees them.
	Capture bool
	// LongEdge is native.image_long_edge. Zero is DefaultImageLongEdge.
	LongEdge int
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

// CheckImage says why a picture can't be shown to a model, or nil if it can.
// Scratch is where one Go can't decode is converted to find out: see fitImage.
func CheckImage(data []byte, scratch string) error {
	_, _, err := fitImage(data, 0, scratch)
	return err
}

// Keep scales an image for the model and stores that. An error says why it can't
// be shown.
func (s *ImageStore) Keep(data []byte) (event.Image, error) {
	session, err := sessionlog.Dir(s.Root, s.Session)
	if err != nil {
		return event.Image{}, err
	}
	// A picture Go can't decode is converted here, under the omni home, where no
	// command can swap what is written.
	data, kind, err := fitImage(data, s.LongEdge, session)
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
