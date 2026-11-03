package driver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	// ManifestName is the manifest's file, at a bundle's root.
	ManifestName = "MANIFEST"
	// manifestHeader is its first line. A change to the format changes it.
	manifestHeader = "omni browser driver 1"
	// maxManifest bounds what is read of a manifest before its hash is known.
	maxManifest = 1 << 20
)

// file is one line of a manifest.
type file struct {
	path   string // slash-separated, relative to the bundle's root
	exec   bool
	size   int64
	sha256 string
}

// manifest is a bundle's list of what it holds.
type manifest struct {
	platform string
	files    []file // sorted by path
}

func (m manifest) encode() []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\nplatform %s\n", manifestHeader, m.platform)
	for _, f := range m.files {
		mode := "644"
		if f.exec {
			mode = "755"
		}
		fmt.Fprintf(&b, "%s %s %d %s\n", f.sha256, mode, f.size, f.path)
	}
	return b.Bytes()
}

func parseManifest(b []byte) (manifest, error) {
	lines := strings.Split(string(b), "\n")
	if len(lines) < 3 || lines[0] != manifestHeader || lines[len(lines)-1] != "" {
		return manifest{}, errors.New("its manifest isn't one omni can read")
	}
	platform, ok := strings.CutPrefix(lines[1], "platform ")
	if !ok {
		return manifest{}, errors.New("its manifest doesn't say what platform it is for")
	}
	m := manifest{platform: platform}
	for _, line := range lines[2 : len(lines)-1] {
		fields := strings.SplitN(line, " ", 4)
		if len(fields) != 4 || !validHash(fields[0]) || (fields[1] != "644" && fields[1] != "755") {
			return manifest{}, fmt.Errorf("its manifest has a line omni can't read: %q", line)
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return manifest{}, fmt.Errorf("its manifest has a line omni can't read: %q", line)
		}
		f := file{path: fields[3], exec: fields[1] == "755", size: size, sha256: fields[0]}
		if !validPath(f.path) {
			return manifest{}, fmt.Errorf("its manifest names a file outside it, or one with an odd name: %q", f.path)
		}
		if n := len(m.files); n > 0 && m.files[n-1].path >= f.path {
			return manifest{}, errors.New("its manifest isn't in order")
		}
		m.files = append(m.files, f)
	}
	return m, nil
}

// validPath reports whether a path can be a file in a bundle: relative, clean, not
// the manifest, and nothing in it that would read as something else.
func validPath(p string) bool {
	if !fs.ValidPath(p) || p == "." || p == ManifestName || strings.Contains(p, `\`) {
		return false
	}
	return !strings.ContainsFunc(p, func(r rune) bool { return unicode.IsControl(r) || r == unicode.ReplacementChar })
}

func validHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// WriteManifest lists every file under dir in a manifest at its root, for the given
// platform, and returns the manifest's hash. Only the build calls it. A link or
// anything else that isn't a file or a folder is refused, because a bundle never
// holds one.
func WriteManifest(dir, platform string) (string, error) {
	m := manifest{platform: platform}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			return fmt.Errorf("%s isn't a file or a folder, and a bundle holds nothing else", rel)
		case rel == ManifestName:
			return fmt.Errorf("%s already has a manifest", dir)
		case !validPath(rel):
			return fmt.Errorf("%q can't be named in a manifest", rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		sum, err := hashFile(path)
		if err != nil {
			return err
		}
		m.files = append(m.files, file{path: rel, exec: info.Mode()&0o100 != 0, size: info.Size(), sha256: sum})
		return nil
	})
	if err != nil {
		return "", err
	}
	slices.SortFunc(m.files, func(a, b file) int { return strings.Compare(a.path, b.path) })
	b := m.encode()
	if err := os.WriteFile(filepath.Join(dir, ManifestName), b, 0o644); err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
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
