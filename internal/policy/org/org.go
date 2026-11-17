// Package org reads an organization's policy: what an org sets for every device it
// manages, above the owner's settings and every project's. Whatever it sets, nothing
// on the device can loosen.
//
// A policy reaches a device one of two ways, and each is trusted for its own reason:
//
//   - MDM puts policy.toml in the org directory, /etc/omni/org. Only root can write
//     there, and that is all that vouches for it: the file, the directory and every
//     directory above it have to be root's and writable by no one else.
//   - The relay delivers a signed policy, which the daemon keeps in its home. The
//     relay and the daemon's own user can both write that copy, so it counts only
//     with a good signature by a key in org.pub, in the org directory. Nothing is
//     trusted on first use: with no org directory there is no key, and a delivered
//     policy is ignored.
//
// A device is enrolled when the org directory exists. An enrolled device with no
// policy it can trust has a Status with Err set, and everything that reads one
// refuses to run under it: a policy that can't be read is never no policy.
package org

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ergonlabs-io/omni/internal/glob"
)

// SystemDir is where an organization's policy and keys live on a machine.
const SystemDir = "/etc/omni/org"

// Files in the org directory and in the daemon's home.
const (
	MDMFile    = "policy.toml"   // the policy MDM installed, in the org directory
	KeysFile   = "org.pub"       // the keys a delivered policy has to be signed by
	SignedFile = "policy.signed" // a delivered policy, in CacheDir
)

// CacheDir is where the daemon keeps the policy the relay delivered.
func CacheDir(home string) string { return filepath.Join(home, "org") }

// maxBytes bounds every file read here.
const maxBytes = 1 << 20

// How a policy reached the device.
const (
	ViaMDM   = "mdm"
	ViaRelay = "relay"
)

// Policy is an organization's policy, as checked.
type Policy struct {
	Org     string
	Version int64
	Expires time.Time // zero means none, which only an MDM policy may have
	Via     string
	Path    string

	// Rules are permission rules, which decide ahead of every other layer. They are
	// parsed by whatever applies them: see policy.ParseList.
	Rules []string
	// Set holds switches the org fixes, by config path: no layer below changes them.
	Set map[string]bool
	// Caps are upper limits, by config path. A layer below can only go lower.
	Caps map[string]float64
	// Allow are allow-lists, by config path or name: a layer below can only keep
	// what matches one of the patterns.
	Allow map[string][]string
	// Require are entries every layer below has, by config path.
	Require map[string][]string
}

// Label is how a policy is shown: its org, version and how it came.
func (p *Policy) Label() string {
	s := fmt.Sprintf("%s v%d (%s)", p.Org, p.Version, p.Via)
	if !p.Expires.IsZero() {
		s += ", expires " + p.Expires.UTC().Format(time.RFC3339)
	}
	return s
}

// Allowed says whether v is in the allow-list named key. With no list, anything is.
func (p *Policy) Allowed(key, v string) bool {
	if p == nil {
		return true
	}
	patterns, ok := p.Allow[key]
	if !ok {
		return true
	}
	return slices.ContainsFunc(patterns, func(pat string) bool { return glob.Match(pat, v) })
}

// Status is what a device's org policy is.
type Status struct {
	// Enrolled says the org directory exists.
	Enrolled bool
	// Policy is the policy in force. It is nil when not enrolled, or when Err is set.
	Policy *Policy
	// Err says why an enrolled device has no policy it can trust. Fail closed on it.
	Err error
}

// Source says where to look.
type Source struct {
	// Dir is the org directory. Empty means no organization.
	Dir string
	// Cache is the daemon's directory for a delivered policy. Empty means none.
	Cache string
	// Now is the clock a policy's expiry is read against. Nil is time.Now.
	Now func() time.Time

	// owners are the users the org directory's files and folders may belong to,
	// and stop the folder the ownership walk stops at. Only tests set these: on a
	// device it is root, all the way to /.
	owners []int
	stop   string
}

// System is a device's own source, for a daemon whose home is home.
func System(home string) Source {
	s := Source{Dir: SystemDir}
	if home != "" {
		s.Cache = CacheDir(home)
	}
	return s
}

