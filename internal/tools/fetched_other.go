//go:build !darwin && !linux

package tools

import (
	"errors"
	"os"
	"time"
)

// openUnfollowed has no link-safe open here, so nothing is marked.
func openUnfollowed(string) (*os.File, error) { return nil, errors.ErrUnsupported }

func changeTime(*os.File) (time.Time, bool) { return time.Time{}, false }
