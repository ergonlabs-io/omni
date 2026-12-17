package driver

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// On macOS a Chrome that keeps its cookies under an OS key takes that key from the
// login Keychain item its build names. Google Chrome's is "Chrome Safe Storage", the
// same item, and so the same key, as the person's own Chrome profiles. Chrome for
// Testing is built without Google Chrome branding, so its item is "Chromium Safe
// Storage". omni therefore drives only its own pinned Chrome for Testing whenever it
// keeps cookies under an OS key on macOS, and a browser an agent drives never holds the
// key to the person's own Chrome. Linux is unaffected.
//
// It is installed only by omni setup chrome, which says the size and source and asks
// first, into the shipped servers' directory, which is on the sandbox's floor.

const (
	// CfTKind is its folder under the shipped servers' directory.
	CfTKind = "chrome-for-testing"
	// CfTApp is the app in the folder of each version.
	CfTApp = "Google Chrome for Testing.app"
	// CfTBundleID is what its Info.plist calls it.
	CfTBundleID = "com.google.chrome.for.testing"
	// KeychainItem is the login Keychain item Chrome for Testing keys cookies with.
	KeychainItem = "Chromium Safe Storage"
	// CfTWarnDays is the age from which omni says its Chrome for Testing is old.
	CfTWarnDays = 30
	// CfTStopDays is the age from which omni stops keeping sign-ins in it.
	CfTStopDays = 90
	// cftManifest lists what an install unpacked, beside the app.
	cftManifest = "omni-install.json"
	// cftMaxUnpacked bounds what an archive may unpack to.
	cftMaxUnpacked = 4 << 30
)

// ErrNoCfT is a Mac with no Chrome for Testing installed, where one is needed.
var ErrNoCfT = errors.New("omni's Chrome for Testing, the browser it runs real websites in on macOS, isn't installed")

// ErrCfTChanged is an installed Chrome for Testing that isn't what omni installed.
var ErrCfTChanged = errors.New("omni's Chrome for Testing isn't what omni setup chrome installed")

// KeyRefusal is a refusal to start a browser because its cookies are, or would be,
// under a key that isn't omni's own, in a sentence to show.
type KeyRefusal string

func (r KeyRefusal) Error() string { return string(r) }

// CfT is the pinned Chrome for Testing, installed or not, under Root, the shipped
// servers' directory.
type CfT struct {
	Root    string
	Version string
	// Archive is the pinned download for this platform.
	Archive Archive
}

// ChromeForTestingIn is the pinned Chrome for Testing kept under servers. omni uses
// its own only on macOS.
func ChromeForTestingIn(servers string) (CfT, error) {
	if runtime.GOOS != "darwin" {
		return CfT{}, fmt.Errorf("omni uses its own Chrome for Testing only on macOS")
	}
	a, err := ChromeForTesting()
	if err != nil {
		return CfT{}, err
	}
	return CfT{Root: servers, Version: pins.ChromeForTesting.Version, Archive: a}, nil
}

// FindChromeForTesting is the pinned Chrome for Testing under servers, checked
// against what its install recorded. It is the only browser omni keys cookies with on
// macOS.
func FindChromeForTesting(servers string) (Chrome, error) {
	c, err := ChromeForTestingIn(servers)
	if err != nil {
		return Chrome{}, err
	}
	return c.Find()
}

// Dir is the folder of this version.
func (c CfT) Dir() string { return filepath.Join(c.Root, CfTKind, c.Version) }

// AppPath is the app in it.
func (c CfT) AppPath() string { return filepath.Join(c.Dir(), CfTApp) }

// ArchiveName is the name of the download, as Google's bucket has it.
func (c CfT) ArchiveName() string { return path.Base(c.Archive.URL) }

// Present reports whether this version's folder is there, checked or not.
func (c CfT) Present() bool {
	info, err := os.Lstat(c.Dir())
	return err == nil && info.IsDir()
}

// NotInstalled is the refusal for a Mac without it, naming the command.
func (c CfT) NotInstalled() error { return c.notInstalled() }

