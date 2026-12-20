// Command worker is the document worker alone, built without the race detector for
// the tests of this package and of pdfeval to run: a race-built worker takes about ten
// times as long to compile and start the PDF engine, and what it runs is one
// thread's work. Each test binary builds it once, and it is never part of omni.
package main

import (
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/docs"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == docs.Arg {
		os.Exit(docs.Worker(os.Stdin, os.Stdout))
	}
	// The tests' fake tesseract, as the test binary plays it: Linux's sandbox lets
	// the worker run only its own program, so the worker plays it too.
	if len(os.Args) > 2 && os.Args[1] == "__fake-tesseract" {
		os.Exit(fakeTesseract(os.Args[2], os.Args[3:]))
	}
	os.Exit(2)
}

// fakeTesseract reads a PNG and answers as tesseract does with no words, or fails.
func fakeTesseract(mode string, args []string) int {
	if len(args) < 2 || args[1] != "stdout" {
		return 2
	}
	if data, err := os.ReadFile(args[0]); err != nil || len(data) < 8 || string(data[1:4]) != "PNG" {
		return 3
	}
	if mode == "fail" {
		return 1
	}
	fmt.Println("level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext")
	return 0
}
