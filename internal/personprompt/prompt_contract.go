//go:build omni_contract

package personprompt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// This file is only in a daemon built with the omni_contract tag, for the desktop
// app's contract tests against a real daemon; no release is built with it. In place
// of a dialog it writes each question to a file in the folder OMNI_CONTRACT_PROMPT
// names, and answers as the file "answer" there says, so a test can say yes or no
// without a person and read exactly what a person would have been shown.

var asked atomic.Int64

// Available reports whether Ask can show a prompt here.
func Available() bool { return os.Getenv("OMNI_CONTRACT_PROMPT") != "" }

// Measure has no dialog to measure in a contract build.
func Measure(context.Context, string) (int, int, error) { return 0, 0, ErrUnavailable }

// Ask records text and answers as the test said.
func Ask(_ context.Context, text string) (bool, error) {
	dir := os.Getenv("OMNI_CONTRACT_PROMPT")
	if dir == "" {
		return false, ErrUnavailable
	}
	if err := Check(text); err != nil {
		return false, err
	}
	n := asked.Add(1)
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("asked-%d.txt", n)), []byte(text), 0o600); err != nil {
		return false, err
	}
	answer, err := os.ReadFile(filepath.Join(dir, "answer"))
	if err != nil {
		return false, nil
	}
	return strings.TrimSpace(string(answer)) == "allow", nil
}
