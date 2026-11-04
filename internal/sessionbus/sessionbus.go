// Package sessionbus says where a Linux desktop's session bus is. The Secret
// Service, which holds omni's MCP sign-ins there, answers on that bus, so a
// command that can connect to it can ask for them. The sandbox hides what this
// finds; what it can't hide, it reports, so an approval can say so.
package sessionbus

import (
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Reach is how a program could get to the session bus, and to what starts
// programs outside any sandbox: systemd's own socket, which systemd-run --user
// uses when there is no bus.
type Reach struct {
	// Paths are the sockets that could be the bus or systemd's: where the
	// environment says the bus is, and where it is by default. Some won't exist.
	Paths []string
	// Unhidden says an address has no path, which no mount can take away: an
	// abstract socket, or TCP.
	Unhidden bool
}

// Find reads the environment as a D-Bus client would, through getenv, for the
// user with uid. It doesn't look at the filesystem.
func Find(getenv func(string) string, uid int) Reach {
	var r Reach
	add := func(p string) {
		if filepath.IsAbs(p) && !slices.Contains(r.Paths, filepath.Clean(p)) {
			r.Paths = append(r.Paths, filepath.Clean(p))
		}
	}
	// With no address a client tries the runtime directory, which systemd makes
	// at /run/user/<uid> whatever XDG_RUNTIME_DIR says by the time omni runs.
	runtimes := []string{"/run/user/" + strconv.Itoa(uid)}
	if dir := getenv("XDG_RUNTIME_DIR"); dir != "" {
		runtimes = append(runtimes, dir)
	}
	for _, dir := range runtimes {
		add(filepath.Join(dir, "bus"))
		add(filepath.Join(dir, "systemd", "private"))
	}
	for _, addr := range strings.Split(getenv("DBUS_SESSION_BUS_ADDRESS"), ";") {
		if addr = strings.TrimSpace(addr); addr == "" {
			continue
		}
		transport, rest, _ := strings.Cut(addr, ":")
		keys := map[string]string{}
		for _, kv := range strings.Split(rest, ",") {
			k, v, _ := strings.Cut(kv, "=")
			if unescaped, err := url.PathUnescape(v); err == nil {
				v = unescaped
			}
			keys[k] = v
		}
		switch {
		case transport == "unix" && keys["path"] != "":
			add(keys["path"])
		case transport == "unix" && keys["runtime"] == "yes":
			// The runtime directory's bus, which is already on the list.
		default:
			// abstract=, tcp:, nonce-tcp:, and anything else that isn't a path. A
			// listen-only key such as dir= in a client's address isn't one either.
			r.Unhidden = true
		}
	}
	return r
}
