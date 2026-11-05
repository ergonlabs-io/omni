package sandbox

import "os"

// A program that links this package becomes the bridge when it is run as one,
// before anything else of its own starts. See BridgeArg.
func init() {
	if len(os.Args) > 1 && os.Args[1] == BridgeArg {
		os.Exit(runBridge(os.Args[2:]))
	}
}
