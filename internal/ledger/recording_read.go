package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// ReadRecording reads a recording without opening any file for writing. Saved
// rows preserve live evidence (notably dropped-frame flags) that the response
// bytes cannot recover. Rebuilt rows fill gaps left by a killed row writer and
// supply cache attribution for older rows. Saved rows still work when response
// bodies or the exchange index are no longer available. A torn final usage line
// is ignored; malformed complete lines are errors, never silently free calls.
func ReadRecording(dir string) ([]Row, error) {
	// Saved rows are read without a rebuild, so the format is checked here too.
	if err := sessionlog.CheckRecording(dir); err != nil {
		return nil, fmt.Errorf("ledger: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, RowsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	saved := map[int]Row{}
	if err == nil {
		lines := bytes.Split(data, []byte{'\n'})
		for i, line := range lines[:len(lines)-1] {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var row Row
			if err := json.Unmarshal(line, &row); err != nil || row.Seq < 1 {
				return nil, fmt.Errorf("ledger: invalid %s line %d", RowsFile, i+1)
			}
			saved[row.Seq] = row
		}
	}
	rebuilt, rebuildErr := FromRecording(dir)
	if rebuildErr != nil && len(saved) == 0 {
		return nil, rebuildErr
	}
	for _, row := range rebuilt {
		if old, ok := saved[row.Seq]; ok {
			if old.CacheMissCause == "" {
				old.CacheMissCause = row.CacheMissCause
				old.CacheMissOffset = row.CacheMissOffset
				old.CacheMissPart = row.CacheMissPart
			}
			if old.Agent == "" {
				old.Agent = row.Agent
			}
			row = old
		}
		saved[row.Seq] = row
	}
	rows := make([]Row, 0, len(saved))
	for _, row := range saved {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b Row) int { return a.Seq - b.Seq })
	return rows, nil
}
