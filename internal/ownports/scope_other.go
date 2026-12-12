//go:build !linux && !darwin

package ownports

import (
	"os"
	"time"
)

// scope is the machine, with no boot time known. Neither sandbox runs on such a
// system.
func scope() (string, time.Time) {
	host, _ := os.Hostname()
	return host, time.Time{}
}
