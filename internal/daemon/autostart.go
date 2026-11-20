package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/config"
)

// Autostart starts a detached daemon from the omni binary at exe, unless one
// is already answering. It doesn't wait for the daemon to come up, so a caller
// that needs the socket has to wait for Ready itself.
//
// Two commands racing here both spawn; the lock lets one win and the other
// exits at once. A home that doesn't exist yet is left alone: `omni config
// path` must not create one as a side effect.
func Autostart(home, exe string) error {
	home, err := filepath.Abs(home)
	if err != nil {
		return fmt.Errorf("daemon: resolve home: %w", err)
	}
	if _, err := os.Stat(home); os.IsNotExist(err) {
		return nil
	}
	if Ready(home) {
		return nil
	}

	p := PathsFor(home)
	if err := p.validate(); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	if err := prepareDir(p.Dir); err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	logFile, err := os.OpenFile(p.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, logPerm)
	if err != nil {
		return fmt.Errorf("daemon: %w", err)
	}
	defer logFile.Close()

	// The daemon is a grandchild: sh starts it and exits, so it is never the child of
	// whatever started it. A launch that autostarts it has its agent as a child too,
	// and the writer it serves takes nothing from a process in its own tree as the
	// daemon's (api.Host.ExpectDaemon). A binary that can't run would only fail inside
	// sh, so it is checked here, where the caller hears of it.
	if fi, err := os.Stat(exe); err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
		return fmt.Errorf("daemon: start: %s isn't a program that can run", exe)
	}
	cmd := exec.Command("/bin/sh", "-c", `"$0" serve --detached </dev/null &`, exe)
	// Nothing of the caller's may leak into a process that outlives it. An
	// inherited stdout would hang `$(omni config path)` and `omni init | cat`
	// until the daemon exits, and an inherited working directory would pin
	// whatever directory the command ran from. The home has to be absolute
	// because of that same move.
	cmd.Dir = home
	cmd.Env = append(os.Environ(), config.HomeEnvVar+"="+home)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	detach(cmd)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("daemon: start: %w", err)
	}
	return nil
}
