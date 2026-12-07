//go:build !darwin && !linux

package procmem

import "errors"

// GroupRSS reports unknown memory because this platform has no reader.
func GroupRSS(pgid int) (int64, error) {
	return 0, errors.New("process group memory is unavailable on this platform")
}
