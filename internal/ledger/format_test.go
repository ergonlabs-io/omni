package ledger

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func TestFromRecordingRefusesANewerRecording(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, SummaryFile), []byte(`{"format":2,"agent":"claude"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exchanges.jsonl"), []byte(`{"seq":1,"type":"request","method":"POST","url":"https://api.anthropic.com/v1/messages"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := FromRecording(dir); !errors.Is(err, sessionlog.ErrNewerFormat) {
		t.Fatalf("FromRecording: %v", err)
	}
}
