//go:build !darwin && !linux

package downloadmark

import (
	"errors"
	"os"
)

var errNoXattrs = errors.New("this system keeps no extended attributes")

func has(*os.File, string) (bool, error)   { return false, nil }
func get(*os.File, string) ([]byte, error) { return nil, errNoXattrs }
func set(*os.File, string, []byte) error   { return errNoXattrs }
