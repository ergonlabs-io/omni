package driver

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Servers is the code of the servers that run on the driver. The build puts it in
// every bundle at the same paths, so the manifest pins it with the rest, and a server
// can't change without its bundle's pin changing too.
//
//go:embed server
var Servers embed.FS

// BrowserScript is the browser server's path in a bundle.
const BrowserScript = "server/browser.js"

// Chrome is an installed Chrome or Edge.
type Chrome struct {
	// Path is the executable.
	Path string
	// Version is what the browser says it is, as 156.0.8078.80.
	Version string
}

// installs are where Chrome and Edge put themselves, in the order they're tried. A
// macOS entry is an app, whose version its Info.plist says without running it.
var installs = map[string][]string{
	"darwin": {"/Applications/Google Chrome.app", "~/Applications/Google Chrome.app", "/Applications/Microsoft Edge.app", "~/Applications/Microsoft Edge.app"},
	"linux":  {"/opt/google/chrome/chrome", "/usr/bin/google-chrome-stable", "/usr/bin/google-chrome", "/opt/microsoft/msedge/msedge", "/usr/bin/microsoft-edge-stable"},
}

// ErrNoChrome is a computer with no Chrome or Edge the driver may drive. omni's own
// Chrome for Testing (omni setup chrome) is used only where it keeps cookies under an
// OS key on macOS, so it isn't a fallback here. A person reads it when omni's browser
// won't start, so it says what to do.
var ErrNoChrome = errors.New("omni browses the web with Google Chrome or Microsoft Edge, and neither is installed where omni looks. " +
	"Install Google Chrome, then try again")

// FindChrome is the first installed Chrome or Edge that SystemChrome allows. When
// every install is the wrong version, the error is the first one's
// *ChromeVersionError, which says what to update.
func FindChrome() (Chrome, error) {
	home, _ := os.UserHomeDir()
	var problems []string
	var wrong *ChromeVersionError
	for _, at := range installs[runtime.GOOS] {
		if rest, ok := strings.CutPrefix(at, "~/"); ok {
			if home == "" {
				continue
			}
			at = filepath.Join(home, rest)
		}
		c, err := inspect(at)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = SystemChrome(c.Version)
		}
		if err == nil {
			return c, nil
		}
		var version *ChromeVersionError
		if errors.As(err, &version) {
			version.Browser = browserName(at)
			if wrong == nil {
				wrong = version
			}
		}
		problems = append(problems, fmt.Sprintf("%s: %v", at, err))
	}
	if wrong != nil {
		return Chrome{}, wrong
	}
	if len(problems) == 0 {
		return Chrome{}, ErrNoChrome
	}
	return Chrome{}, fmt.Errorf("%w (%s)", ErrNoChrome, strings.Join(problems, "; "))
}

var (
	plistVersion = regexp.MustCompile(`<key>CFBundleShortVersionString</key>\s*<string>([0-9.]+)</string>`)
	plistProgram = regexp.MustCompile(`<key>CFBundleExecutable</key>\s*<string>([^<]+)</string>`)
	saysVersion  = regexp.MustCompile(`\b([0-9]+(\.[0-9]+){1,3})\s*$`)
)

// inspect reads one install. An app says what it is in its Info.plist. Anything
// else is asked, which is the one way Linux has.
func inspect(at string) (Chrome, error) {
	if strings.HasSuffix(at, ".app") {
		plist, err := os.ReadFile(filepath.Join(at, "Contents", "Info.plist"))
		if err != nil {
			return Chrome{}, err
		}
		v, p := plistVersion.FindSubmatch(plist), plistProgram.FindSubmatch(plist)
		if v == nil || p == nil || strings.ContainsAny(string(p[1]), "/\x00") {
			return Chrome{}, errors.New("its Info.plist doesn't say its version and program")
		}
		program := filepath.Join(at, "Contents", "MacOS", string(p[1]))
		if _, err := os.Stat(program); err != nil {
			return Chrome{}, err
		}
		return Chrome{Path: program, Version: string(v[1])}, nil
	}
	if _, err := os.Stat(at); err != nil {
		return Chrome{}, err
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	out, err := exec.CommandContext(ctx, at, "--version").Output()
	if err != nil {
		return Chrome{}, fmt.Errorf("asking its version: %w", err)
	}
	v := saysVersion.FindStringSubmatch(strings.TrimSpace(string(out)))
	if v == nil {
		return Chrome{}, fmt.Errorf("it gave its version as %q", strings.TrimSpace(string(out)))
	}
	return Chrome{Path: at, Version: v[1]}, nil
}
