package identity

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// deviceFile holds the device's name, under the omni home.
const deviceFile = "device"

// ErrDeviceNamed refuses a second name. Addresses and policy on other machines come
// to hold this one, so changing it is a deliberate edit of the file, not a command.
var ErrDeviceNamed = errors.New("this device already has a name")

// devicePattern is person-device. A device's name goes in the first part of an
// address, so it can't hold a slash, and having no bare word in it keeps it apart
// from the names a session's own tree uses in policy, "parent" and "child".
var devicePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)+$`)

// CheckDeviceName refuses anything that isn't person-device.
func CheckDeviceName(name string) error {
	// rotate-key is a verb of omni device, so it can't be a name given there.
	if !devicePattern.MatchString(name) || name == "rotate-key" {
		return fmt.Errorf("device name %q: want person-device, like priya-mac, in lower case", name)
	}
	return nil
}

// DeviceName returns the name set for this device, and false if none has been. A
// file that doesn't hold a name is an error, not an unnamed device: setting one
// would then be refused for a name nobody can read.
func DeviceName(home string) (string, bool, error) {
	data, err := os.ReadFile(filepath.Join(home, deviceFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	name := strings.TrimSpace(string(data))
	if err := CheckDeviceName(name); err != nil {
		return "", false, fmt.Errorf("%s: %w", filepath.Join(home, deviceFile), err)
	}
	return name, true, nil
}

// SetDeviceName gives this device its name, once. Naming it the same again is fine.
// The file appears whole or not at all, and of two callers only one gets there.
func SetDeviceName(home, name string) error {
	if err := CheckDeviceName(name); err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(home, deviceFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(name + "\n")
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	err = os.Link(tmp.Name(), filepath.Join(home, deviceFile))
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	have, _, err := DeviceName(home)
	if err != nil {
		return err
	}
	if have != name {
		return fmt.Errorf("%w: %s", ErrDeviceNamed, have)
	}
	return nil
}

// DefaultDeviceName is what a device goes by until it is named: its host name, made
// safe for an address. A host name has no person in it, so it needn't be person-device.
func DefaultDeviceName() string {
	name, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	name, _, _ = strings.Cut(strings.ToLower(name), ".")
	name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, name)
	if name == "" {
		return "unknown"
	}
	return name
}
