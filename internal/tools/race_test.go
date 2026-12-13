//go:build race

package tools

// raceBuild is a test binary built with -race, whose sweep of the process table is
// many times slower than omni's.
const raceBuild = true
