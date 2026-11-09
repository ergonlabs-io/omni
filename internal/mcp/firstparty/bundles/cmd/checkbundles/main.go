// Command checkbundles checks that a release's directory carries every pinned bundle
// archive, byte for byte, with its hash in checksums.txt.
package main

import (
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: checkbundles <dist>")
		os.Exit(2)
	}
	if err := bundles.CheckDist(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "checkbundles:", err)
		os.Exit(1)
	}
	fmt.Printf("checkbundles: %d archives in %s are the pinned ones\n", len(bundles.Pinned()), os.Args[1])
}
