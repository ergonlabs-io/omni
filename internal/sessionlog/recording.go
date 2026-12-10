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
// or one from before the format was named, is this format. So is a summary that
// isn't JSON at all: omni writes it whole, through a rename, so that is a damaged
// file, and the reader has always taken what it can from a recording. A summary that
// is JSON but names its format as anything other than a whole number is a format
// this omni doesn't know, and is refused.
func CheckRecording(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, RecordingFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var head map[string]json.RawMessage
	if json.Unmarshal(data, &head) != nil {
		return nil
	}
	raw, named := head["format"]
	if !named || string(raw) == "null" {
		return nil
	}
	var format int
	if json.Unmarshal(raw, &format) != nil || format < 0 {
		return fmt.Errorf("the recording in %s names a format this omni can't read (%s): update omni to read it: %w",
			dir, raw, ErrNewerFormat)
	}
	if format > RecordingFormat {
		return &NewerFormatError{What: fmt.Sprintf("the recording in %s", dir), Format: format, Reads: RecordingFormat}
	}
	return nil
}
