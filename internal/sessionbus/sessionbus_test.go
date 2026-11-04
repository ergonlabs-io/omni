package sessionbus

import (
	"slices"
	"testing"
)

func TestFind(t *testing.T) {
	defaults := []string{"/run/user/1000/bus", "/run/user/1000/systemd/private"}
	for _, c := range []struct {
		name     string
		env      map[string]string
		paths    []string
		unhidden bool
	}{
		{"nothing set", nil, defaults, false},
		{"runtime directory elsewhere", map[string]string{"XDG_RUNTIME_DIR": "/var/run/me"},
			append(slices.Clone(defaults), "/var/run/me/bus", "/var/run/me/systemd/private"), false},
		{"the usual address", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus"}, defaults, false},
		{"a path of its own, escaped", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/tmp/my%20bus,guid=ab"},
			append(slices.Clone(defaults), "/tmp/my bus"), false},
		{"runtime=yes", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:runtime=yes"}, defaults, false},
		{"abstract", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:abstract=/tmp/dbus-x,guid=ab"}, defaults, true},
		{"tcp after a path", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=/tmp/b;tcp:host=localhost,port=1"},
			append(slices.Clone(defaults), "/tmp/b"), true},
		{"a relative path is no path", map[string]string{"DBUS_SESSION_BUS_ADDRESS": "unix:path=bus"}, defaults, false},
	} {
		got := Find(func(k string) string { return c.env[k] }, 1000)
		if !slices.Equal(got.Paths, c.paths) || got.Unhidden != c.unhidden {
			t.Errorf("%s: got %v %v, want %v %v", c.name, got.Paths, got.Unhidden, c.paths, c.unhidden)
		}
	}
}
