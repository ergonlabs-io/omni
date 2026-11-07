//go:build race

package docs_test

// raceBuild is a test binary built with -race. It is the worker too, and a
// race-built worker compiles the PDF engine about ten times slower, so the
// tests that inflate hundreds of megabytes leave the race run to the others.
const raceBuild = true
