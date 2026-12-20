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

// othersUnopenable has no owner to compare here, so such a file still counts.
func othersUnopenable(string) bool { return false }
