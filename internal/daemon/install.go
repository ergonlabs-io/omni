package daemon

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	launchdLabel = "io.ergonlabs.omni"
	systemdUnit  = "omni.service"

	// restartDelay is in seconds, and it's long on purpose. A service that
	// starts while an autostarted daemon is up is refused the lock and exits
	// nonzero, then retries until it gets it. launchd can't tell that apart
	// from a crash, so this also paces the lines that retry adds to the log.
	restartDelay = 30
)

// Service is a service definition written by Install.
type Service struct {
	Path     string // where the definition was written
	Activate string // shell command that loads it
}

// Install writes a launchd agent ("darwin") or a systemd user unit ("linux")
// that keeps `exe serve` running for the omni home at home, under the user
// directory userHome. It only writes the file: loading a service is the
// user's call, so Activate says how.
//
// A service restarts on failure and stays down after a clean exit, so that
// stopping it with SIGTERM sticks. Writing again replaces an earlier
// definition, which is how a moved binary gets picked up.
func Install(goos, userHome, home, exe string) (Service, error) {
	home, err := filepath.Abs(home)
	if err != nil {
		return Service{}, fmt.Errorf("daemon: resolve home: %w", err)
	}
	p := PathsFor(home)

	var svc Service
	var body string
	switch goos {
	case "darwin":
		// launchd opens the log path itself, so the directory has to exist.
		if err := prepareDir(p.Dir); err != nil {
			return Service{}, fmt.Errorf("daemon: %w", err)
		}
		svc.Path = servicePath(goos, userHome)
		svc.Activate = "launchctl bootstrap gui/$(id -u) " + svc.Path
		body = launchdPlist(exe, home, p.Log)
	case "linux":
		svc.Path = servicePath(goos, userHome)
		svc.Activate = "systemctl --user daemon-reload && systemctl --user enable --now " + systemdUnit
		body = systemdService(exe, home)
	default:
		return Service{}, fmt.Errorf("daemon: no service manager support on %s", goos)
	}

	if err := os.MkdirAll(filepath.Dir(svc.Path), 0o755); err != nil {
		return Service{}, fmt.Errorf("daemon: %w", err)
	}
	if err := os.WriteFile(svc.Path, []byte(body), 0o644); err != nil {
		return Service{}, fmt.Errorf("daemon: %w", err)
	}
	return svc, nil
}

func launchdPlist(exe, home, logPath string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>serve</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>OMNI_HOME</key>
		<string>%s</string>
	</dict>
	<key>WorkingDirectory</key>
	<string>%s</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>%d</integer>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, launchdLabel, xmlText(exe), xmlText(home), xmlText(home), restartDelay, xmlText(logPath), xmlText(logPath))
}

func xmlText(s string) string {
	var b strings.Builder
	// Writing to a strings.Builder can't fail.
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// systemdService is the user unit. KillMode=process stops only the daemon, where
// systemd's default kills everything in the unit's cgroup. A headless session is
// started in a session of its own to outlive the daemon, which launchd lets it do.
// The daemon ends its other children itself as it stops.
func systemdService(exe, home string) string {
	return fmt.Sprintf(`[Unit]
Description=omni daemon

[Service]
ExecStart=%s serve
Environment=%s
WorkingDirectory=%s
Restart=on-failure
RestartSec=%d
KillMode=process

[Install]
WantedBy=default.target
`, systemdQuote(strings.ReplaceAll(exe, "$", "$$")), systemdQuote("OMNI_HOME="+home),
		strings.ReplaceAll(home, "%", "%%"), restartDelay)
}

// systemdQuote makes s one word in a unit file. Percent signs would otherwise
// expand as specifiers. A `$` needs doubling too, but only in ExecStart.
func systemdQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s) + `"`
}
