package driver

import "github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"

type Locked = nodebundle.Locked

func CheckLockfile(lockfile, pkg []byte, p Pins) ([]Locked, error) {
	return nodebundle.CheckLockfile(lockfile, pkg, p.Pins)
}
