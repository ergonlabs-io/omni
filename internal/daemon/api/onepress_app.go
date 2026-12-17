//go:build !omni_contract

package api

import (
	"os"
	"sync"

	"github.com/ergonlabs-io/omni/internal/appsig"
)

// signedAppFor is how this daemon tells the signed app: appsig, against its own
// signature and bundle. Reading its own signature runs the code signing tool, so it
// happens on the first press, not as the daemon starts.
func signedAppFor(version string) func(appsig.Token) error {
	want := sync.OnceValue(func() appsig.Want {
		team, bundle := appsig.Self()
		return appWant(version, team, bundle, os.Getenv("HOME"), os.Getenv("TMPDIR"))
	})
	return func(tok appsig.Token) error { return appsig.Check(tok, want()) }
}
