package sandbox

import "os"

// external is the backend for sandbox.external: it runs a command as it is. What
// still holds is everything that isn't the backend's: the stripped environment,
// and CheckRead and CheckWrite, which go by the plan.
type external struct {
	system []string
}

func (e external) systemRoots() []string { return e.system }

func (external) argSpace() int { return 1 << 20 }

func (external) wrapper() bool { return false }

func (external) wrap(_ *Sandbox, _ *plan, argv []string, _ string) ([]string, []*os.File, error) {
	return argv, nil, nil
}

// systemRoots is what the read tool can reach of the system, the same as a sandboxed
// session's on this platform, so that moving to external opens no more of it.
func systemRoots(goos string) []string {
	if goos == "darwin" {
		return seatbelt{}.systemRoots()
	}
	return bubblewrap{}.systemRoots()
}
