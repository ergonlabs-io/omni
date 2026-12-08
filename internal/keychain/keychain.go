// Package keychain keeps short secrets in this machine's keychain: macOS's Keychain
// through its security tool, or the Secret Service through libsecret's secret-tool on
// Linux. MCP sign-ins and the provider keys a person adds both keep theirs here, each
// under a service of its own.
//
// A test binary never gets a real keychain, whatever it asks for, so that no test can
// touch someone's real Keychain or Secret Service.
package keychain

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	timeout = 15 * time.Second

	securityTool = "/usr/bin/security"

	// macNotFound is the security tool's exit code for an item that doesn't exist.
	macNotFound = 44
)

var (
	// ErrNoItem is a keychain with nothing under that name.
	ErrNoItem = errors.New("no such keychain item")
	// ErrNoKeychain means this machine has no keychain omni can use. The one thing
	// that may then go in a file is a provider's API key: see File.
	ErrNoKeychain = errors.New("this machine has no keychain omni can use")
)

// Keychain stores short named values, somewhere other programs can't simply read.
type Keychain interface {
	Get(name string) (string, error)
	Put(name, value string) error
	Delete(name string) error
}

// Service names one owner's items in the keychain, and what a person sees them
// called. Name and Label go to the keychain tool as they are, so they're constants
// of omni's, never anything a client or a model chose.
type Service struct {
	Name  string
	Label string
}

// OS is this machine's keychain, for one service. A test binary gets none.
func OS(s Service) Keychain {
	if strings.HasSuffix(os.Args[0], ".test") {
		return None()
	}
	switch runtime.GOOS {
	case "darwin":
		return Mac(securityTool, "", s)
	case "linux":
		if path, err := exec.LookPath("secret-tool"); err == nil {
			return SecretService(path, s)
		}
	}
	return None()
}

// None is no keychain: every call fails with ErrNoKeychain.
func None() Keychain { return noKeychain{} }

type noKeychain struct{}

func (noKeychain) Get(string) (string, error) { return "", ErrNoKeychain }
func (noKeychain) Put(string, string) error   { return ErrNoKeychain }
func (noKeychain) Delete(string) error        { return ErrNoKeychain }

// run runs a keychain tool with a bounded wait, since a locked keychain can sit
// waiting for a person. What the tool prints about a failure stays out of the error:
// it can quote its input, and the input is a credential.
func run(tool string, stdin string, args ...string) (stdout []byte, code int, err error) {
	ctx, stop := context.WithTimeout(context.Background(), timeout)
	defer stop()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	// The C locale, so that noSecretService reads the words it looks for.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var out, complaint bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &complaint
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		switch {
		case ctx.Err() != nil:
			return nil, -1, errors.New("the keychain didn't answer in time. It may be locked")
		case errors.As(err, &exit) && noSecretService(complaint.String()):
			return nil, exit.ExitCode(), ErrNoKeychain
		case errors.As(err, &exit):
			return out.Bytes(), exit.ExitCode(), fmt.Errorf("the keychain tool failed with code %d", exit.ExitCode())
		}
		return nil, -1, errors.New("the keychain tool couldn't be run")
	}
	return out.Bytes(), 0, nil
}

// noSecretService says secret-tool failed because there's no Secret Service to talk
// to, as on a server, in a container or over SSH. A locked or failing one isn't that.
func noSecretService(complaint string) bool {
	return slices.ContainsFunc([]string{
		"org.freedesktop.secrets was not provided",
		"Cannot autolaunch D-Bus",
		"Cannot spawn a message bus",
		"Failed to execute child process \u201cdbus-launch\u201d",
		"Failed to execute child process \"dbus-launch\"",
		"Could not connect: No such file or directory",
		"Could not connect: Connection refused",
	}, func(words string) bool { return strings.Contains(complaint, words) })
}

// Mac is macOS's keychain through tool, which is the security tool outside tests, in
// the keychain file at path, or the default one if path is empty.
//
// A release of omni is built without cgo, so it can't reach Security.framework
// itself. Values travel by stdin, never argv. An item's access list names only the
// tool, so no other app reads it silently through the keychain API. The tool itself is
// on the list, which is the limit of this approach: a program running as the same
// user, outside the sandbox, could ask the tool for it. A session can't: the sandbox
// shuts the keychain's files at every level of access, and a test holds it to that.
func Mac(tool, path string, s Service) Keychain {
	return &macKeychain{tool: tool, path: path, service: s}
}

type macKeychain struct {
	tool    string
	path    string // a particular keychain file; empty for the default
	service Service
}

func (k *macKeychain) target() []string {
	if k.path == "" {
		return nil
	}
	return []string{k.path}
}

func (k *macKeychain) Get(name string) (string, error) {
	args := append([]string{"find-generic-password", "-s", k.service.Name, "-a", name, "-w"}, k.target()...)
	out, code, err := run(k.tool, "", args...)
	switch {
	case code == macNotFound:
		return "", ErrNoItem
	case err != nil:
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func (k *macKeychain) Put(name, value string) error {
	if strings.ContainsAny(k.path, "\"\n") {
		return errors.New("that keychain path can't be used")
	}
	// No -A, which would open an item to every app, and no -T: an item's creator is
	// the only name on its access list already, and changing the list of an existing
	// item puts a dialog on someone's screen.
	line := fmt.Sprintf("add-generic-password -U -s %s -a %s -l %q -X %s",
		k.service.Name, name, k.service.Label, hex.EncodeToString([]byte(value)))
	if k.path != "" {
		line += ` "` + k.path + `"`
	}
	_, _, err := run(k.tool, line+"\n", "-i")
	return err
}

func (k *macKeychain) Delete(name string) error {
	args := append([]string{"delete-generic-password", "-s", k.service.Name, "-a", name}, k.target()...)
	_, code, err := run(k.tool, "", args...)
	if code == macNotFound {
		return ErrNoItem
	}
	return err
}

// SecretService is libsecret's tool, on Linux. There's no access list per app: the
// Secret Service unlocks a whole collection for a user's session, so this is as much
// as the system allows. The sandbox masks the session bus, which is the way to it.
func SecretService(tool string, s Service) Keychain {
	return &secretService{tool: tool, service: s}
}

type secretService struct {
	tool    string
	service Service
}

func (k *secretService) Get(name string) (string, error) {
	out, code, err := run(k.tool, "", "lookup", "service", k.service.Name, "account", name)
	if code == 1 && len(out) == 0 && !errors.Is(err, ErrNoKeychain) {
		return "", ErrNoItem
	}
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func (k *secretService) Put(name, value string) error {
	_, _, err := run(k.tool, value, "store", "--label="+k.service.Label, "service", k.service.Name, "account", name)
	return err
}

func (k *secretService) Delete(name string) error {
	_, code, err := run(k.tool, "", "clear", "service", k.service.Name, "account", name)
	if code == 1 && !errors.Is(err, ErrNoKeychain) {
		return ErrNoItem
	}
	return err
}
