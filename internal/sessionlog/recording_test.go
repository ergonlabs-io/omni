package sessionlog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestARecordingFromANewerOmniIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		summary string
		newer   bool
	}{
		"none":                 {"", false},
		"unnamed":              {`{"agent":"claude","exchanges":1}`, false},
		"this format":          {`{"format":1,"agent":"claude"}`, false},
		"unreadable":           {`{"format":`, false},
		"newer format":         {`{"format":2,"agent":"claude","later":{}}`, true},
		"format as a string":   {`{"format":"2","agent":"claude"}`, true},
		"format as a fraction": {`{"format":2.5}`, true},
		"format as an object":  {`{"format":{"major":2}}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.summary != "" {
				if err := os.WriteFile(filepath.Join(dir, RecordingFile), []byte(tc.summary), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := CheckRecording(dir)
			if !tc.newer {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, ErrNewerFormat) || !strings.Contains(err.Error(), "format") || !strings.Contains(err.Error(), "2") || !strings.Contains(err.Error(), "update omni") {
				t.Fatalf("CheckRecording: %v", err)
			}
		})
	}
}
