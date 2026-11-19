package daemon

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// The writer secret is what the daemon proves itself with to a launch process's writer
// socket (api.Host.ExpectDaemon). It is under the identity directory, not the run
// directory the sockets are in. Both a native session's floor and a wrapped agent's
// sandbox (launch's runLimits) deny the whole identity directory, so a process that
// gets into the run directory through a gap there still can't read it.
const (
	writerSecretDir  = "writer"
	writerSecretFile = "secret"
	writerSecretSize = 32
)

// WriterSecret is this home's writer secret, made the first time anything asks. The
// daemon and every launch process read the same one.
func WriterSecret(home string) ([]byte, error) {
	d, err := identity.OpenPrivateDir(home, writerSecretDir)
	if err != nil {
		return nil, fmt.Errorf("writer secret: %w", err)
	}
	for range 2 {
		data, err := d.ReadFile(writerSecretFile, writerSecretSize)
		if err == nil {
			if len(data) != writerSecretSize {
				return nil, fmt.Errorf("writer secret: %s/%s is %d bytes, want %d", d.Path(), writerSecretFile, len(data), writerSecretSize)
			}
			return data, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("writer secret: %w", err)
		}
		secret := make([]byte, writerSecretSize)
		if _, err := rand.Read(secret); err != nil {
			return nil, err
		}
		// Whoever gets there first makes it, and the other reads theirs.
		switch err := d.CreateFile(writerSecretFile, secret); {
		case err == nil:
			return secret, nil
		case !errors.Is(err, fs.ErrExist):
			return nil, fmt.Errorf("writer secret: %w", err)
		}
	}
	return nil, errors.New("writer secret: made and gone again")
}
