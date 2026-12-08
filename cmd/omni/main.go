// Command omni runs coding agents: wrapped Claude Code and Codex sessions, and
// native sessions of its own, hosted by a local daemon. This is the daemon and
// the command line that is a client of it.
package main

import (
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/tools/gosearch"
)

// Build metadata, injected via -ldflags -X. A version string without a commit
// is useless for bug reports.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	// The search tool runs this program as its ripgrep when the machine has none. It
	// is checked before any argument is parsed, as these are not omni's.
	if len(os.Args) > 1 && os.Args[1] == gosearch.Arg {
		os.Exit(gosearch.Run(os.Args[2:], os.Stdout, os.Stderr))
	}
	// The document worker is this program too, run by the daemon under the sandbox
	// with its job on stdin.
	if len(os.Args) > 1 && os.Args[1] == docs.Arg {
		os.Exit(docs.Worker(os.Stdin, os.Stdout))
	}
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	// A client's session, which the daemon starts. It isn't a command a person runs.
	if len(argv) > 0 && argv[0] == daemon.HeadlessArg {
		return runHeadless(argv[1:])
	}
	inv, err := ParseArgs(argv)
	if err != nil {
		errorf("%v", err)
		return exitUsage
	}

	switch {
	case inv.WantVersion:
		// stdout: this is requested output, not a diagnostic.
		fmt.Fprintln(os.Stdout, versionString())
		return exitOK
	case inv.WantHelp:
		fmt.Fprint(os.Stdout, helpText())
		return exitOK
	case inv.Subcommand != "":
		return runSubcommand(inv)
	case inv.Agent != "":
		return runAgent(inv)
	default:
		fmt.Fprint(os.Stderr, helpText())
		return exitUsage
	}
}

// errorf writes an omni-originated error to stderr.
//
// Every omni-originated failure carries the "omni: " prefix; the child's output
// never does. That prefix is what disambiguates our exit codes from the
// child's.
func errorf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "omni: "+format+"\n", a...)
}

// usageErr prints an error and the command's help, separated by a blank line.
func usageErr(help, format string, args ...any) int {
	errorf(format, args...)
	fmt.Fprintln(os.Stderr)
	fmt.Fprint(os.Stderr, help)
	return exitUsage
}

// hint prints an indented line without the error prefix.
func hint(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "  "+format+"\n", args...)
}
