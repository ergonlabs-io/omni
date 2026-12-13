// Package ownports notes the loopback TCP ports omni's own processes listen on:
// the model proxy, the taint gate, the egress proxies, a sign-in's callback and the
// like. A command a person let out to the whole network is still kept from these,
// and the sandbox reads them here as it builds that command's profile.
//
// The notes are files under omni's home, which the sandbox's floor hides from every
// command, so none can take a port off the list. A note names the process that
// holds the port, and the machine, boot and (on Linux) pid namespace it runs in. A
// note from this boot and namespace whose process is gone is passed over and
// cleared, and so is one from an earlier boot of this machine, whose process can't
// be running. No clock decides it. A note from anywhere else, such as another
// machine or container sharing the home, or one where an id couldn't be read,
// counts until the process that made it removes it.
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
		port, pid, at, ok := parse(e.Name())
		if !ok {
			continue
		}
		if stale(at, self, pid) {
			_ = os.Remove(filepath.Join(Dir(home), e.Name()))
			continue
		}
		out = append(out, port)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// place is where a note was made: hashes of the machine, its boot and the pid
// namespace, each "-" if it couldn't be read.
type place struct{ machine, boot, ns string }

func (p place) String() string { return p.machine + "." + p.boot + "." + p.ns }

func parse(name string) (port, pid int, at place, ok bool) {
	parts := strings.Split(name, ".")
	if len(parts) != 5 || slices.Contains(parts[2:], "") {
		return 0, 0, place{}, false
	}
	port, err1 := strconv.Atoi(parts[0])
	pid, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || port <= 0 || port > 65535 || pid <= 0 {
		return 0, 0, place{}, false
	}
	return port, pid, place{parts[2], parts[3], parts[4]}, true
}

// stale reports whether a note made at at, by pid, is one whose process is gone,
// as seen from self. A boot's id is new and random each boot, so a note from this
// boot and pid namespace goes if pid has no process; a namespace that couldn't be
// read is no namespace to look in. One from an earlier boot goes
// whatever its pid, but only if both know the machine is this one: without that,
// two machines sharing the home would take each other's notes for their own.
func stale(at, self place, pid int) bool {
	if at.boot == "-" || self.boot == "-" {
		return false
	}
	if at.boot == self.boot {
		return at.ns != "-" && at.ns == self.ns && !alive(pid)
	}
	return at.machine != "-" && at.machine == self.machine
}

// here is where this process is, by hashes short and safe in a file name.
var here = func() place {
	m, b, n := machineAndBoot()
	return place{hash(m), hash(b), hash(n)}
}

func hash(s string) string {
	if s == "" {
		return "-"
	}
	h := sha256.Sum256([]byte(s))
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
