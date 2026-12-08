package sessionlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// RecordingFile is a recording's own summary, beside its exchanges.jsonl, usage.jsonl
// and body files.
const RecordingFile = "recording.json"

// RecordingFormat is the format of a recording: recording.json, exchanges.jsonl,
// usage.jsonl and the numbered body files. recording.json names it, as "format", and
// one that doesn't is format 1. The rows of exchanges.jsonl and usage.jsonl are in
// the recording's format and don't each repeat it. recording.json is written when a
// recording starts, so it says so before the first row does.
//
// As for a session, a change an older build would read wrongly needs a new number,
// and a new optional field doesn't.
const RecordingFormat = 1

// CheckRecording refuses a recording a newer omni wrote. One with no recording.json,
// or one from before the format was named, is this format. A summary that doesn't
// parse is left to the reader, which has always taken what it can from a recording.
func CheckRecording(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, RecordingFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var head struct {
		Format int `json:"format"`
	}
	if json.Unmarshal(data, &head) != nil {
		return nil
	}
	if head.Format > RecordingFormat {
		return &NewerFormatError{What: fmt.Sprintf("the recording in %s", dir), Format: head.Format, Reads: RecordingFormat}
	}
	return nil
}
