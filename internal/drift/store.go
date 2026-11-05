package drift

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const formatVersion = 1

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][A-Za-z0-9][A-Za-z0-9.+-]*)?$`)

func validAgent(s string) bool   { return s == "claude" || s == "codex" }
func validVersion(s string) bool { return len(s) <= 128 && versionPattern.MatchString(s) }

type saved struct {
	Format      int         `json:"format"`
	Agent       string      `json:"agent"`
	Version     string      `json:"version"`
	Fingerprint Fingerprint `json:"fingerprint"`
}
type transition struct {
	From string `json:"from"`
	To   string `json:"to"`
}
type head struct {
	Format  int          `json:"format"`
	Version string       `json:"version"`
	Pending []transition `json:"pending,omitempty"`
}

// Store is rooted explicitly, so tests and callers never resolve a real home.
// A head file is the per-agent transaction record: last observed version and
// pending transitions. Fingerprints themselves have one file per agent/version.
type Store struct{ Home string }

func (s Store) dir() string { return filepath.Join(s.Home, "state", "drift") }
func (s Store) fingerprintPath(agent, version string) string {
	return filepath.Join(s.dir(), agent+"-"+version+".json")
}
func (s Store) headPath(agent string) string { return filepath.Join(s.dir(), agent+"-head.json") }

// Observe preserves the first fingerprint of a version. A corrupt/missing head
// or baseline gives no warning and is repaired. A known version is still compared
// on a rollback, but repeated runs of the current version never warn.
func (s Store) Observe(agent, version string, f Fingerprint) (warning string, err error) {
	if !validAgent(agent) || !validVersion(version) || !validFingerprint(f) {
		return "", nil
	}
	err = s.locked(agent, func() error {
		h, headOK := s.readHead(agent)
		current, currentOK := s.readFingerprint(agent, version)
		if headOK && h.Version == version && currentOK {
			return nil // immutable baseline and unchanged head need no disk write
		}
		_, statErr := os.Lstat(s.fingerprintPath(agent, version))
		corrupt := statErr == nil && !currentOK
		if !currentOK {
			// A repaired baseline cannot reproduce an earlier comparison. Drop
			// pending transitions involving it rather than invent a new warning.
			pending := h.Pending[:0]
			for _, t := range h.Pending {
				if t.From != version && t.To != version {
					pending = append(pending, t)
				}
			}
			h.Pending = pending
			current = f
			if err := atomicJSON(s.fingerprintPath(agent, version), saved{formatVersion, agent, version, current}); err != nil {
				return err
			}
		}
		if headOK && h.Version != version && !corrupt {
			if old, ok := s.readFingerprint(agent, h.Version); ok {
				warning = Compare(agent, h.Version, version, old, current)
				if warning != "" {
					h.Pending = append(h.Pending, transition{h.Version, version})
				}
			}
		}
		// A missing current file while the head already names this version is a
		// fresh baseline, not a comparison with an older version.
		h.Format, h.Version = formatVersion, version
		if !headOK {
			h.Pending = nil
		}
		return atomicJSON(s.headPath(agent), h)
	})
	if err != nil {
		warning = ""
	}
	return
}

// TakeWarnings consumes pending transitions under the same cross-process lock as
// Observe. Two simultaneous launches cannot both claim the same warning.
func (s Store) TakeWarnings(agent string) (warnings []string, err error) {
	if !validAgent(agent) {
		return nil, nil
	}
	// Reading an absent home must not create state during an unrecorded launch.
	if _, err := os.Stat(s.headPath(agent)); err != nil {
		return nil, nil
	}
	err = s.locked(agent, func() error {
		h, ok := s.readHead(agent)
		if !ok {
			return nil
		}
		for _, t := range h.Pending {
			a, aOK := s.readFingerprint(agent, t.From)
			b, bOK := s.readFingerprint(agent, t.To)
			if aOK && bOK {
				if w := Compare(agent, t.From, t.To, a, b); w != "" {
					warnings = append(warnings, w)
				}
			}
		}
		if len(h.Pending) == 0 {
			return nil
		}
		h.Pending = nil
		return atomicJSON(s.headPath(agent), h)
	})
	if err != nil {
		warnings = nil
	}
	return
}

func (s Store) readHead(agent string) (h head, ok bool) {
	if readJSON(s.headPath(agent), &h) != nil || h.Format != formatVersion || !validVersion(h.Version) {
		return head{}, false
	}
	for _, t := range h.Pending {
		if !validVersion(t.From) || !validVersion(t.To) {
			return head{}, false
		}
	}
	return h, true
}
func (s Store) readFingerprint(agent, version string) (Fingerprint, bool) {
	var f saved
	if readJSON(s.fingerprintPath(agent, version), &f) != nil || f.Format != formatVersion || f.Agent != agent || f.Version != version || !validFingerprint(f.Fingerprint) {
		return Fingerprint{}, false
	}
	return f.Fingerprint, true
}
func validFingerprint(f Fingerprint) bool {
	valid := func(p Part) bool {
		if len(p.Hash) != 64 || p.Tokens < 0 {
			return false
		}
		return strings.Trim(p.Hash, "0123456789abcdef") == ""
	}
	if !valid(f.System) || !valid(f.Tools) || !valid(f.Effort) || !valid(f.Cache) || f.ByTool == nil {
		return false
	}
	for name, p := range f.ByTool {
		if !safeName.MatchString(name) || !valid(p) {
			return false
		}
	}
	return true
}
func readJSON(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 4<<20))
	if err := dec.Decode(v); err != nil {
		return err
	}
	var tail any
	if err := dec.Decode(&tail); err != io.EOF {
		return fmt.Errorf("drift: trailing data")
	}
	return nil
}

// atomicJSON writes private files beside their destination, syncs, then renames.
// The head is committed last; interruption between writes leaves an unreferenced
// fingerprint that the next Observe can safely use.
func atomicJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".drift-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func (s Store) locked(agent string, fn func() error) error {
	if s.Home == "" {
		return fmt.Errorf("drift: empty home")
	}
	if err := os.MkdirAll(s.dir(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir(), agent+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err = tryLock(f); err == nil {
			break
		}
		if !lockBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer unlock(f)
	return fn()
}
