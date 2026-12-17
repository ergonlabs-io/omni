//go:build !darwin

package appsig

import (
	"errors"
	"net"
)

// PeerToken has no audit token to read here.
func PeerToken(net.Conn) (Token, error) { return Token{}, errors.New("no audit tokens on this system") }

// Self has no Developer ID to be signed with here.
func Self() (team, bundle string) { return "", "" }

// Check trusts no app here: there is no signed omni app off macOS.
func Check(Token, Want) error { return notTheApp("there is no signed app on this system") }

// ExecutableOf can't be read here.
func ExecutableOf(Token) (string, error) { return "", errors.New("no audit tokens on this system") }
