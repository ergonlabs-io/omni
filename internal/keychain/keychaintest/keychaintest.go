// Package keychaintest is a keychain in memory, for tests. Nothing here reaches a
// real Keychain or Secret Service.
package keychaintest

import (
	"errors"
	"maps"
	"sync"

	"github.com/ergonlabs-io/omni/internal/keychain"
)

// Fake is a keychain in memory. Fail, if set, makes every call fail with it.
type Fake struct {
	mu    sync.Mutex
	items map[string]string
	Fail  error
	Calls int
}

// New is an empty Fake.
func New() *Fake { return &Fake{items: map[string]string{}} }

func (k *Fake) Get(name string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.Calls++
	if k.Fail != nil {
		return "", k.Fail
	}
	v, ok := k.items[name]
	if !ok {
		return "", keychain.ErrNoItem
	}
	return v, nil
}

func (k *Fake) Put(name, value string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.Calls++
	if k.Fail != nil {
		return k.Fail
	}
	if name == "" {
		return errors.New("no name")
	}
	k.items[name] = value
	return nil
}

func (k *Fake) Delete(name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.Calls++
	if k.Fail != nil {
		return k.Fail
	}
	if _, ok := k.items[name]; !ok {
		return keychain.ErrNoItem
	}
	delete(k.items, name)
	return nil
}

// Items is what it holds now.
func (k *Fake) Items() map[string]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return maps.Clone(k.items)
}
