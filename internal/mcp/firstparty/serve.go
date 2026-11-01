package firstparty

import (
	"bufio"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	secretSize     = 64
	maxHeaderBytes = 16 << 10
	headerTimeout  = 10 * time.Second
)

// Serve is a launch from a server's side, for a server in Go. It serves handler on the
// socket it was given until omni closes its pipe, and returns nil then.
func Serve(handler http.Handler) error {
	pipe := bufio.NewReader(os.NewFile(secretFD, "secret"))
	line, err := pipe.ReadString('\n')
	if err != nil {
		return fmt.Errorf("firstparty: read secret: %w", err)
	}
	secret := strings.TrimSuffix(line, "\n")
	if len(secret) != secretSize {
		return errors.New("firstparty: that isn't a secret")
	}
	ln, err := net.FileListener(os.NewFile(listenFD, "listener"))
	if err != nil {
		return fmt.Errorf("firstparty: listener: %w", err)
	}
	server := &http.Server{Handler: Guard(secret, handler), ReadHeaderTimeout: headerTimeout, MaxHeaderBytes: maxHeaderBytes}
	go func() {
		// Nothing more is coming down it, so this is waiting for it to close.
		_, _ = io.Copy(io.Discard, pipe)
		server.Close()
	}()
	if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Guard refuses everything without this launch's secret, before any of it is read.
// Hashing first makes the comparison about hashes, so how long it takes says nothing
// about the secret, and a header of any length is fine to compare.
func Guard(secret string, next http.Handler) http.Handler {
	want := sha256.Sum256([]byte("Bearer " + secret))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		ok := len(secret) == secretSize && len(values) == 1 && r.Host == Host && r.Header.Get("Origin") == ""
		if ok {
			got := sha256.Sum256([]byte(values[0]))
			ok = subtle.ConstantTimeCompare(got[:], want[:]) == 1
		}
		if !ok {
			http.Error(w, "this server is omni's", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