// notInstalled is the refusal for a Mac without it, naming the command.
func (c CfT) notInstalled() error {
	return fmt.Errorf("%w: run omni setup chrome (about %d MB from Google's storage)", ErrNoCfT, (c.Archive.Size+500_000)/1_000_000)
}

// Find checks the installed app against its install's manifest by each file's type,
// size, permissions, time and link, which is quick enough for every launch; Verify
// hashes it too. The shipped servers' directory is on the sandbox's floor, so this
// is a second check.
func (c CfT) Find() (Chrome, error) {
	if !c.Present() {
		return Chrome{}, c.notInstalled()
	}
	m, err := c.manifest()
	if err != nil {
		return Chrome{}, err
	}
	if err := c.compare(m, false); err != nil {
		return Chrome{}, err
	}
	return c.inspect()
}

// Verify is Find, with every file's SHA-256 checked as well.
func (c CfT) Verify() error {
	if !c.Present() {
		return c.notInstalled()
	}
	m, err := c.manifest()
	if err != nil {
		return err
	}
	if err := c.compare(m, true); err != nil {
		return err
	}
	_, err = c.inspect()
	return err
}

var plistID = regexp.MustCompile(`<key>CFBundleIdentifier</key>\s*<string>([^<]+)</string>`)

// inspect reads the app's Info.plist: it must be Chrome for Testing, of the pinned
// version.
func (c CfT) inspect() (Chrome, error) {
	plist, err := os.ReadFile(filepath.Join(c.AppPath(), "Contents", "Info.plist"))
	if err != nil {
		return Chrome{}, c.changed(err)
	}
	if id := plistID.FindSubmatch(plist); id == nil || string(id[1]) != CfTBundleID {
		return Chrome{}, c.changed(errors.New("its Info.plist doesn't name Chrome for Testing"))
	}
	ch, err := inspect(c.AppPath())
	if err != nil {
		return Chrome{}, c.changed(err)
	}
	if ch.Version != c.Version {
		return Chrome{}, c.changed(fmt.Errorf("it is version %s, not %s", ch.Version, c.Version))
	}
	return ch, nil
}

func (c CfT) changed(why error) error {
	return fmt.Errorf("%w (%v). Run omni setup chrome to install it again", ErrCfTChanged, why)
}

// cftFile is one entry of an install's manifest, by its path in the app.
type cftFile struct {
	Path    string      `json:"path"`
	Mode    fs.FileMode `json:"mode"`
	Size    int64       `json:"size,omitempty"`
	ModTime int64       `json:"mtime,omitempty"`
	SHA256  string      `json:"sha256,omitempty"`
	Link    string      `json:"link,omitempty"`
}

type cftManifestFile struct {
	Version string    `json:"version"`
	Files   []cftFile `json:"files"`
}

func (c CfT) manifest() (cftManifestFile, error) {
	var m cftManifestFile
	b, err := os.ReadFile(filepath.Join(c.Dir(), cftManifest))
	if err != nil {
		return m, c.changed(err)
	}
	if err := json.Unmarshal(b, &m); err != nil || m.Version != c.Version || len(m.Files) == 0 {
		return m, c.changed(errors.New("its install record can't be read"))
	}
	return m, nil
}

// scan lists the app as a manifest has it. With hash, regular files are hashed.
func scan(app string, hash bool) ([]cftFile, error) {
	var files []cftFile
	err := filepath.WalkDir(app, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(app, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		f := cftFile{Path: filepath.ToSlash(rel), Mode: info.Mode()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			if f.Link, err = os.Readlink(p); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			f.Size, f.ModTime = info.Size(), info.ModTime().UnixNano()
			if hash {
				if f.SHA256, err = sha256File(p); err != nil {
					return err
				}
			}
		case info.IsDir():
		default:
			return fmt.Errorf("%s isn't a file, folder or link", rel)
		}
		files = append(files, f)
		return nil
	})
	return files, err
}

