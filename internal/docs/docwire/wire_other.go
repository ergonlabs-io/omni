//go:build !unix

package docwire

import (
	"context"
	"errors"
	"net"
	"os"
)

var (
	ErrNoSession = errors.New("no session")
	ErrGone      = errors.New("session gone")
)

// Call needs Unix sockets.
func Call(CLIRequest) (*CLIReply, error) { return nil, ErrNoSession }

// Pair needs Unix sockets.
func Pair() (*os.File, *net.UnixConn, error) { return nil, nil, errors.New("unsupported") }

// Accept needs Unix sockets.
func Accept(context.Context, *net.UnixConn, func(context.Context, *os.File)) {}