func (s Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Load reads and checks the org policy. It never returns a policy it couldn't
// verify all of.
func Load(s Source) Status {
	if s.Dir == "" {
		return Status{}
	}
	if _, err := os.Lstat(s.Dir); errors.Is(err, os.ErrNotExist) {
		return Status{}
	}
	st := Status{Enrolled: true}
	p, err := s.load()
	if err != nil {
		st.Err = fmt.Errorf("organization policy: %w", err)
		return st
	}
	st.Policy = p
	return st
}

func (s Source) load() (*Policy, error) {
	dir, err := s.trustedDir()
	if err != nil {
		return nil, err
	}
	mdm, err := s.loadMDM(dir)
	if err != nil {
		return nil, err
	}
	relayed, err := s.loadRelayed(dir)
	if err != nil {
		return nil, err
	}
	switch {
	case mdm == nil && relayed == nil:
		return nil, errors.New("this device is enrolled but has no organization policy yet")
	case mdm == nil:
		return relayed, nil
	case relayed == nil:
		return mdm, nil
	case mdm.Org != relayed.Org:
		return nil, fmt.Errorf("the installed policy is %q's and the delivered one %q's", mdm.Org, relayed.Org)
	case relayed.Version > mdm.Version:
		return relayed, nil
	}
	return mdm, nil
}

func (s Source) loadMDM(dir string) (*Policy, error) {
	path := filepath.Join(dir, MDMFile)
	data, err := s.readTrusted(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := parse(data, path)
	if err != nil {
		return nil, err
	}
	p.Via = ViaMDM
	return p, s.fresh(p)
}

func (s Source) loadRelayed(dir string) (*Policy, error) {
	if s.Cache == "" {
		return nil, nil
	}
	path := filepath.Join(s.Cache, SignedFile)
	data, err := readFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.verify(dir, data, path)
}

// verify checks a delivered policy against the org's keys and the clock.
func (s Source) verify(dir string, data []byte, path string) (*Policy, error) {
	p, err := s.verifySigned(dir, data, path)
	if err != nil {
		return nil, err
	}
	return p, s.fresh(p)
}

// verifySigned checks a delivered policy against the org's keys alone.
func (s Source) verifySigned(dir string, data []byte, path string) (*Policy, error) {
	keys, err := s.keys(dir)
	if err != nil {
		return nil, err
	}
	body, err := Open(keys, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	p, err := parse(body, path)
	if err != nil {
		return nil, err
	}
	p.Via = ViaRelay
	if p.Expires.IsZero() {
		return nil, fmt.Errorf("%s: a delivered policy has to say when it expires", path)
	}
	return p, nil
}

// fresh refuses a policy past its expiry: an org that stops sending one means it.
func (s Source) fresh(p *Policy) error {
	if !p.Expires.IsZero() && !s.now().Before(p.Expires) {
		return fmt.Errorf("%s: %s v%d expired at %s", p.Path, p.Org, p.Version, p.Expires.UTC().Format(time.RFC3339))
	}
	return nil
}

// keys reads org.pub. With none, nothing delivered can be trusted.
func (s Source) keys(dir string) ([]ed25519.PublicKey, error) {
	path := filepath.Join(dir, KeysFile)
	data, err := s.readTrusted(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("a delivered policy is here, and %s has no key to check it with", path)
	}
	if err != nil {
		return nil, err
	}
	return ParseKeys(data, path)
}

// ParseKeys reads a keys file: one "ed25519 <base64>" a line, # for a comment.
func ParseKeys(data []byte, path string) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		raw, err := base64.StdEncoding.DecodeString(f[len(f)-1])
		if len(f) != 2 || f[0] != "ed25519" || err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%s:%d: want ed25519 <base64 public key>", path, n)
		}
		keys = append(keys, ed25519.PublicKey(raw))
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%s has no keys", path)
	}
	return keys, nil
}

// FormatKey is a key as a keys file has it.
func FormatKey(k ed25519.PublicKey) string {
	return "ed25519 " + base64.StdEncoding.EncodeToString(k)
}

// signedHeader starts a signed policy, and signingContext is what the signature is
// over ahead of the body, so no other thing an org key signs can pass for a policy.
const (
	signedHeader   = "omni-org-policy-1 "
	signingContext = "omni org policy v1\x00"
)

// Sign makes a signed policy from a body: a header line with the signature, then the
// body as it is.
func Sign(key ed25519.PrivateKey, body []byte) []byte {
	sig := ed25519.Sign(key, append([]byte(signingContext), body...))
	out := []byte(signedHeader + base64.StdEncoding.EncodeToString(sig) + "\n")
	return append(out, body...)
}

// Open checks a signed policy against keys and returns its body.
func Open(keys []ed25519.PublicKey, signed []byte) ([]byte, error) {
	head, body, ok := bytes.Cut(signed, []byte("\n"))
	enc, hasHeader := bytes.CutPrefix(head, []byte(signedHeader))
	if !ok || !hasHeader {
		return nil, errors.New("not a signed organization policy")
	}
	sig, err := base64.StdEncoding.DecodeString(string(enc))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("the signature can't be read")
	}
	msg := append([]byte(signingContext), body...)
	for _, k := range keys {
		if ed25519.Verify(k, msg, sig) {
			return body, nil
		}
	}
	return nil, errors.New("the signature is not by a key in the organization's key file")
}

