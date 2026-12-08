package ledger_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func TestReadRecordingPreservesSavedEvidenceAndFillsGaps(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"meta.json", "exchanges.jsonl", "001.request.json", "001.response.json", "002.request.json", "002.response.json"} {
		b, err := os.ReadFile(filepath.Join("testdata", "recordings", "openai-responses", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	rebuilt, err := ledger.FromRecording(dir)
	if err != nil || len(rebuilt) < 2 {
		t.Fatalf("rebuild: %v, %v", rebuilt, err)
	}
	saved := rebuilt[0]
	saved.Flags = []string{ledger.FlagDroppedFrames}
	saved.Output = n(12345) // The live receipt survives a pruned response.
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	data = append(data, []byte(`{"seq":2,"torn`)...)
	path := filepath.Join(dir, ledger.RowsFile)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := ledger.ReadRecording(dir)
	if err != nil || len(rows) != len(rebuilt) || *rows[0].Output != 12345 || rows[0].Flags[0] != ledger.FlagDroppedFrames {
		t.Fatalf("saved evidence and rebuilt gaps: %+v, %v", rows, err)
	}
	if err := os.Remove(filepath.Join(dir, "exchanges.jsonl")); err != nil {
		t.Fatal(err)
	}
	rows, err = ledger.ReadRecording(dir)
	if err != nil || len(rows) != 1 || *rows[0].Output != 12345 {
		t.Fatalf("saved rows without index: %+v, %v", rows, err)
	}
	if err := os.WriteFile(path, []byte("not json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.ReadRecording(dir); err == nil {
		t.Fatal("malformed complete line was ignored")
	}
}

// Saved rows would otherwise be read without anything looking at the format.
func TestReadRecordingRefusesANewerFormatWithSavedRows(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		sessionlog.RecordingFile: `{"format":99}`,
		ledger.RowsFile:          `{"seq":1}` + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if rows, err := ledger.ReadRecording(dir); !errors.Is(err, sessionlog.ErrNewerFormat) {
		t.Fatalf("rows %v, error %v", rows, err)
	}
}
