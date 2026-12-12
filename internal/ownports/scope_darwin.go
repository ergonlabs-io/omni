package ownports

import (
	"time"

	"golang.org/x/sys/unix"
)

// scope is this boot, which macOS has no pid namespaces within, and when it began.
func scope() (string, time.Time) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return "", time.Time{}
	}
	boot := time.Unix(tv.Unix())
	return boot.UTC().Format(time.RFC3339Nano), boot
}
