package pdfeval

import (
	"context"
	"os/exec"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// tesseractOCR reads a picture of a page with tesseract, as a stand-in for the
// local OCR model `omni doc look` prefers. It runs on this machine and reads one
// PNG the eval itself drew; nothing leaves the machine.
type tesseractOCR struct{ argv []string }

func (tesseractOCR) Name() string { return "tesseract (stand-in for a local OCR model)" }

func (t tesseractOCR) Read(ctx context.Context, _ tools.Env, picture string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, t.argv[0], append(t.argv[1:], picture, "stdout", "--psm", "4")...).Output()
	return string(out), err
}
