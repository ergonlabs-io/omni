package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/keychain"
)

const (
	// chunkSize is how much goes in one keychain item. macOS's tool takes a command
	// on stdin, the only way to keep a value out of the process list, and stops
	// reading a line at 4 KiB, which is two thousand bytes in hex. A token can be
	// longer than that, so values are split.
	chunkSize = 1500
	// headItem says where the current value is.
	headItem = "head"
)

// service names omni's MCP items in the keychain.
var service = keychain.Service{Name: "omni-mcp-auth", Label: "omni MCP sign-ins"}

var (
	// ErrNoItem is a keychain with nothing under that name.
	ErrNoItem = keychain.ErrNoItem
	// ErrNoKeychain means this machine has no keychain omni can use. Tokens go
	// nowhere else: a file of plain tokens is what this is here to avoid.
	ErrNoKeychain = keychain.ErrNoKeychain
)

// Keychain stores short named values, somewhere other programs can't simply read.
type Keychain = keychain.Keychain

// OSKeychain is this machine's keychain. A test binary gets none, whatever it's
// asked for, so that no test can touch someone's real keychain.
func OSKeychain() Keychain { return keychain.OS(service) }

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
