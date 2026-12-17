//go:build omni_contract

package api

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/appsig"
)

// This file is only in a daemon built with the omni_contract tag, for the desktop
// app's live drives against a real daemon; no release is built with it. A drive runs
// an unsigned Electron, which the real check (onepress_app.go) refuses, so here the
// app is any process whose executable is inside the folder OMNI_CONTRACT_SIGNED_APP
// names. Everything else about a press (the challenge, the token, the window's
// connection, which requests) is checked as in a release.
func signedAppFor(string) func(appsig.Token) error {
	dir := os.Getenv("OMNI_CONTRACT_SIGNED_APP")
	if dir == "" {
		return errNoSignedApp("OMNI_CONTRACT_SIGNED_APP isn't set")
	}
	return func(tok appsig.Token) error {
		exe, err := appsig.ExecutableOf(tok)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(exe, filepath.Clean(dir)+"/") {
			return errNoSignedApp(exe + " isn't in OMNI_CONTRACT_SIGNED_APP")(tok)
		}
		return nil
	}
}
