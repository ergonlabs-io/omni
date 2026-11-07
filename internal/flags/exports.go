package flags

// RunsTests says whether a shell command runs a project's tests. It is what the
// detectors use, offered to anything else that has to find a test run in a log.
func RunsTests(cmd string) bool { return runsTests(cmd) }

// WritesFiles says whether a shell command is likely to change files, as a redirect
// or sed -i does, so that it counts as an edit.
func WritesFiles(cmd string) bool { return shellWrites(cmd) }

// TestRan reads a test run's output when no exit status came with it. ran is false
// when the output says nothing was run, and failed says what the output reports.
func TestRan(output string, isError bool) (ran, failed bool) {
	return testOutcome(&Call{HasResult: true, Result: output, IsError: isError})
}
