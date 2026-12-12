package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/benchbrowser"
	"github.com/ergonlabs-io/omni/internal/benchharness/quillmere"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// runInstallBrowser installs the browser driver and its Node runtime into this
// OMNI_HOME from their archives, as a packaged omni's first start does.
func runInstallBrowser(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("install-browser", flag.ExitOnError)
	dir := fs.String("dir", "", "the folder holding the driver's and the Node runtime's .tar.gz")
	_ = fs.Parse(args)
	home, err := config.Home()
	if err != nil {
		return err
	}
	b, err := driver.ForThisBuild(filepath.Join(home, "servers"))
	if err != nil {
		return err
	}
	var logged []string
	item := bundles.Item{Name: "browser driver", Word: "browser", Bundle: b.Shared()}
	bundles.Settle([]bundles.Item{item}, *dir, time.Now(), func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
	if err := b.Verify(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.Join(logged, "; "))
	}
	return nil
}

// runServeSite serves a browser task's made-up site on loopback in the container,
// writing its state after each request. With --wait it waits for one to listen.
func runServeSite(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve-site", flag.ExitOnError)
	site := fs.String("site", "", "the site: "+strings.Join(quillmere.Names(), ", "))
	listen := fs.String("listen", "", "loopback address to serve on")
	state := fs.String("state", "", "where to write the site's state")
	wait := fs.String("wait", "", "wait up to 15 s for a site to listen at this address, then exit")
	_ = fs.Parse(args)
	if *wait != "" {
		deadline := time.Now().Add(15 * time.Second)
		for {
			c, err := net.DialTimeout("tcp", *wait, time.Second)
			if err == nil {
				return c.Close()
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("nothing listens at %s: %w", *wait, err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if ap, err := net.ResolveTCPAddr("tcp", *listen); err != nil || !ap.IP.IsLoopback() {
		return errors.New("--listen must be a loopback address")
	}
	s, err := quillmere.New(*site, *state)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	// The run's key, if the harness gave one: then only omni's browser, which opens
	// each connection with it, is answered. It leaves this environment at once.
	key := os.Getenv(benchbrowser.KeyEnv)
	_ = os.Unsetenv(benchbrowser.KeyEnv)
	fmt.Fprintf(os.Stderr, "serving %s on %s (browser only: %v)\n", *site, ln.Addr(), key != "")
	return s.Serve(ctx, ln, key)
}
