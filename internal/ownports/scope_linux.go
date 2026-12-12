package ownports

import "os"

// scope is the machine, its boot and this process's pid namespace.
func scope() string {
	host, _ := os.Hostname()
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	ns, _ := os.Readlink("/proc/self/ns/pid")
	return host + "\x00" + string(boot) + "\x00" + ns
}
