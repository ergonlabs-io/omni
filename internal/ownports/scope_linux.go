package ownports

import (
	"os"
	"strings"
)

// machineAndBoot are this machine's id, its boot's, and this process's pid
// namespace, each "" if it can't be read. The rule that clears a note from an earlier
// boot of this machine takes one machine id to be one kernel: a cloned image or
// container that shares a machine id with another running kernel, and the home as
// well, would clear that kernel's live notes.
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
