package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionbus"
)

// browserDir holds a browser profile per project, in the omni home, which
// the sandbox's floor hides from every command at every level.
const browserDir = "browser"

// projectID is what a project's ID looks like (see project.newID). A profile's folder
// is named by it, so anything else is refused rather than joined into a path.
var projectID = regexp.MustCompile(`^prj_[A-Za-z0-9]{1,64}$`)

// errNoProject is a session that belongs to no project, which therefore has no
// browser: there is no profile it could be given.
var errNoProject = errors.New("this session belongs to no project, so it has no browser")

// browserProfile is a project's profile: ~/.omni/browser/<prj_id>. Only the daemon
// chooses it, from the session's project, so no repository file or model can name
// one. A project's ID outlives a rename or a move, and every worktree of a repository
// resolves to the same project, so they all share it.
func browserProfile(home string, id event.ProjectID) (string, error) {
	if id == "" {
		return "", errNoProject
	}
	if !projectID.MatchString(string(id)) {
		return "", fmt.Errorf("%q isn't a project ID, so it has no browser profile", id)
	}
	return filepath.Join(home, browserDir, string(id)), nil
}

// prepareBrowser is what the daemon chooses for a launch of a browser server: the
// Chrome or Edge it drives, checked against the driver's pin, its project's profile,
// and whether it has a window. Other servers get nothing.
//
// How the browser keeps cookies (atRest) is decided first, as it decides the browser:
// on macOS, one that keeps them under an OS key is only ever omni's own Chrome for
// Testing, whose Keychain item isn't the person's Chrome's (see browserkey.go).
//
// A browser that keeps no sign-ins (firstparty.Definition.KeepsSignIns), which is
// omni's below the signed-in level, gets its profile emptied first, so nothing a
// person or a site left in it, a sign-in included, outlives a launch. So does one
// whose Chrome for Testing is too old to keep sign-ins in. A project's browser
// launches only once the one before it has stopped, so no Chrome has the profile open
// meanwhile.
func prepareBrowser(home string, headed func() bool) func(firstparty.Definition, firstparty.Scope) ([]string, error) {
	return func(def firstparty.Definition, scope firstparty.Scope) ([]string, error) {
		if def.Tier == "" {
			return nil, nil
		}
		profile, err := browserProfile(home, scope.Project)
		if err != nil {
			return nil, err
		}
		// A launch refused for want of a keyring still empties what it should, so the
		// refusal waits until after.
		keys, noKey := atRest(def.Level)
		if benchProfiles {
			// A bench build's browser keeps no sign-in and runs in a throwaway home in a
			// container with no keyring, so its cookies keep Chromium's fixed key.
			keys, noKey = nil, nil
		}
		signedOut := def.KeepsSignIns() != nil
		if goos == "darwin" && signedOut {
			// A browser that keeps no sign-ins starts from an empty profile every time,
			// headless, and nobody can take it over to sign in, so it needs no key the
			// Mac holds: its cookies keep Chromium's fixed key, as practice sites' do.
			// It never asks the login Keychain, so an item another Chromium made there
			// is no reason for it not to start.
			keys, noKey = nil, nil
		}
		own := ownKey(keys)
		// On macOS real websites get only omni's own Chrome for Testing, which this
		// omni pins, signed out or not, or, signed out from the app's own daemon, the
		// browser the app carries (appBrowser). Practice sites, and a bench build's
		// browser, get the Chrome or Edge this computer has.
		cft := goos == "darwin" && def.Level > enablement.Mock && !benchProfiles
		if signedOut || (own && cftStopped()) {
			if err := os.RemoveAll(profile); err != nil {
				return nil, fmt.Errorf("the browser's profile couldn't be emptied, so it won't start: %w", err)
			}
		}
		if noKey != nil {
			return nil, noKey
		}
		var chrome driver.Chrome
		var app []string
		host, inApp := appBrowser()
		switch {
		case cft && signedOut && !own && inApp:
			// The app's own daemon runs real websites in the browser the app carries,
			// which keeps no sign-ins either, so it needs no Chrome for Testing.
			chrome.Path, app = host.Path, []string{"--app-browser", host.Version}
			if err := markSignedOutIn(profile, "app"); err != nil {
				return nil, err
			}
		case own || cft:
			if chrome, err = findCfT(filepath.Join(home, shippedServers)); err != nil {
				return nil, notReady(err)
			}
			if own {
				err = keyProfile(home, profile, chrome.Version)
			} else {
				err = markSignedOut(profile)
			}
			if err != nil {
				return nil, err
			}
		default:
			if chrome, err = driver.FindChrome(); err != nil {
				return nil, err
			}
			if goos == "darwin" {
				if err := markMock(profile); err != nil {
					return nil, err
				}
			}
		}
		// A Chrome that can't register as an app aborts, and macOS shows the person a
		// crash for it: refuse first, in a sentence.
		if err := appsReachable(); err != nil {
			return nil, err
		}
		// A window is somewhere a person could sign in, so a browser that keeps no
		// sign-ins runs headless whatever browser_headed says. The pane still shows
		// it. Refusing the launch instead would stop the agent's browser over a
		// setting for watching it.
		mode := "--headless"
		if headed() && def.KeepsSignIns() == nil {
			mode = "--headed"
		}
		args := append([]string{"--profile", profile, "--chrome", chrome.Path, mode}, app...)
		if !hasGUI() {
			args = append(args, "--no-gui")
		}
		return append(args, keys...), nil
	}
}

