// Command worker is the document worker alone, for pdfeval's tests to run as built
// without the race detector: a race-built worker takes about ten times as long to
// compile and start the PDF engine, and everything it runs is one process's single
// thread. It is built by those tests, never as part of omni.
package main

import (
	"os"

	"github.com/ergonlabs-io/omni/internal/docs"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == docs.Arg {
		os.Exit(docs.Worker(os.Stdin, os.Stdout))
	}
	os.Exit(2)
}
