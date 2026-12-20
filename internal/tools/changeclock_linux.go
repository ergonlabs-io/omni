package tools

import (
	"time"

	"golang.org/x/sys/unix"
)

// changeClockNow is now on the clock Linux stamps a file's change time from: the
// coarse one, a kernel tick behind the clock time.Now reads. A file written just
// after a start taken from time.Now could otherwise look older than it.
func changeClockNow() time.Time {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_REALTIME_COARSE, &ts); err != nil {
		return time.Now()
	}
	return time.Unix(ts.Unix())
}
