package keychain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// File keeps values in a file only its owner can read, for a Linux machine with no
// keyring. Nothing is encrypted: anything that runs as the user outside a session's
// sandbox can read it. Callers that use it tell the person so.
//
// It refuses a file that is a link, or that anyone else can read or change.
func File(path string) Keychain { return &fileKeychain{path: path} }

type fileKeychain struct {
	path string
	mu   sync.Mutex
}

// fileContents is the file's format. Version is fileVersion.
type fileContents struct {
	Version int               `json:"version"`
	Items   map[string]string `json:"items"`
}

const fileVersion = 1

func (k *fileKeychain) load() (map[string]string, error) {
	items := map[string]string{}
	info, err := os.Lstat(k.path)
	if errors.Is(err, fs.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, fmt.Errorf("omni can't read %s", k.path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s isn't an ordinary file, so omni won't use it", k.path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s can be read or changed by others, so omni won't use it: chmod 0600 %s", k.path, k.path)
	}
	data, err := os.ReadFile(k.path)
	if err != nil {
		return nil, fmt.Errorf("omni can't read %s", k.path)
	}
	// The error says nothing of what's in the file, which is secrets.
	var c fileContents
	if json.Unmarshal(data, &c) != nil {
		return nil, fmt.Errorf("%s is damaged", k.path)
	}
	if c.Version != fileVersion {
		return nil, fmt.Errorf("%s is version %d, which this omni can't read", k.path, c.Version)
	}
	if c.Items != nil {
		items = c.Items
	}
	return items, nil
}

// save writes the file whole. CreateTemp makes it 0600, so it is never wider.
func (k *fileKeychain) save(items map[string]string) error {
	failed := fmt.Errorf("omni can't write %s", k.path)
	if len(items) == 0 {
		if err := os.Remove(k.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return failed
		}
		return nil
	}
	data, err := json.Marshal(fileContents{Version: fileVersion, Items: items})
	if err != nil {
		return failed
	}
	if err := os.MkdirAll(filepath.Dir(k.path), 0o700); err != nil {
		return failed
	}
	tmp, err := os.CreateTemp(filepath.Dir(k.path), ".secrets-*")
	if err != nil {
		return failed
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err != nil || cerr != nil {
		return failed
	}
	if os.Rename(tmp.Name(), k.path) != nil {
		return failed
	}
	return nil
}

func (k *fileKeychain) Get(name string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	items, err := k.load()
	if err != nil {
		return "", err
	}
	value, ok := items[name]
	if !ok {
		return "", ErrNoItem
	}
	return value, nil
}

func (k *fileKeychain) Put(name, value string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	items, err := k.load()
	if err != nil {
		return err
	}
	items[name] = value
	return k.save(items)
}

func (k *fileKeychain) Delete(name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	items, err := k.load()
	if err != nil {
		return err
	}
	if _, ok := items[name]; !ok {
		return ErrNoItem
	}
	delete(items, name)
	return k.save(items)
}
