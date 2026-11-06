package ledger_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/ledger"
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
