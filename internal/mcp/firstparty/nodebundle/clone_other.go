//go:build !darwin && !linux

package nodebundle

import "os"

// clone makes nothing here: copying is the only way.
func clone(*os.File, string, string) (bool, error) { return false, nil }
