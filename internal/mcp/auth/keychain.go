package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// keychainService names omni's items in the keychain.
	keychainService = "omni-mcp-auth"
	keychainLabel   = "omni MCP sign-ins"
	keychainTimeout = 15 * time.Second

	securityTool = "/usr/bin/security"

	// chunkSize is how much goes in one keychain item. macOS's tool takes a command
	// on stdin, the only way to keep a value out of the process list, and stops
	// reading a line at 4 KiB, which is two thousand bytes in hex. A token can be
	// longer than that, so values are split.
	chunkSize = 1500
	// headItem says where the current value is.
	headItem = "head"
)

var (
	// ErrNoItem is a keychain with nothing under that name.
	ErrNoItem = errors.New("no such keychain item")
	// ErrNoKeychain means this machine has no keychain omni can use. Tokens go
	// nowhere else: a file of plain tokens is what this is here to avoid.
	ErrNoKeychain = errors.New("this machine has no keychain omni can use")
)

// Keychain stores short named values, somewhere other programs can't simply read.
type Keychain interface {
	Get(name string) (string, error)
	Put(name, value string) error
	Delete(name string) error
}

// OSKeychain is this machine's keychain. A test binary gets none, whatever it's
// asked for, so that no test can touch someone's real keychain.
func OSKeychain() Keychain {
	if strings.HasSuffix(os.Args[0], ".test") {
		return noKeychain{}
	}
	switch runtime.GOOS {
	case "darwin":
		return &macKeychain{tool: securityTool}
	case "linux":
		if path, err := exec.LookPath("secret-tool"); err == nil {
			return &secretService{tool: path}
		}
	}
	return noKeychain{}
}

type noKeychain struct{}

func (noKeychain) Get(string) (string, error) { return "", ErrNoKeychain }
func (noKeychain) Put(string, string) error   { return ErrNoKeychain }
func (noKeychain) Delete(string) error        { return ErrNoKeychain }

// run runs a keychain tool with a bounded wait, since a locked keychain can sit
// waiting for a person. What the tool prints about a failure stays out of the error:
// it can quote its input, and the input is a credential.
func run(tool string, stdin string, args ...string) (stdout []byte, code int, err error) {
	ctx, stop := context.WithTimeout(context.Background(), keychainTimeout)
	defer stop()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		switch {
		case ctx.Err() != nil:
			return nil, -1, errors.New("the keychain didn't answer in time. It may be locked")
		case errors.As(err, &exit):
			return out.Bytes(), exit.ExitCode(), fmt.Errorf("the keychain tool failed with code %d", exit.ExitCode())
		}
		return nil, -1, errors.New("the keychain tool couldn't be run")
	}
	return out.Bytes(), 0, nil
}

// macKeychain uses macOS's security tool. A release of omni is built without cgo, so
// it can't reach Security.framework itself. Values travel by stdin, never argv. An
// item's access list names only the tool, so no other app reads it silently through
// the keychain API. The tool itself is on the list, which is the limit of this
// approach: a program running as the same user, outside the sandbox, could ask the
// tool for it. A session can't: the sandbox shuts the keychain's files at every
// level of access, and a test holds it to that.
type macKeychain struct {
	tool string
	path string // a particular keychain file; empty for the default
}

// macNotFound is the tool's exit code for an item that doesn't exist.
const macNotFound = 44

func (k *macKeychain) target() []string {
	if k.path == "" {
		return nil
	}
	return []string{k.path}
}

func (k *macKeychain) Get(name string) (string, error) {
	args := append([]string{"find-generic-password", "-s", keychainService, "-a", name, "-w"}, k.target()...)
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
		keychainService, name, keychainLabel, hex.EncodeToString([]byte(value)))
	if k.path != "" {
		line += ` "` + k.path + `"`
	}
	_, _, err := run(k.tool, line+"\n", "-i")
	return err
}

func (k *macKeychain) Delete(name string) error {
	args := append([]string{"delete-generic-password", "-s", keychainService, "-a", name}, k.target()...)
	_, code, err := run(k.tool, "", args...)
	if code == macNotFound {
		return ErrNoItem
	}
	return err
}

