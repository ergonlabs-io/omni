package pdfeval_test

import (
	"os"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
)

// TestMain lets this test binary be the document worker, as omni's own is.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == docs.Arg {
		os.Exit(docs.Worker(os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}