// atRest is how a browser at a level keeps its cookies on disk. Practice sites
// on this computer keep Playwright's defaults: a mock keychain and Chromium's fixed
// key, which is no protection, for cookies that are a test's. Anything above that may
// hold a real sign-in, so the OS keys them: the login Keychain on macOS, and a
// Secret Service keyring on Linux. On macOS that is the item omni's own Chrome for
// Testing makes, never the person's Chrome's. With no keyring on Linux it doesn't
// start, rather than fall back to the fixed key.
func atRest(level enablement.Level) ([]string, error) {
	if level <= enablement.Mock {
		return nil, nil
	}
	if goos == "linux" {
		if err := keyring(); err != nil {
			return nil, fmt.Errorf("%w (%v)", errNoKeyring, err)
		}
	}
	return []string{"--os-keys"}, nil
}

// errNoKeyring is a Linux session with nowhere to keep a key for sign-ins.
var errNoKeyring = errors.New("omni keeps browser sign-ins only under a key your computer holds, and this Linux session " +
	"has no keyring (Secret Service) running, so the browser won't start for real websites")

// keyring says why no Secret Service answers on the session bus, or nil when one
// does: it is asked to open a session, as Chrome's libsecret does. A bus alone isn't a
// keyring, and Chrome given one with nothing on it may fall back to its fixed key. The
// driver also refuses a profile whose cookies show that it did. It is a variable so
// tests can say.
var keyring = func() error {
	ctx, cancel := context.WithTimeout(context.Background(), keyringWait)
	defer cancel()
	return sessionbus.SecretService(ctx, os.Getenv, os.Getuid())
}

// keyringWait is how long a keyring has to answer, which includes the bus starting it.
const keyringWait = 15 * time.Second

// Browsers are the daemon's project browsers, as the protocol's project methods
// need them: one to clear, or to go with its project.
type Browsers struct {
	home     string
	launcher *firstparty.Launcher
}

// Clear stops a project's browser and deletes its profile, with every sign-in and
// cookie in it. A session using the browser has to stop first.
func (b Browsers) Clear(id event.ProjectID) error {
	profile, err := browserProfile(b.home, id)
	if err != nil {
		return fmt.Errorf("%w %v", project.ErrInvalid, err)
	}
	return b.launcher.Retire(id, func() error { return os.RemoveAll(profile) })
}

// Retire stops a project's browser, deletes its profile, and then runs then, which
// removes the project. The profile goes first: a removal that fails part way leaves
// a project with an empty profile, never a profile with no project.
func (b Browsers) Retire(id event.ProjectID, then func() error) error {
	profile, err := browserProfile(b.home, id)
	if err != nil {
		return fmt.Errorf("%w %v", project.ErrInvalid, err)
	}
	return b.launcher.Retire(id, func() error {
		if err := os.RemoveAll(profile); err != nil {
			return err
		}
		return then()
	})
}

// pruneBrowsers deletes every profile whose project is gone, and anything else in
// the browser folder, such as an older build's one shared profile. It runs as the daemon
// starts, before any browser can, so what a removal left behind goes then. With keep
// false, which is a browser that keeps no sign-ins, every profile goes: a sign-in an
// earlier omni kept, or one a browser left as it stopped, isn't left on disk until
// its project's browser next starts.
func pruneBrowsers(home string, projects *project.Store, keep bool) error {
	dir := filepath.Join(home, browserDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		id := event.ProjectID(e.Name())
		if keep && projectID.MatchString(string(id)) && e.IsDir() {
			_, err := projects.Get(id)
			if err == nil {
				continue
			}
			if !errors.Is(err, project.ErrNotFound) {
				// Unsure is kept: a profile is only ever deleted for a project known to be gone.
				errs = append(errs, err)
				continue
			}
		}
		errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	return errors.Join(errs...)
}

// keepsSignIns says the browser in catalog keeps what a person signs in to in it.
func keepsSignIns(catalog []firstparty.Definition) bool {
	for _, d := range catalog {
		if d.Name == browserName {
			return d.KeepsSignIns() == nil
		}
	}
	return false
}

// appsReachable says Chrome could start from the daemon's process. It is a variable so
// tests can say.
var appsReachable = driver.AppsReachable

// hasGUI says a window could be shown to the person: not over SSH, and on Linux only
// with a display. The browser refuses to pop out without one. It is a variable
// so tests can say.
var hasGUI = func() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	if runtime.GOOS == "linux" {
		return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	}
	return true
}
