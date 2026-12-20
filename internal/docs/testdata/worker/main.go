// Command worker is the document worker alone, built without the race detector for
// the tests of this package and of pdfeval to run: a race-built worker takes about ten
// times as long to compile and start the PDF engine, and what it runs is one
// thread's work. Each test binary builds it once, and it is never part of omni.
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
