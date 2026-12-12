//go:build !darwin && !linux

package peer

import (
	"errors"
	"net"
)

var errUnsupported = errors.New("peer: not on this platform")

// Of knows nothing here, so nothing that depends on it is ever allowed.
func Of(net.Conn) int { return 0 }

// UID knows nothing here.
func UID(net.Conn) (uint32, bool) { return 0, false }

// Session always fails here.
func Session(int) (int, error) { return 0, errUnsupported }

// Snapshot always fails here.
func Snapshot() (map[int]Process, error) { return nil, errUnsupported }

// Get always fails here.
func Get(int) (Process, error) { return Process{}, errUnsupported }

// Exec always fails here.
func Exec(int) (Image, error) { return Image{}, errUnsupported }