// secretService uses libsecret's tool, on Linux. There's no access list per app: the
// Secret Service unlocks a whole collection for a user's session, so this is as much
// as the system allows.
type secretService struct{ tool string }

func (k *secretService) Get(name string) (string, error) {
	out, code, err := run(k.tool, "", "lookup", "service", keychainService, "account", name)
	if code == 1 && len(out) == 0 {
		return "", ErrNoItem
	}
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func (k *secretService) Put(name, value string) error {
	_, _, err := run(k.tool, value, "store", "--label="+keychainLabel, "service", keychainService, "account", name)
	return err
}

func (k *secretService) Delete(name string) error {
	_, code, err := run(k.tool, "", "clear", "service", keychainService, "account", name)
	if code == 1 {
		return ErrNoItem
	}
	return err
}

// binding is one server's credential. Its secrets are Secrets, kept out of the
// struct that gets serialised.
type binding struct {
	bindingMeta
	access  Secret
	refresh Secret
	client  clientInfo
}

// bindingMeta is everything about a binding that isn't a secret.
type bindingMeta struct {
	URL                string
	Kind               string
	Resource           string `json:",omitempty"`
	Issuer             string `json:",omitempty"`
	AuthorizationHost  string `json:",omitempty"`
	TokenEndpoint      string `json:",omitempty"`
	RevocationEndpoint string `json:",omitempty"`
	Reach              reach
	Scopes             []string  `json:",omitempty"`
	Pending            []string  `json:",omitempty"`
	Expiry             time.Time `json:",omitzero"`
	Hold               string    `json:",omitempty"` // why this needs a person
	StepKey            string    `json:",omitempty"`
	StepCount          int       `json:",omitempty"`
}

// contents is what's in the keychain.
type contents struct {
	Bindings map[string]*binding
	Clients  map[string]clientInfo // by issuer
	Commands map[string]*commandBinding
}

func newContents() contents {
	return contents{Bindings: map[string]*binding{}, Clients: map[string]clientInfo{}, Commands: map[string]*commandBinding{}}
}

func (c contents) clone() contents {
	out := contents{Bindings: map[string]*binding{}, Clients: maps.Clone(c.Clients), Commands: map[string]*commandBinding{}}
	for k, b := range c.Bindings {
		copied := *b
		out.Bindings[k] = &copied
	}
	for k, b := range c.Commands {
		out.Commands[k] = b.clone()
	}
	return out
}

func (c contents) empty() bool {
	return len(c.Bindings) == 0 && len(c.Clients) == 0 && len(c.Commands) == 0
}

// The serialised forms. These are the only structs with a credential in a plain
// string, and they exist only on the way to and from the keychain.
type storedClient struct {
	ID, Secret, Method, Kind string
	Port                     int
}

type storedBinding struct {
	bindingMeta
	Access, Refresh string
	Client          storedClient
}

type storedCommand struct {
	commandMeta
	Values map[string]string
}

type stored struct {
	Version  int
	Bindings map[string]storedBinding
	Clients  map[string]storedClient
	Commands map[string]storedCommand `json:",omitempty"`
}

func toStored(c clientInfo) storedClient {
	return storedClient{c.ID, c.Secret.Reveal(), c.Method, c.Kind, c.Port}
}

func fromStored(c storedClient) clientInfo {
	return clientInfo{ID: c.ID, Secret: NewSecret(c.Secret), Method: c.Method, Kind: c.Kind, Port: c.Port}
}

// vault keeps contents in a keychain as one value over several items. Two slots hold
// the value, and the head item says which is current, so a crash during a save
// leaves the old value whole, and the next save overwrites whatever was left over.
type vault struct{ k Keychain }

type head struct {
	Slot, Count int
	Sum         string
}

func slotItem(slot, i int) string { return "s" + strconv.Itoa(slot) + "-" + strconv.Itoa(i) }

func (v vault) head() (head, bool, error) {
	text, err := v.k.Get(headItem)
	if errors.Is(err, ErrNoItem) {
		return head{}, false, nil
	}
	if err != nil {
		return head{}, false, err
	}
	var h head
	if err := json.Unmarshal([]byte(text), &h); err != nil {
		return head{}, false, errors.New("the keychain's record of MCP sign-ins can't be read")
	}
	return h, true, nil
}

func (v vault) load() (contents, error) {
	out := newContents()
	if v.k == nil {
		return out, ErrNoKeychain
	}
	h, ok, err := v.head()
	if err != nil || !ok {
		return out, err
	}
	var text strings.Builder
	for i := range h.Count {
		part, err := v.k.Get(slotItem(h.Slot, i))
		if err != nil {
			return out, err
		}
		text.WriteString(part)
	}
	data, err := base64.StdEncoding.DecodeString(text.String())
	sum := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(sum[:]) != h.Sum {
		return out, errors.New("the keychain's record of MCP sign-ins is damaged")
	}
	var s stored
	if err := json.Unmarshal(data, &s); err != nil {
		return out, errors.New("the keychain's record of MCP sign-ins is damaged")
	}
	for k, b := range s.Bindings {
		out.Bindings[k] = &binding{
			bindingMeta: b.bindingMeta,
			access:      NewSecret(b.Access),
			refresh:     NewSecret(b.Refresh),
			client:      fromStored(b.Client),
		}
	}
	for k, c := range s.Clients {
		out.Clients[k] = fromStored(c)
	}
	for k, c := range s.Commands {
		b := &commandBinding{commandMeta: c.commandMeta, values: map[string]Secret{}}
		for name, value := range c.Values {
			b.values[name] = NewSecret(value)
		}
		out.Commands[k] = b
	}
	return out, nil
}

func (v vault) save(c contents) error {
	if v.k == nil {
		return ErrNoKeychain
	}
	h, ok, err := v.head()
	if err != nil {
		return err
	}
	if c.empty() {
		if err := v.k.Delete(headItem); err != nil && !errors.Is(err, ErrNoItem) {
			return err
		}
		v.wipe(0, 0)
		v.wipe(1, 0)
		return nil
	}
	s := stored{Version: 1, Bindings: map[string]storedBinding{}, Clients: map[string]storedClient{}}
	for k, b := range c.Bindings {
		s.Bindings[k] = storedBinding{b.bindingMeta, b.access.Reveal(), b.refresh.Reveal(), toStored(b.client)}
	}
	for k, info := range c.Clients {
		s.Clients[k] = toStored(info)
	}
	if len(c.Commands) > 0 {
		s.Commands = map[string]storedCommand{}
	}
	for k, b := range c.Commands {
		values := map[string]string{}
		for name, value := range b.values {
			values[name] = value.Reveal()
		}
		s.Commands[k] = storedCommand{b.commandMeta, values}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return errors.New("the sign-ins can't be written out")
	}
	text := base64.StdEncoding.EncodeToString(data)
	slot := 0
	if ok {
		slot = 1 - h.Slot
	}
	count := 0
	for ; len(text) > 0; count++ {
		part := text[:min(chunkSize, len(text))]
		text = text[len(part):]
		if err := v.k.Put(slotItem(slot, count), part); err != nil {
			return err
		}
	}
	v.wipe(slot, count)
	sum := sha256.Sum256(data)
	next, err := json.Marshal(head{Slot: slot, Count: count, Sum: hex.EncodeToString(sum[:])})
	if err != nil {
		return err
	}
	if err := v.k.Put(headItem, string(next)); err != nil {
		return err
	}
	if ok {
		v.wipe(h.Slot, 0)
	}
	return nil
}

// wipe deletes a slot's items from one onwards, until there are none left. A failure
// here leaves a stale copy for the next save to clear, and costs nothing else.
func (v vault) wipe(slot, from int) {
	for i := from; ; i++ {
		if v.k.Delete(slotItem(slot, i)) != nil {
			return
		}
	}
}
