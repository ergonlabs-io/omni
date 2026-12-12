//go:build !linux && !darwin

package ownports

import "os"

// scope is the machine. Neither sandbox runs on such a system.
func scope() string {
	host, _ := os.Hostname()
	return host
}