func sha256File(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// compare holds the app on disk to the manifest.
func (c CfT) compare(m cftManifestFile, hash bool) error {
	got, err := scan(c.AppPath(), hash)
	if err != nil {
		return c.changed(err)
	}
	want := map[string]cftFile{}
	for _, f := range m.Files {
		want[f.Path] = f
	}
	for _, g := range got {
		w, ok := want[g.Path]
		if !ok {
			return c.changed(fmt.Errorf("it holds %s, which wasn't installed", g.Path))
		}
		delete(want, g.Path)
		if g.Mode != w.Mode || g.Link != w.Link || g.Size != w.Size || (!hash && g.ModTime != w.ModTime) || (hash && g.SHA256 != w.SHA256) {
			return c.changed(fmt.Errorf("%s has changed", g.Path))
		}
	}
	for p := range want {
		return c.changed(fmt.Errorf("%s is missing", p))
	}
	return nil
}

// InstallArchive installs Chrome for Testing from its zip, which must be byte for
// byte the pinned one: its size and SHA-256 are checked as it is copied, before any of
// it is unpacked. Only the app is unpacked. No entry may be an absolute path, climb out
// with .., or pass through a link, and a link must stay inside the app. Nothing marks
// it as downloaded (no quarantine), as omni checked it itself. A version already there
// is replaced.
func (c CfT) InstallArchive(r io.Reader) error {
	if !hexHash(c.Archive.SHA256) || c.Archive.Size <= 0 || c.Version == "" {
		return fmt.Errorf("this build of omni pins no Chrome for Testing for this platform")
	}
	parent := filepath.Join(c.Root, CfTKind)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(parent, ".archive-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := c.Archive.Check(io.TeeReader(r, tmp)); err != nil {
		return err
	}
	zr, err := zip.NewReader(tmp, c.Archive.Size)
	if err != nil {
		return fmt.Errorf("Chrome for Testing's archive can't be read: %w", err)
	}
	stage, err := os.MkdirTemp(parent, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := unzipApp(zr, stage); err != nil {
		return fmt.Errorf("Chrome for Testing's archive was refused: %w", err)
	}
	files, err := scan(filepath.Join(stage, CfTApp), true)
	if err != nil {
		return err
	}
	b, err := json.Marshal(cftManifestFile{Version: c.Version, Files: files})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, cftManifest), b, 0o600); err != nil {
		return err
	}
	if err := os.RemoveAll(c.Dir()); err != nil {
		return err
	}
	if err := os.Rename(stage, c.Dir()); err != nil {
		return err
	}
	if _, err := c.Find(); err != nil {
		os.RemoveAll(c.Dir())
		return err
	}
	return nil
}

func hexHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// unzipApp unpacks the app from a Chrome for Testing zip, whose entries all sit in one
// top folder (chrome-mac-arm64, say), into dir. Entries outside the app are skipped.
func unzipApp(zr *zip.Reader, dir string) error {
	top := ""
	var total int64
	for _, f := range zr.File {
		name := f.Name
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) || strings.ContainsRune(name, 0) {
			return fmt.Errorf("it holds %q, which isn't a path inside it", name)
		}
		for _, part := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
			if part == ".." || part == "." || part == "" {
				return fmt.Errorf("it holds %q, which climbs out of it", name)
			}
		}
		first, rest, _ := strings.Cut(name, "/")
		if top == "" {
			top = first
		} else if first != top {
			return fmt.Errorf("its entries aren't in one folder (%s and %s)", top, first)
		}
		rest = strings.TrimSuffix(rest, "/")
		if rest != CfTApp && !strings.HasPrefix(rest, CfTApp+"/") {
			continue
		}
		to := filepath.Join(dir, filepath.FromSlash(rest))
		if err := noLinkOnTheWay(dir, rest); err != nil {
			return err
		}
		mode := f.Mode()
		switch {
		case mode.IsDir():
			if err := os.MkdirAll(to, 0o755); err != nil {
				return err
			}
		case mode&fs.ModeSymlink != 0:
			target, err := readSmall(f, 4096)
			if err != nil {
				return err
			}
			if err := linkInsideApp(rest, target); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(target, to); err != nil {
				return err
			}
		case mode.IsRegular():
			total += int64(f.UncompressedSize64)
			if f.UncompressedSize64 > cftMaxUnpacked || total > cftMaxUnpacked {
				return errors.New("it unpacks to more than omni allows")
			}
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				return err
			}
			if err := unzipFile(f, to, mode.Perm()&0o755); err != nil {
				return err
			}
		default:
			return fmt.Errorf("it holds %s, which isn't a file, folder or link", rest)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, CfTApp)); err != nil {
		return fmt.Errorf("it holds no %s", CfTApp)
	}
	return nil
}

