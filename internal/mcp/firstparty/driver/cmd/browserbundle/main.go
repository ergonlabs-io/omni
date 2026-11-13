// Command browserbundle builds either independently pinned Node bundle. It is a
// build-time command; no document engine is launched or exposed by it.
package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle/build"
	"os"
	"time"
)

func main() {
	kind := flag.String("bundle", "browser-driver", "browser-driver or document-engine")
	out := flag.String("out", "", "where bundles go (default dist/<bundle>)")
	only := flag.String("platform", "", "build only this platform")
	write := flag.Bool("write", false, "record bundle hashes in pins.json")
	flag.Parse()
	c := build.Config{Kind: nodebundle.Kind(*kind), Out: *out, Only: *only, Write: *write}
	switch c.Kind {
	case nodebundle.BrowserDriver:
		c.PinsPath = "internal/mcp/firstparty/driver/pins.json"
		c.Servers = driver.Servers
	case nodebundle.DocumentEngine:
		c.PinsPath = "internal/mcp/firstparty/documentengine/pins.json"
		c.Notices = true
		c.NodePinsPath = "internal/mcp/firstparty/driver/pins.json"
		script, err := os.ReadFile("internal/docs/engine.mjs")
		if err != nil {
			fmt.Fprintln(os.Stderr, "browserbundle:", err)
			os.Exit(1)
		}
		for _, spec := range nodebundle.Specifiers(script) {
			c.Entries = append(c.Entries, spec)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown bundle", *kind)
		os.Exit(1)
	}
	if c.Out == "" {
		c.Out = "dist/" + *kind
	}
	if err := build.Run(context.Background(), c, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "browserbundle:", err)
		os.Exit(1)
	}
}
