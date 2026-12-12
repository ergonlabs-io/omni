//go:build !unix

package ownports

// alive can't tell here, so every note stands. Neither sandbox runs on such a
// system.
func alive(int) bool { return true }
