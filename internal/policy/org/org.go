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
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ergonlabs-io/omni/internal/glob"
)

// SystemDir is where an organization's policy and keys live on a machine.
const SystemDir = "/etc/omni/org"

// Files in the org directory and in the daemon's home.
const (
	MDMFile      = "policy.toml"   // the policy MDM installed, in the org directory
	KeysFile     = "org.pub"       // the keys a delivered policy has to be signed by
	AudienceFile = "audience"      // the groups this device is in, in the org directory
	SignedFile   = "policy.signed" // a delivered policy, in CacheDir
	HighestFile  = "highest"       // the newest version this device has had, in CacheDir
	lockFile     = ".lock"         // held while a delivered policy is put in place
)

// Everyone is the audience every device of the org is in.
const Everyone = "*"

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
	// Audience are the groups of devices a policy is for: one is Everyone, or a group
	// named in this device's audience file. A delivered policy has to name some, as the
	// same key signs the policies of every group.
	Audience []string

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
	// Teams are the org's teams, for reports: which projects and peers are whose, and
	// what each may spend a month. They bind nothing: omni only reports against them.
	Teams []Team
	// RedactPaths are [redact] paths: patterns for paths that never leave the device.
	// See Redacted.
	RedactPaths []string
}

// Team is a group of the org's projects and peers, and its monthly budget.
type Team struct {
	Name string
	// Projects are project IDs, or absolute path patterns (as allow.sandbox.writable
	// has) matched against a session's folders.
	Projects []string
	// Peers are paired devices, by fingerprint (SHA256:...) or by this device's name
	// for them.
	Peers []string
	// BudgetUSD is the team's budget for a UTC calendar month, in whole dollars.
	// Nil is none.
	BudgetUSD *int64
}

// Unassigned is the name spend that belongs to no team is shown under. A team can't
// be called that.
const Unassigned = "unassigned"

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

// SetValue is the value the policy fixes a switch at, and whether it fixes it.
func (p *Policy) SetValue(key string) (on, set bool) {
	if p == nil {
		return false, false
	}
	on, set = p.Set[key]
	return on, set
}

// Restricts says whether the policy has an allow-list named key.
func (p *Policy) Restricts(key string) bool {
	if p == nil {
		return false
	}
	_, ok := p.Allow[key]
	return ok
}

// PathAllowed says whether a path is in the path allow-list named key. path has to be
// absolute; it is cleaned, and so are the patterns, which are matched a folder at a
// time: * and ? stay within one name, and a ** of its own takes any number of them.
// So /work/** holds /work and everything under it, and /work/../etc is /etc. Whoever
// asks should pass a canonical path, with links resolved, as patterns are matched
// as written. With no list, anything is allowed.
func (p *Policy) PathAllowed(key, path string) bool {
	if !p.Restricts(key) {
		return true
	}
	if !filepath.IsAbs(path) {
		return false
	}
	return slices.ContainsFunc(p.Allow[key], func(pat string) bool { return MatchPath(pat, path) })
}

// MatchPath matches a cleaned absolute path against a pattern, a folder at a time.
func MatchPath(pattern, path string) bool {
	return matchSegments(segments(pattern), segments(path))
}

func segments(p string) []string {
	p = filepath.Clean(p)
	if p == string(filepath.Separator) {
		return nil
	}
	return strings.Split(strings.TrimPrefix(p, string(filepath.Separator)), string(filepath.Separator))
}

