//go:build !darwin && !linux

package docs

import (
	"os"
	"time"
)

func hasXattr(string, string) (bool, error) { return false, nil }

func hasXattrFile(*os.File, string) (bool, error) { return false, nil }

func changed(info os.FileInfo) time.Time { return info.ModTime() }
