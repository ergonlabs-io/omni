package sandbox

import "fmt"

// backendFor is a variable so a test can have a backend that doesn't work.
var backendFor = newBackend

func newBackend(goos string) (backend, error) {
	switch goos {
	case "darwin":
		return seatbelt{}, nil
	case "linux":
		return newBubblewrap()
	}
	return nil, fmt.Errorf("%w: omni has no sandbox for %s", ErrUnavailable, goos)
}
