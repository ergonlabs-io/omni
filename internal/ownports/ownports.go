// Package ownports notes the loopback TCP ports omni's own processes listen on:
// the model proxy, the taint gate, the egress proxies, a sign-in's callback and the
// like. A command a person let out to the whole network is still kept from these,
// and the sandbox reads them here as it builds that command's profile.
//
// The notes are files under omni's home, which the sandbox's floor hides from every
// command, so none can take a port off the list. A note names the process that
// holds the port and where that process's number means it: its machine, its boot and,
// on Linux, its pid namespace. Only a note from here can be found to be stale, and
// one whose process is gone is passed over and cleared. A note from anywhere else,
// such as another container sharing the home, always counts.
package ownports

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Dir is where the notes for omni's home are.
func Dir(home string) string { return filepath.Join(home, "run", "ports") }

// Hold notes the port of addr, a listener's host:port, as omni's own until release
// is called. A listener whose port can't be noted should not be served: a command
// with full access could reach it.
func Hold(home, addr string) (release func(), err error) {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("ownports: %w", err)
	}
	port, err := strconv.Atoi(p)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("ownports: %q has no port", addr)
	}
	if home == "" {
		return nil, errors.New("ownports: no home to note the port in")
	}
	dir := Dir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ownports: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%d.%d.%s", port, os.Getpid(), here()))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ownports: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("ownports: %w", err)
	}
	return func() { _ = os.Remove(path) }, nil
}

// Ports are the ports noted in home by processes still running, in order. Home
// with no notes yet has none. An error means the list can't be trusted to be whole.
func Ports(home string) ([]int, error) {
	entries, err := os.ReadDir(Dir(home))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ownports: %w", err)
	}
	var out []int
	self := here()
	for _, e := range entries {
		port, pid, scope, ok := parse(e.Name())
		if !ok {
			continue
		}
		if scope == self && !alive(pid) {
			_ = os.Remove(filepath.Join(Dir(home), e.Name()))
			continue
		}
		out = append(out, port)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func parse(name string) (port, pid int, scope string, ok bool) {
	parts := strings.Split(name, ".")
	if len(parts) != 3 || parts[2] == "" {
		return 0, 0, "", false
	}
	port, err1 := strconv.Atoi(parts[0])
	pid, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || port <= 0 || port > 65535 || pid <= 0 {
		return 0, 0, "", false
	}
	return port, pid, parts[2], true
}

// here names where this process's pid means what it says, short and safe in a file
// name: a hash of the machine's name and boot, and on Linux the pid namespace.
func here() string {
	h := sha256.Sum256([]byte(scope()))
	return hex.EncodeToString(h[:8])
}

// Listener is ln with its port noted as omni's own until it is closed.
func Listener(home string, ln net.Listener) (net.Listener, error) {
	release, err := Hold(home, ln.Addr().String())
	if err != nil {
		return nil, err
	}
	return &held{Listener: ln, release: release}, nil
}

type held struct {
	net.Listener
	once    sync.Once
	release func()
}

func (h *held) Close() error {
	err := h.Listener.Close()
	h.once.Do(h.release)
	return err
}