// noLinkOnTheWay refuses an entry whose folders include a link unpacked before it,
// which could take it outside the app.
func noLinkOnTheWay(dir, rel string) error {
	parts := strings.Split(rel, "/")
	at := dir
	for _, p := range parts[:len(parts)-1] {
		at = filepath.Join(at, p)
		info, err := os.Lstat(at)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is reached through a link", rel)
		}
	}
	return nil
}

// linkInsideApp refuses a link that is absolute or resolves outside the app.
func linkInsideApp(rel, target string) error {
	if target == "" || path.IsAbs(target) || strings.ContainsAny(target, "\\\x00") {
		return fmt.Errorf("the link %s points to %q, outside the app", rel, target)
	}
	resolved := path.Join(path.Dir(rel), target)
	if !strings.HasPrefix(resolved, CfTApp+"/") {
		return fmt.Errorf("the link %s points to %q, outside the app", rel, target)
	}
	return nil
}

func readSmall(f *zip.File, limit int64) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > limit {
		return "", fmt.Errorf("the link %s is too long", f.Name)
	}
	return string(b), nil
}

func unzipFile(f *zip.File, to string, perm fs.FileMode) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(rc, int64(f.UncompressedSize64)+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != int64(f.UncompressedSize64) {
		err = fmt.Errorf("%s isn't the size its archive says", f.Name)
	}
	return err
}

// Retire removes every Chrome for Testing but this one, and what installs that
// stopped part way left. The daemon runs it as it starts, before any browser can.
func (c CfT) Retire() ([]string, error) {
	parent := filepath.Join(c.Root, CfTKind)
	entries, err := os.ReadDir(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var removed []string
	var errs []error
	for _, e := range entries {
		if e.Name() == c.Version {
			continue
		}
		if err := os.RemoveAll(filepath.Join(parent, e.Name())); err != nil {
			errs = append(errs, err)
			continue
		}
		if !strings.HasPrefix(e.Name(), ".") {
			removed = append(removed, e.Name())
		}
	}
	slices.Sort(removed)
	return removed, errors.Join(errs...)
}

// CfTAge is how many whole days old the pinned Chrome for Testing is at now. It
// doesn't update itself, so the older it is, the more security fixes it lacks. It uses
// only the date compiled in: omni asks no server.
func CfTAge(now time.Time) int { return CfTAgeSince(pins.ChromeForTesting.Published, now) }

// CfTAgeSince is CfTAge for a pin published then. A pin with no date counts as too old.
func CfTAgeSince(published, now time.Time) int {
	if published.IsZero() {
		return CfTStopDays
	}
	if now.Before(published) {
		return 0
	}
	return int(now.Sub(published) / (24 * time.Hour))
}

// CfTAgeSentence says how old omni's Chrome for Testing is, once that is worth
// saying, or "".
func CfTAgeSentence(days int) string {
	switch {
	case days >= CfTStopDays:
		return fmt.Sprintf("omni's Chrome for Testing is %d days old and doesn't update itself, so omni no longer keeps sign-ins in it: "+
			"they go when the browser next starts. A newer omni carries security fixes.", days)
	case days >= CfTWarnDays:
		return fmt.Sprintf("omni's Chrome for Testing is %d days old and doesn't update itself; a newer omni carries security fixes.", days)
	}
	return ""
}

// NewerThan says whether a profile's "Last Version", as Chrome writes it, is newer
// than version: a profile Chrome for Testing would have to downgrade.
func NewerThan(last, version string) bool {
	a, b := strings.Split(strings.TrimSpace(last), "."), strings.Split(version, ".")
	for i := 0; i < len(a) && i < len(b); i++ {
		x, err1 := strconv.Atoi(a[i])
		y, err2 := strconv.Atoi(b[i])
		if err1 != nil || err2 != nil {
			return true // unreadable counts as newer: refuse rather than guess
		}
		if x != y {
			return x > y
		}
	}
	return len(a) > len(b)
}