// Install takes a policy the relay delivered: it keeps it only if it verifies and
// isn't older than the one kept already, which a relay replaying an old one would
// make it. It returns the policy that is now in force.
func Install(s Source, signed []byte) (*Policy, error) {
	if s.Dir == "" || s.Cache == "" {
		return nil, errors.New("organization policy: this device isn't enrolled")
	}
	if _, err := os.Lstat(s.Dir); err != nil {
		return nil, errors.New("organization policy: this device isn't enrolled")
	}
	dir, err := s.trustedDir()
	if err != nil {
		return nil, fmt.Errorf("organization policy: %w", err)
	}
	path := filepath.Join(s.Cache, SignedFile)
	p, err := s.verify(dir, signed, "the delivered policy")
	if err != nil {
		return nil, fmt.Errorf("organization policy: %w", err)
	}
	// The one kept already counts though it has expired: a newer one replaces it,
	// and an older one, which a relay could replay, never does.
	if old, err := readFile(path); err == nil {
		if have, err := s.verifySigned(dir, old, path); err == nil {
			switch {
			case bytes.Equal(old, signed):
				return have, nil
			case have.Org != p.Org:
				return nil, fmt.Errorf("organization policy: the delivered one is %q's, and this device's is %q's", p.Org, have.Org)
			case p.Version < have.Version:
				return nil, fmt.Errorf("organization policy: v%d is older than v%d, which this device has", p.Version, have.Version)
			case p.Version == have.Version && !bytes.Equal(old, signed):
				return nil, fmt.Errorf("organization policy: a different v%d is already here", p.Version)
			}
		}
	}
	if err := os.MkdirAll(s.Cache, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(s.Cache, ".policy-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(signed); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	p.Path = path
	return p, nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBytes {
		return nil, fmt.Errorf("%s is over %d bytes", path, maxBytes)
	}
	return data, nil
}

// file is a policy's text.
type file struct {
	Org     string    `toml:"org"`
	Version int64     `toml:"version"`
	Expires time.Time `toml:"expires"`
	Rules   []string  `toml:"rules"`

	Set     map[string]bool     `toml:"set"`
	Caps    map[string]float64  `toml:"caps"`
	Allow   map[string][]string `toml:"allow"`
	Require map[string][]string `toml:"require"`
}

// What a policy can name. A key omni doesn't know is an error, not one to skip: an
// org that sets something means it to hold, and a device that can't hold it mustn't
// run as though it did.
var (
	SetKeys = []string{"bridge", "sandbox.network", "redact", "native.real_credentials", "native.mcp_script"}
	CapKeys = []string{
		"budget.session_max_tokens", "budget.session_max_dollars", "budget.day_max_tokens", "budget.day_max_dollars",
		"budget.session_max_minutes", "budget.message_max_hops", "budget.wake_day_max_wakes", "budget.wake_day_max_tokens",
		"budget.channel_day_max_messages", "budget.channel_day_max_tokens", "budget.message_max_bytes",
		"native.max_depth", "native.tree_max_tokens", "native.tree_max_minutes", "native.tree_max_tasks", "native.max_steps",
	}
	// AllowKeys: models are model names, hosts are the hosts of backends' base URLs.
	AllowKeys   = []string{"models", "hosts", "sandbox.env.inherit", "sandbox.writable"}
	RequireKeys = []string{"sandbox.env.exclude", "read_only"}
)

func parse(data []byte, path string) (*Policy, error) {
	var f file
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if un := md.Undecoded(); len(un) > 0 {
		return nil, fmt.Errorf("%s: %s is not something an organization policy can set", path, un[0])
	}
	switch {
	case strings.TrimSpace(f.Org) == "":
		return nil, fmt.Errorf("%s: org is missing", path)
	case f.Version <= 0:
		return nil, fmt.Errorf("%s: version has to be a whole number above 0", path)
	}
	if err := known(path, "set", f.Set, SetKeys); err != nil {
		return nil, err
	}
	if err := known(path, "caps", f.Caps, CapKeys); err != nil {
		return nil, err
	}
	for k, v := range f.Caps {
		if v < 0 {
			return nil, fmt.Errorf("%s: caps.%s can't be below 0", path, k)
		}
	}
	if err := known(path, "allow", f.Allow, AllowKeys); err != nil {
		return nil, err
	}
	if err := known(path, "require", f.Require, RequireKeys); err != nil {
		return nil, err
	}
	// The rules are read by what applies them, which refuses to run under one it
	// can't parse: this package sits below the engine's.
	for i, r := range f.Rules {
		if strings.TrimSpace(r) == "" {
			return nil, fmt.Errorf("%s: rules[%d] is empty", path, i)
		}
	}
	return &Policy{
		Org: f.Org, Version: f.Version, Expires: f.Expires, Path: path, Rules: f.Rules,
		Set: f.Set, Caps: f.Caps, Allow: f.Allow, Require: f.Require,
	}, nil
}

func known[V any](path, table string, m map[string]V, keys []string) error {
	for k := range m {
		if !slices.Contains(keys, k) {
			return fmt.Errorf("%s: %s.%s is not something an organization policy can set", path, table, k)
		}
	}
	return nil
}
