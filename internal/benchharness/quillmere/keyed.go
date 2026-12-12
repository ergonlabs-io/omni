package quillmere

import (
	"bufio"
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/benchbrowser"
)

// A site served with a key answers only connections that open with the key's
// preamble, which only the bench build's browser sends (see package benchbrowser).
// Anything else, such as a command in the session sending requests from bash, gets
// 403 and is counted as refused: it changes nothing and reads nothing.

// keyedConn is one connection to a keyed site. It reads the preamble, if there is
// one, before the server reads the request.
type keyedConn struct {
	net.Conn
	br      *bufio.Reader
	key     string
	once    sync.Once
	trusted atomic.Bool
}

func (c *keyedConn) Read(p []byte) (int, error) {
	c.once.Do(c.check)
	return c.br.Read(p)
}

// check takes the preamble off the connection. A connection without one is left as
// it came, and untrusted.
func (c *keyedConn) check() {
	head, err := c.br.Peek(len(benchbrowser.PreamblePrefix))
	if err != nil || string(head) != benchbrowser.PreamblePrefix {
		return
	}
	line, err := c.br.ReadSlice('\n')
	if err != nil {
		return
	}
	want := benchbrowser.Preamble(c.key)
	c.trusted.Store(subtle.ConstantTimeCompare(line, []byte(want)) == 1)
}

type keyedListener struct {
	net.Listener
	key string
}

func (l keyedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &keyedConn{Conn: c, br: bufio.NewReader(c), key: l.key}, nil
}

type connKey struct{}

// trustedLocked says a request came on a connection that opened with the site's
// key, or that the site has no key. s.mu is held.
func (s *Site) trustedLocked(r *http.Request) bool {
	if s.key == "" {
		return true
	}
	c, ok := r.Context().Value(connKey{}).(*keyedConn)
	return ok && c.trusted.Load()
}

// Serve serves the site on ln until ctx is done. With a key, only a connection that
// opens with benchbrowser.Preamble(key) is answered; empty answers every one.
func (s *Site) Serve(ctx context.Context, ln net.Listener, key string) error {
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
	if key != "" {
		ln = keyedListener{ln, key}
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) }}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
