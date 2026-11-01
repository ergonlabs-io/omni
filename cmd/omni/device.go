package main

import (
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/identity"
)

const deviceHelp = `omni device — this device's name

USAGE
    omni device
    omni device <person-device>

With no name, prints what this device is called. With one, sets it, like
priya-mac. It starts every session's address, so it is set once: naming it
again with a different name is refused. Until it's set, the device goes by its
host name.
`

func runDevice(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) > 1 {
		errorf("device takes at most one name\n")
		fmt.Fprint(os.Stderr, deviceHelp)
		return exitUsage
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(os.Stdout, deviceHelp)
		return exitOK
	}
	home, err := config.Home()
	if err != nil {
		return report(err)
	}
	if len(args) == 1 {
		if err := identity.SetDeviceName(home, args[0]); err != nil {
			return report(err)
		}
	}
	name, ok, err := identity.DeviceName(home)
	if err != nil {
		return report(err)
	}
	if !ok {
		name = identity.DefaultDeviceName()
	}
	fmt.Fprintln(os.Stdout, name)
	return exitOK
}
