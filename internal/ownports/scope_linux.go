package ownports

import (
	"os"
	"strings"
)

// machineAndBoot are this machine's id, its boot's, and this process's pid
// namespace. Either id is "" if it can't be read.
func machineAndBoot() (machine, boot, ns string) {
	for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if data, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(data)) != "" {
			machine = strings.TrimSpace(string(data))
			break
		}
	}
	data, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	ns, _ = os.Readlink("/proc/self/ns/pid")
	return machine, strings.TrimSpace(string(data)), ns
}
