// Command checkbundles checks that a release's directory carries every pinned bundle
// archive, byte for byte, with its hash in checksums.txt. With -built it checks
// instead the archives make browser-driver and make document-engine left under
// dist/<kind>/, with no checksums.txt, which is what a checkout has.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
)

func main() {
	built := flag.Bool("built", false, "check dist/<kind>/<kind>-<os>-<arch>.tar.gz, as the bundle builds leave them, with no checksums.txt")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: checkbundles [-built] <dist>")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	dist := flag.Arg(0)
	check, what := bundles.CheckDist, fmt.Sprintf("%d archives in %s", len(bundles.Pinned()), dist)
	if *built {
		check, what = bundles.CheckBuilt, fmt.Sprintf("the bundles built under %s", dist)
	}
	if err := check(dist); err != nil {
		fmt.Fprintln(os.Stderr, "checkbundles:", err)
		os.Exit(1)
	}
	fmt.Printf("checkbundles: %s are the pinned ones\n", what)
}
