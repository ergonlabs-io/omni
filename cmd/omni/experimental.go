package main

import (
	"fmt"
	"os"
)

// Experimental commands are in the source but are not part of this release: they
// are left out of --help, may change or be removed, and run only when the person
// asks for them with experimentalEnv. They cover other devices (pairing, peers and
// the relay), recorded browser skills, evals and the routes made from them, and the
// local OCR model.
const experimentalEnv = "OMNI_EXPERIMENTAL"

var experimentalCommands = map[string]string{
	"device": "show this device's name, or set it once; rotate its key",
	"whoami": "show this device's name and its key's fingerprint",
	"peers":  "pair with other devices by a short code; revoke, renew, vouch",
	"skill":  "record a browser task, and replay it",
	"eval":   "fork a recorded session, re-run variants of it, and compare",
	"route":  "run fresh child sessions on another model, on an eval's receipt",
	"ocr":    "the OCR model that reads scanned PDF pages on this machine",
}

func experimentalOn() bool { return os.Getenv(experimentalEnv) == "1" }

func refuseExperimental(name string) int {
	errorf("%s is experimental and not part of this release", name)
	fmt.Fprintf(os.Stderr, "  to use it anyway: %s=1 omni %s\n", experimentalEnv, name)
	return exitUsage
}