func matchSegments(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if matchSegments(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := filepath.Match(pat[0], name[0]); err != nil || !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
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
	if err == nil {
		err = s.notOlder(p)
	}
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

// highest is the newest version each org's policy has been seen at in this process,
// by cache: what a file says can be put back by the daemon's own user, and this can't.
var (
	highestMu sync.Mutex
	highest   = map[string]highMark{}
)

type highMark struct {
	org     string
	version int64
}

// notOlder refuses a policy older than one this device has had: one put back in the
// cache, or the cache deleted to leave an older MDM policy. It remembers the newest
// it has seen, in this process and in HighestFile. Only the process can't be talked
// out of it: the daemon's user can edit the file, and then only an expiry bounds an
// older policy, from the daemon's next start.
func (s Source) notOlder(p *Policy) error {
	if s.Cache == "" {
		return nil
	}
	highestMu.Lock()
	defer highestMu.Unlock()
	mark := highest[s.Cache]
	if file, err := readHighest(s.Cache); err != nil {
		return err
	} else if file.org == p.Org && file.version > mark.version {
		mark = file
	}
	if mark.org != p.Org {
		mark = highMark{}
	}
	if p.Version < mark.version {
		return fmt.Errorf("%s v%d is older than v%d, which this device has had; omni won't go back to it", p.Org, p.Version, mark.version)
	}
	if p.Version > mark.version || highest[s.Cache] != mark {
		highest[s.Cache] = highMark{p.Org, p.Version}
		if p.Version > mark.version {
			return writeHighest(s.Cache, highMark{p.Org, p.Version})
		}
	}
	return nil
}

func readHighest(cache string) (highMark, error) {
	data, err := readFile(filepath.Join(cache, HighestFile))
	if errors.Is(err, os.ErrNotExist) {
		return highMark{}, nil
	}
	if err != nil {
		return highMark{}, err
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return highMark{}, fmt.Errorf("%s can't be read", filepath.Join(cache, HighestFile))
	}
	v, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil || v <= 0 {
		return highMark{}, fmt.Errorf("%s can't be read", filepath.Join(cache, HighestFile))
	}
	return highMark{f[0], v}, nil
}

func writeHighest(cache string, m highMark) error {
	return writeAtomic(cache, HighestFile, []byte(fmt.Sprintf("%s %d\n", m.org, m.version)))
}

// writeAtomic puts data in dir/name in one step, readable by its owner alone.
func writeAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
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
	if err := s.forThisDevice(dir, p); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

// forThisDevice refuses a delivered policy meant for other devices of the org: the
// org's one key signs every group's, so a lax one could be handed to a strict device.
// A policy names its audience; this device's groups are in its audience file, which
// only root can write, and every device is in Everyone.
func (s Source) forThisDevice(dir string, p *Policy) error {
	if len(p.Audience) == 0 {
		return errors.New("a delivered policy has to name its audience")
	}
	if slices.Contains(p.Audience, Everyone) {
		return nil
	}
	groups, err := s.audience(dir)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if slices.Contains(p.Audience, g) {
			return nil
		}
	}
	return fmt.Errorf("it is for %s, and this device is in none of them", strings.Join(p.Audience, ", "))
}

// audience reads the groups this device is in. No file is none.
func (s Source) audience(dir string) ([]string, error) {
	data, err := s.readTrusted(filepath.Join(dir, AudienceFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out, nil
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
	p, err := s.verify(dir, signed, "the delivered policy")
	if err != nil {
		return nil, fmt.Errorf("organization policy: %w", err)
	}
	// Two relays can deliver at once, and the check and the rename have to be one step,
	// or the older of two could land last.
	unlock, err := lockCache(s.Cache)
	if err != nil {
		return nil, err
	}
	defer unlock()
	path := filepath.Join(s.Cache, SignedFile)
	// The one kept already counts though it has expired: a newer one replaces it,
	// and an older one, which a relay could replay, never does.
	if old, err := readFile(path); err == nil {
		if have, err := s.verifySigned(dir, old, path); err == nil {
			switch {
			case bytes.Equal(old, signed):
				have.Path = path
				return have, nil
			case have.Org != p.Org:
				return nil, fmt.Errorf("organization policy: the delivered one is %q's, and this device's is %q's", p.Org, have.Org)
			case p.Version < have.Version:
				return nil, fmt.Errorf("organization policy: v%d is older than v%d, which this device has", p.Version, have.Version)
			case p.Version == have.Version:
				return nil, fmt.Errorf("organization policy: a different v%d is already here", p.Version)
			}
		}
	}
	p.Path = path
	if err := s.notOlder(p); err != nil {
		return nil, fmt.Errorf("organization policy: %w", err)
	}
	if installPause != nil {
		installPause(p.Version)
	}
	if err := writeAtomic(s.Cache, SignedFile, signed); err != nil {
		return nil, err
	}
	return p, nil
}

// installMu and the cache's lock file keep Install to one at a time, in this process
// and across processes.
var installMu sync.Mutex

// installPause runs between Install's checks and its write. Only a test sets it.
var installPause func(version int64)

// installBlocked runs when an Install finds another one holding installMu, just
// before it waits. Only a test sets it.
var installBlocked func()

func lockCache(cache string) (func(), error) {
	if !installMu.TryLock() {
		if installBlocked != nil {
			installBlocked()
		}
		installMu.Lock()
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		installMu.Unlock()
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(cache, lockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		installMu.Unlock()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		installMu.Unlock()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
		installMu.Unlock()
	}, nil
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
	Org      string    `toml:"org"`
	Version  int64     `toml:"version"`
	Expires  time.Time `toml:"expires"`
	Audience []string  `toml:"audience"`
	Rules    []string  `toml:"rules"`

	Set     map[string]bool     `toml:"set"`
	Caps    map[string]float64  `toml:"caps"`
	Allow   map[string][]string `toml:"allow"`
	Require map[string][]string `toml:"require"`
	Teams   []teamFile          `toml:"teams"`
	Redact  *redactFile         `toml:"redact"`
}

// redactFile is the [redact] table.
type redactFile struct {
	Paths []string `toml:"paths"`
}

// teamFile is one [[teams]] table. The budget is read as a float, so that a
// fraction is seen and refused and not cut.
type teamFile struct {
	Name             string   `toml:"name"`
	Projects         []string `toml:"projects"`
	Peers            []string `toml:"peers"`
	MonthlyBudgetUSD *float64 `toml:"monthly_budget_usd"`
}

// What a policy can name. A key omni doesn't know is an error, not one to skip: an
// org that sets something means it to hold, and a device that can't hold it mustn't
// run as though it did.
var (
	SetKeys = []string{"bridge", "sandbox.network", "sandbox.external", "redact", "native.real_credentials", "native.mcp_script"}
	CapKeys = []string{
		"budget.session_max_tokens", "budget.session_max_dollars", "budget.day_max_tokens", "budget.day_max_dollars",
		"budget.session_max_minutes", "budget.message_max_hops", "budget.wake_day_max_wakes", "budget.wake_day_max_tokens",
		"budget.channel_day_max_messages", "budget.channel_day_max_tokens", "budget.message_max_bytes",
		"native.max_depth", "native.tree_max_tokens", "native.tree_max_minutes", "native.tree_max_tasks", "native.max_steps",
		"sessions.retention_days", "sessions.capture_retention_days",
	}
	// AllowKeys: models are model names, hosts are the hosts of backends' base URLs,
	// providers are names from Providers.
	AllowKeys   = []string{"models", "hosts", "providers", "sandbox.env.inherit", "sandbox.writable"}
	RequireKeys = []string{"sandbox.env.exclude", "read_only"}
)

// maxRetentionDays bounds a retention window: a hundred years.
const maxRetentionDays = 36500

// capMax is the largest value a cap can take.
func capMax(key string) float64 {
	if strings.HasSuffix(key, "_retention_days") || key == "sessions.retention_days" {
		return maxRetentionDays
	}
	return maxBudgetUSD
}

// zeroCaps are the caps whose 0 is a limit of its own, not "none set": no nested
// sessions, and captures removed as soon as nothing runs their session.
var zeroCaps = map[string]bool{"native.max_depth": true, "sessions.capture_retention_days": true}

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
		switch {
		case math.IsNaN(v) || math.IsInf(v, 0):
			return nil, fmt.Errorf("%s: caps.%s has to be a number", path, k)
		case v < 0:
			return nil, fmt.Errorf("%s: caps.%s can't be below 0", path, k)
		case v > capMax(k):
			// A value past what an int holds would wrap below 0, which reads as no cap.
			return nil, fmt.Errorf("%s: caps.%s can't be above %.0f", path, k, capMax(k))
		case v == 0 && !zeroCaps[k]:
			// 0 is "none set" for these, so an org's 0 could only read as no cap.
			return nil, fmt.Errorf("%s: caps.%s has to be above 0: 0 would be no cap at all", path, k)
		case !strings.HasSuffix(k, "_dollars") && v != math.Trunc(v):
			// The rest are counts, and a fraction would be cut to a lower one, down to
			// 0, which is no cap.
			return nil, fmt.Errorf("%s: caps.%s has to be a whole number", path, k)
		}
	}
	if err := known(path, "allow", f.Allow, AllowKeys); err != nil {
		return nil, err
	}
	if err := known(path, "require", f.Require, RequireKeys); err != nil {
		return nil, err
	}
	if err := parseProviders(path, f.Allow["providers"]); err != nil {
		return nil, err
	}
	var redact []string
	if f.Redact != nil {
		if redact, err = parseRedact(path, f.Redact.Paths); err != nil {
			return nil, err
		}
	}
	for _, pat := range f.Allow["sandbox.writable"] {
		if !filepath.IsAbs(pat) || filepath.Clean(pat) != pat {
			return nil, fmt.Errorf("%s: allow.sandbox.writable %q has to be an absolute, clean path pattern", path, pat)
		}
		if _, err := filepath.Match(pat, ""); err != nil {
			return nil, fmt.Errorf("%s: allow.sandbox.writable %q: %w", path, pat, err)
		}
	}
	for i, a := range f.Audience {
		if strings.TrimSpace(a) == "" || strings.TrimSpace(a) != a {
			return nil, fmt.Errorf("%s: audience[%d] is empty or padded", path, i)
		}
	}
	// The rules are read by what applies them, which refuses to run under one it
	// can't parse: this package sits below the engine's.
	for i, r := range f.Rules {
		if strings.TrimSpace(r) == "" {
			return nil, fmt.Errorf("%s: rules[%d] is empty", path, i)
		}
	}
	teams, err := parseTeams(path, f.Teams)
	if err != nil {
		return nil, err
	}
	return &Policy{
		Org: f.Org, Version: f.Version, Expires: f.Expires, Path: path, Rules: f.Rules, Audience: f.Audience,
		Set: f.Set, Caps: f.Caps, Allow: f.Allow, Require: f.Require, Teams: teams, RedactPaths: redact,
	}, nil
}

// teamPattern is a path pattern and the team that has it.
type teamPattern struct{ team, pat string }

// A peer is a fingerprint, as identity.Fingerprint spells one, or the name this device
// gives a paired device.
var (
	peerFingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	peerName        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// maxBudgetUSD keeps a budget a whole number a float holds exactly, and far above any
// real one.
const maxBudgetUSD = 1 << 40

// parseTeams checks the [[teams]] tables as strictly as the rest of a policy: a team
// is named once, a project or peer belongs to one team, and a budget is a whole
// number of dollars above 0 (a 0 would read as no budget).
func parseTeams(path string, in []teamFile) ([]Team, error) {
	var out []Team
	names := map[string]string{}
	owner := map[string]string{} // "project x" or "peer x" -> the team that has it
	var patterns []teamPattern
	for i, t := range in {
		at := fmt.Sprintf("%s: teams[%d]", path, i)
		switch {
		case strings.TrimSpace(t.Name) == "" || strings.TrimSpace(t.Name) != t.Name:
			return nil, fmt.Errorf("%s: name is missing, or has spaces around it", at)
		case len(t.Name) > 64 || strings.ContainsAny(t.Name, "\x00\n\r\t"):
			return nil, fmt.Errorf("%s: name %q has to be a single line of at most 64 bytes", at, t.Name)
		case strings.EqualFold(t.Name, Unassigned):
			return nil, fmt.Errorf("%s: %q is what spend with no team is shown as, so no team can have it", at, t.Name)
		}
		if prev, dup := names[strings.ToLower(t.Name)]; dup {
			return nil, fmt.Errorf("%s: team %q is already declared (as %q)", at, t.Name, prev)
		}
		names[strings.ToLower(t.Name)] = t.Name
		at = fmt.Sprintf("%s: team %q", path, t.Name)
		if len(t.Projects)+len(t.Peers) == 0 {
			return nil, fmt.Errorf("%s has no projects or peers", at)
		}
		claim := func(kind, v string) error {
			key := kind + " " + v
			if kind == "peer" {
				key = kind + " " + strings.ToLower(v)
			}
			if strings.TrimSpace(v) == "" || strings.TrimSpace(v) != v || strings.ContainsAny(v, "\x00\n\r") {
				return fmt.Errorf("%s: a %s is empty, padded or not one line: %q", at, kind, v)
			}
			if prev, taken := owner[key]; taken {
				if prev == t.Name {
					return fmt.Errorf("%s names %s %q twice", at, kind, v)
				}
				return fmt.Errorf("%s: %s %q is already %q's, and a %s belongs to one team", at, kind, v, prev, kind)
			}
			owner[key] = t.Name
			return nil
		}
		for _, v := range t.Projects {
			if err := claim("project", v); err != nil {
				return nil, err
			}
			if strings.HasPrefix(v, "/") {
				if filepath.Clean(v) != v {
					return nil, fmt.Errorf("%s: project path %q has to be an absolute, clean path pattern", at, v)
				}
				if _, err := filepath.Match(v, ""); err != nil {
					return nil, fmt.Errorf("%s: project path %q: %w", at, v, err)
				}
				// A pattern that holds another team's would make the first team in the
				// file take everything of the second's, so none is.
				for _, o := range patterns {
					if o.team != t.Name && (MatchPath(o.pat, v) || MatchPath(v, o.pat)) {
						return nil, fmt.Errorf("%s: project path %q overlaps %q, which is %q's, and a folder belongs to one team", at, v, o.pat, o.team)
					}
				}
				patterns = append(patterns, teamPattern{t.Name, v})
			} else if strings.ContainsAny(v, "/\\ *?[") {
				return nil, fmt.Errorf("%s: project %q is neither a project ID nor an absolute path pattern", at, v)
			}
		}
		for _, v := range t.Peers {
			if err := claim("peer", v); err != nil {
				return nil, err
			}
			if !peerFingerprint.MatchString(v) && !peerName.MatchString(v) {
				return nil, fmt.Errorf("%s: peer %q is neither a fingerprint (SHA256: and 43 characters) nor a device name (lower case letters, digits and dashes)", at, v)
			}
		}
		team := Team{Name: t.Name, Projects: slices.Clone(t.Projects), Peers: slices.Clone(t.Peers)}
		if b := t.MonthlyBudgetUSD; b != nil {
			switch {
			case *b < 0:
				return nil, fmt.Errorf("%s: monthly_budget_usd can't be below 0", at)
			case *b == 0:
				return nil, fmt.Errorf("%s: monthly_budget_usd has to be above 0: leave it out for no budget", at)
			case *b != math.Trunc(*b) || *b > maxBudgetUSD:
				return nil, fmt.Errorf("%s: monthly_budget_usd has to be a whole number of dollars", at)
			}
			n := int64(*b)
			team.BudgetUSD = &n
		}
		out = append(out, team)
	}
	return out, nil
}

func known[V any](path, table string, m map[string]V, keys []string) error {
	for k := range m {
		if !slices.Contains(keys, k) {
			return fmt.Errorf("%s: %s.%s is not something an organization policy can set", path, table, k)
		}
	}
	return nil
}
