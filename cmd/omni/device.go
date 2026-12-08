package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/identity"
)

const deviceHelp = `omni device — this device's name and key

USAGE
    omni device
    omni device <person-device>
    omni device rotate-key [--yes]

With no name, prints what this device is called. With one, sets it, like
priya-mac. It starts every session's address, so it is set once: naming it
again with a different name is refused. Until it's set, the device goes by its
host name.

rotate-key replaces this device's Ed25519 key with a new one. The old key's
public half and fingerprint are kept, with the time and a succession
statement signed by both keys, and omni whoami lists them. Peers that pinned
the old key re-pin to the new one on that statement. It also makes a new
envelope key, the key peers seal messages to. It asks first; --yes doesn't.
`

const whoamiHelp = `omni whoami — who this device is to its peers

USAGE
    omni whoami [--json]

Prints this device's name and its key's fingerprint, and makes the key if this
is the first time anything needed it. The fingerprint is "SHA256:" and the
SHA-256 of the 32-byte Ed25519 public key in base64 without padding. Each line
is a name, a colon, a space and a value:

    device: priya-mac
    fingerprint: SHA256:…
    previous: SHA256:… retired 2026-11-07T10:00:00Z

Until the device is named, device says "not named yet, going by <host>".
There is a previous line for each key the device had before, oldest first.

--json prints {"schema_version", "device", "named", "algorithm", "fingerprint",
"public_key", "previous": [{"fingerprint", "public_key", "retired_at", "replaced_by",
"succession"}]}, with public keys and succession statements in standard
base64. Rotations from before statements existed have no succession.
`

// confirmRotation asks before a rotation. Tests stand in for it.
var confirmRotation = askOnTerminal

func runDevice(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) >= 1 && args[0] == "rotate-key" {
		return runRotateKey(args[1:])
	}
	if len(args) > 1 {
		errorf("device takes at most one name\n")
		fmt.Fprint(os.Stderr, deviceHelp)
		return exitUsage
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(os.Stdout, deviceHelp)
		return exitOK
	}
	home, err := config.Home()
	if err != nil {
		return report(err)
	}
	if len(args) == 1 {
		if err := identity.SetDeviceName(home, args[0]); err != nil {
			return report(err)
		}
	}
	name, ok, err := identity.DeviceName(home)
	if err != nil {
		return report(err)
	}
	if !ok {
		name = identity.DefaultDeviceName()
	}
	fmt.Fprintln(os.Stdout, name)
	return exitOK
}

func runRotateKey(args []string) int {
	yes := false
	for _, arg := range args {
		switch arg {
		case "--yes":
			yes = true
		case "--help", "-h":
			fmt.Fprint(os.Stdout, deviceHelp)
			return exitOK
		default:
			errorf("rotate-key takes only --yes, and got %q\n", arg)
			fmt.Fprint(os.Stderr, deviceHelp)
			return exitUsage
		}
	}
	home, err := config.Home()
	if err != nil {
		return report(err)
	}
	current, err := identity.LoadDeviceKey(home)
	if errors.Is(err, identity.ErrNoKey) {
		return report(&failure{code: exitUsage, msg: "this device has no key yet, so there is nothing to rotate: omni whoami makes one"})
	}
	if err != nil {
		return report(err)
	}
	if !yes {
		fmt.Fprintf(os.Stderr, "This replaces the device key %s with a new one.\n"+
			"Peers that pinned it re-pin to the new one on a statement both keys sign.\n", current.Fingerprint())
		if !confirmRotation("Rotate the key? [y/N] ") {
			return report(&failure{code: exitUsage, msg: "the key wasn't rotated: that needs a yes from a person at a terminal, or --yes"})
		}
	}
	old, replacement, err := identity.RotateDeviceKey(home, time.Now())
	if err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stdout, "rotated: %s\nfingerprint: %s\n", old.Fingerprint(), replacement.Fingerprint())
	return exitOK
}

// whoami is what omni whoami says, and --json prints.
type whoami struct {
	SchemaVersion int                 `json:"schema_version"`
	Device        string              `json:"device"`
	Named         bool                `json:"named"`
	Algorithm     string              `json:"algorithm"`
	Fingerprint   string              `json:"fingerprint"`
	PublicKey     string              `json:"public_key"`
	Previous      []identity.Rotation `json:"previous"`
}

func runWhoami(inv *Invocation) int {
	asJSON := false
	for _, arg := range inv.SubcommandArgs {
		switch arg {
		case "--json":
			asJSON = true
		case "--help", "-h":
			fmt.Fprint(os.Stdout, whoamiHelp)
			return exitOK
		default:
			errorf("whoami takes only --json, and got %q\n", arg)
			fmt.Fprint(os.Stderr, whoamiHelp)
			return exitUsage
		}
	}
	home, err := config.Home()
	if err != nil {
		return report(err)
	}
	name, named, err := identity.DeviceName(home)
	if err != nil {
		return report(err)
	}
	if !named {
		name = identity.DefaultDeviceName()
	}
	key, err := identity.DeviceKey(home)
	if err != nil {
		return report(err)
	}
	previous, err := identity.Rotations(home)
	if err != nil {
		return report(err)
	}
	w := whoami{
		SchemaVersion: 1,
		Device:        name, Named: named, Algorithm: "ed25519",
		Fingerprint: key.Fingerprint(), PublicKey: base64.StdEncoding.EncodeToString(key.Public()),
		Previous: previous,
	}
	if w.Previous == nil {
		w.Previous = []identity.Rotation{}
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(w); err != nil {
			return report(err)
		}
		return exitOK
	}
	printWhoami(os.Stdout, w)
	return exitOK
}

func printWhoami(out io.Writer, w whoami) {
	if w.Named {
		fmt.Fprintf(out, "device: %s\n", w.Device)
	} else {
		fmt.Fprintf(out, "device: not named yet, going by %s\n", w.Device)
	}
	fmt.Fprintf(out, "fingerprint: %s\n", w.Fingerprint)
	for _, r := range w.Previous {
		fmt.Fprintf(out, "previous: %s retired %s\n", r.Fingerprint, r.RetiredAt.UTC().Format(time.RFC3339))
	}
}
