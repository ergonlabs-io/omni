//go:build !linux && !darwin

package ownports

// machineAndBoot knows nothing here, so no note is ever found stale but by its
// process. Neither sandbox runs on such a system.
func machineAndBoot() (machine, boot, ns string) { return "", "", "" }
