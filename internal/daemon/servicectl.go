package daemon

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Installed is a service definition on disk, as Install writes it.
type Installed struct {
	Path string // the definition
	Exe  string // the omni it runs
	goos string
}

// servicePath is where Install puts the definition, or "" where there's none.
func servicePath(goos, userHome string) string {
	switch goos {
	case "darwin":
		return filepath.Join(userHome, "Library", "LaunchAgents", launchdLabel+".plist")
	case "linux":
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			dir = filepath.Join(userHome, ".config")
		}
		return filepath.Join(dir, "systemd", "user", systemdUnit)
	}
	return ""
}

var (
	plistProgram = regexp.MustCompile(`<key>ProgramArguments</key>\s*<array>\s*<string>([^<]*)</string>`)
	unitProgram  = regexp.MustCompile(`(?m)^ExecStart="((?:[^"\\]|\\.)*)" serve$`)
)

// FindService returns the service installed for the omni home at home. One that runs
// another home's daemon isn't it.
func FindService(userHome, home string) (Installed, bool) {
	return findService(runtime.GOOS, userHome, home)
}

func findService(goos, userHome, home string) (Installed, bool) {
	path := servicePath(goos, userHome)
	if path == "" {
		return Installed{}, false
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return Installed{}, false
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return Installed{}, false
	}
	svc := Installed{Path: path, goos: goos}
	switch goos {
	case "darwin":
		if !strings.Contains(string(body), "<key>OMNI_HOME</key>\n\t\t<string>"+xmlText(home)+"</string>") {
			return Installed{}, false
		}
		if m := plistProgram.FindSubmatch(body); m != nil {
			var s struct {
				Text string `xml:",chardata"`
			}
			if xml.Unmarshal([]byte("<s>"+string(m[1])+"</s>"), &s) == nil {
				svc.Exe = s.Text
			}
		}
	case "linux":
		if !strings.Contains(string(body), "Environment="+systemdQuote("OMNI_HOME="+home)+"\n") {
			return Installed{}, false
		}
		if m := unitProgram.FindSubmatch(body); m != nil {
			svc.Exe = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `%%`, `%`, `$$`, `$`).Replace(string(m[1]))
		}
	}
	return svc, true
}

// Runs reports whether the service starts the program at exe.
func (s Installed) Runs(exe string) bool {
	a, aerr := os.Stat(s.Exe)
	b, berr := os.Stat(exe)
	return aerr == nil && berr == nil && os.SameFile(a, b)
}

// Loaded reports whether the service manager has this definition loaded. A service of
// the same name loaded from another file is someone else's, and is left alone: that
// is also what keeps a made-up user home from reaching the real one's service.
func (s Installed) Loaded() bool {
	var out []byte
	var err error
	var want string
	switch s.goos {
	case "darwin":
		out, err = exec.Command("launchctl", "print", launchdTarget()).Output()
		want = "path = " + s.Path
	case "linux":
		out, err = exec.Command("systemctl", "--user", "show", "--property=FragmentPath", systemdUnit).Output()
		want = "FragmentPath=" + s.Path
	}
	if err != nil || want == "" {
		return false
	}
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// Start has the service manager start the service. It must be loaded.
func (s Installed) Start() error {
	if s.goos == "darwin" {
		return manager("launchctl", "kickstart", launchdTarget())
	}
	return manager("systemctl", "--user", "start", systemdUnit)
}

// Remove unloads the service, if it is loaded, and deletes its definition. One that
// can't be unloaded keeps its file, so there is still something to unload it by.
func (s Installed) Remove() error {
	loaded := s.Loaded()
	if loaded {
		var err error
		if s.goos == "darwin" {
			err = manager("launchctl", "bootout", launchdTarget())
		} else {
			err = manager("systemctl", "--user", "disable", "--now", systemdUnit)
		}
		if err != nil {
			return err
		}
	}
	if err := os.Remove(s.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("daemon: %w", err)
	}
	if loaded && s.goos == "linux" {
		return manager("systemctl", "--user", "daemon-reload")
	}
	return nil
}

func launchdTarget() string { return "gui/" + strconv.Itoa(os.Getuid()) + "/" + launchdLabel }

func manager(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("daemon: %s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
