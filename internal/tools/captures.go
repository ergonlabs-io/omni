package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// CapturesDir is where in a session's directory its captures are: page text and
// pictures of pages. They are beside the log and not in it, under the omni home,
// which no sandboxed command can read, and nothing else is kept there, so removing
// what is old is removing files by age.
const CapturesDir = "captures"

// CaptureStore keeps what a browser showed a session's model, apart from the log.
// Root is the sessions directory.
type CaptureStore struct {
	Root    string
	Session event.SessionID
}

// Keep stores a call's output and says how the log names it.
func (s *CaptureStore) Keep(output []byte) (event.Capture, error) {
	if s == nil || s.Root == "" {
		return event.Capture{}, errors.New("this session has nowhere to keep a capture")
	}
	sum := sha256.Sum256(output)
	ref := event.Capture{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(output)), Session: s.Session}
	if err := keepFile(s.Root, s.Session, CapturesDir, ref.SHA256, output); err != nil {
		return event.Capture{}, err
	}
	return ref, nil
}

// keepFile writes data to <session>/<dir>/<name>, whole or not at all.
func keepFile(root string, id event.SessionID, dir, name string, data []byte) error {
	session, err := sessionlog.Dir(root, id)
	if err != nil {
		return err
	}
	dir = filepath.Join(session, dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".keep-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	// A capture taken again is new again: its age is from the last time it was seen.
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

// CaptureRequestsGone is why a session's stored requests were removed when one of its
// captures was: they carried the page to the model, and go with it.
const CaptureRequestsGone = "it carried a page omni's browser showed, and those are removed after sessions.capture_retention_days"

// CaptureKept says whether a session's capture, page text or picture, is still kept
// under the sessions directory root.
func CaptureKept(root string, session event.SessionID, sha256 string) bool {
	if !digestPattern.MatchString(sha256) {
		return false
	}
	dir, err := sessionlog.Dir(root, session)
	if err != nil {
		return false
	}
	_, err = os.Lstat(filepath.Join(dir, CapturesDir, sha256))
	return err == nil
}

// LoadCapture reads a capture the log names, under the sessions directory root, for
// the session asking. Only the session that took a capture gets it back: a fork's
// copied entries name the session they came from, and a fork doesn't inherit what
// a browser showed another session. The log is trusted only as far as the digest.
func LoadCapture(root string, asking event.SessionID, c event.Capture) ([]byte, bool) {
	if c.Session != asking || !digestPattern.MatchString(c.SHA256) {
		return nil, false
	}
	session, err := sessionlog.Dir(root, c.Session)
	if err != nil {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(session, CapturesDir, c.SHA256))
	if err != nil {
		return nil, false
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]) == c.SHA256
}

// captureNote is what the log holds in place of a capture's text.
func captureNote(c event.Capture) json.RawMessage {
	out, _ := json.Marshal(fmt.Sprintf("[page capture, %d bytes, kept apart from the log for a short time]", c.Size))
	return out
}

// uncapturedNote is what the log holds when a capture couldn't be kept apart. The
// text isn't put in the log instead.
func uncapturedNote(size int, err error) json.RawMessage {
	out, _ := json.Marshal(fmt.Sprintf("[page capture, %d bytes: not kept, as it couldn't be kept apart from the log: %v]", size, err))
	return out
}
