package ownports

import (
	"bufio"
	"bytes"
	"os"
	"strconv"
	"time"
)

// scope is this boot and this process's pid namespace, and when the boot began.
func scope() (string, time.Time) {
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	ns, _ := os.Readlink("/proc/self/ns/pid")
	return string(boot) + "\x00" + ns, bootTime()
}

// bootTime is btime in /proc/stat, in seconds since the epoch.
func bootTime() time.Time {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if v, ok := bytes.CutPrefix(sc.Bytes(), []byte("btime ")); ok {
			if n, err := strconv.ParseInt(string(bytes.TrimSpace(v)), 10, 64); err == nil {
				return time.Unix(n, 0)
			}
		}
	}
	return time.Time{}
}
