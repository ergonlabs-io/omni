// Command browserbundle builds the browser driver bundle for each platform, from the
// pins and the lockfile in package driver, and checks what it built against the pins.
//
// It never runs npm, so no package's install script can run. Each package is taken
// from the registry as the lockfile resolves it, and used only if its sha512 matches
// the lockfile and the registry's signature over it checks out against the key in
// pins.json. A release younger than the cooldown is refused unless pins.json names
// the advisory it fixes. Node comes from nodejs.org, checked against the hash pinned
// for each platform.
//
// Run it from the module root, as `make browser-driver` does. With -write it records
// what it built in pins.json. See internal/mcp/firstparty/driver/README.md.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

const pinsPath = "internal/mcp/firstparty/driver/pins.json"

func main() {
	out := flag.String("out", "dist/browser-driver", "where the bundles go")
	only := flag.String("platform", "", "build for this platform only, as pins.json names it")
	write := flag.Bool("write", false, "record what was built in pins.json")
	flag.Parse()
	if err := run(context.Background(), *out, *only, *write, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "browserbundle:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, out, only string, write bool, now time.Time) error {
	raw, err := os.ReadFile(pinsPath)
	if err != nil {
		return fmt.Errorf("%w (run it from the module root)", err)
	}
	var p driver.Pins
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("%s: %w", pinsPath, err)
	}
	dir := filepath.Dir(pinsPath)
	lockfile, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
	if err != nil {
		return err
	}
	pkg, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return err
	}
	locked, err := driver.CheckLockfile(lockfile, pkg, p)
	if err != nil {
		return err
	}
	f := fetcher{client: &http.Client{Timeout: 15 * time.Minute}, cache: filepath.Join(out, "cache")}

	if err := checkNode(ctx, f, p, now); err != nil {
		return err
	}
	tarballs := map[string]string{}
	for _, l := range locked {
		file, err := checkPackage(ctx, f, p, l, now)
		if err != nil {
			return err
		}
		tarballs[l.Name] = file
	}

	platforms := slices.Sorted(func(yield func(string) bool) {
		for name := range p.Node.Archives {
			if !yield(name) {
				return
			}
		}
	})
	if only != "" {
		if _, ok := p.Node.Archives[only]; !ok {
			return fmt.Errorf("pins.json has no Node for %s", only)
		}
		platforms = []string{only}
	}
	if p.Bundle == nil {
		p.Bundle = map[string]driver.Built{}
	}
	var mismatched []string
	for _, platform := range platforms {
		built, err := buildPlatform(ctx, f, p, platform, locked, tarballs, out)
		if err != nil {
			return fmt.Errorf("%s: %w", platform, err)
		}
		fmt.Printf("%-13s manifest %s  archive %s  %6.1f MB compressed  %6.1f MB unpacked\n",
			platform, built.Manifest, built.Archive, mb(built.Size), mb(built.Unpacked))
		if p.Bundle[platform].Manifest != built.Manifest {
			mismatched = append(mismatched, platform)
		}
		p.Bundle[platform] = built
	}
	if !write {
		if len(mismatched) > 0 {
			return fmt.Errorf("pins.json doesn't pin what was built for %s; if the pins changed on purpose, run it again with -write", strings.Join(mismatched, ", "))
		}
		return nil
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(pinsPath, append(b, '\n'), 0o644)
}

func mb(n int64) float64 { return float64(n) / (1 << 20) }

// cooled reports whether a release may be pinned now.
func cooled(name string, r driver.Release, days int, now time.Time) error {
	if r.SecurityFix != "" {
		return nil
	}
	if age := now.Sub(r.Published); age < time.Duration(days)*24*time.Hour {
		return fmt.Errorf("%s %s was published %s, less than the %d-day cooldown ago; wait, or name the advisory it fixes in security_fix", name, r.Version, r.Published.Format(time.DateOnly), days)
	}
	return nil
}

// checkNode holds the pinned Node release to Node's own list of releases.
func checkNode(ctx context.Context, f fetcher, p driver.Pins, now time.Time) error {
	body, err := f.get(ctx, p.Node.Index)
	if err != nil {
		return err
	}
	var index []struct {
		Version string `json:"version"`
		Date    string `json:"date"`
	}
	if err := json.Unmarshal(body, &index); err != nil {
		return fmt.Errorf("%s: %w", p.Node.Index, err)
	}
	i := slices.IndexFunc(index, func(r struct {
		Version string `json:"version"`
		Date    string `json:"date"`
	}) bool {
		return r.Version == "v"+p.Node.Version
	})
	if i < 0 {
		return fmt.Errorf("Node %s isn't in %s", p.Node.Version, p.Node.Index)
	}
	if index[i].Date != p.Node.Published.Format(time.DateOnly) {
		return fmt.Errorf("Node %s was published %s, and pins.json says %s", p.Node.Version, index[i].Date, p.Node.Published.Format(time.DateOnly))
	}
	return cooled("Node", p.Node.Release, p.CooldownDays, now)
}

// checkPackage holds one locked package to the registry and the pins, and returns
// its tarball, checked.
func checkPackage(ctx context.Context, f fetcher, p driver.Pins, l driver.Locked, now time.Time) (string, error) {
	body, err := f.get(ctx, p.NPM.Registry+"/"+l.Name)
	if err != nil {
		return "", err
	}
	var doc struct {
		Time     map[string]time.Time `json:"time"`
		Versions map[string]struct {
			Dist struct {
				Integrity  string      `json:"integrity"`
				Signatures []signature `json:"signatures"`
			} `json:"dist"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("%s: %w", l.Name, err)
	}
	pinned := p.NPM.Packages[l.Name]
	if published := doc.Time[l.Version]; !published.Equal(pinned.Published) {
		return "", fmt.Errorf("%s %s was published %s, and pins.json says %s", l.Name, l.Version, published, pinned.Published)
	}
	if err := cooled(l.Name, pinned, p.CooldownDays, now); err != nil {
		return "", err
	}
	v, ok := doc.Versions[l.Version]
	if !ok {
		return "", fmt.Errorf("the registry has no %s %s", l.Name, l.Version)
	}
	if v.Dist.Integrity != l.Integrity {
		return "", fmt.Errorf("the registry says %s %s is %s, and the lockfile %s", l.Name, l.Version, v.Dist.Integrity, l.Integrity)
	}
	if err := verifySignature(p.NPM.KeyID, p.NPM.Key, l, v.Dist.Signatures); err != nil {
		return "", err
	}
	want, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(l.Integrity, "sha512-"))
	if err != nil {
		return "", fmt.Errorf("%s: %w", l.Name, err)
	}
	return f.file(ctx, l.Resolved, sha512.New, hex.EncodeToString(want))
}

type signature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

// verifySignature checks the registry's signature over a package's name, version and
// integrity, with the pinned key. A signature by any other key doesn't count.
func verifySignature(keyID, key string, l driver.Locked, sigs []signature) error {
	der, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return fmt.Errorf("the pinned registry key: %w", err)
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return fmt.Errorf("the pinned registry key: %w", err)
	}
	pub, ok := parsed.(*ecdsa.PublicKey)
	if !ok {
		return errors.New("the pinned registry key isn't an ECDSA key")
	}
	digest := sha256.Sum256([]byte(l.Name + "@" + l.Version + ":" + l.Integrity))
	for _, s := range sigs {
		if s.KeyID != keyID {
			continue
		}
		sig, err := base64.StdEncoding.DecodeString(s.Sig)
		if err == nil && ecdsa.VerifyASN1(pub, digest[:], sig) {
			return nil
		}
	}
	return fmt.Errorf("%s %s has no valid registry signature by %s", l.Name, l.Version, keyID)
}

// buildPlatform lays out one platform's bundle, writes its manifest and packs it.
func buildPlatform(ctx context.Context, f fetcher, p driver.Pins, platform string, locked []driver.Locked, tarballs map[string]string, out string) (driver.Built, error) {
	archive := p.Node.Archives[platform]
	node, err := f.file(ctx, archive.URL, sha256.New, archive.SHA256)
	if err != nil {
		return driver.Built{}, err
	}
	dir := filepath.Join(out, platform)
	if err := os.RemoveAll(dir); err != nil {
		return driver.Built{}, err
	}
	top := strings.TrimSuffix(path.Base(archive.URL), ".tar.gz") + "/"
	if err := extract(node, dir, func(name string) string {
		switch name {
		case top + "bin/node":
			return driver.NodePath
		case top + "LICENSE":
			return "LICENSE.node"
		}
		return ""
	}); err != nil {
		return driver.Built{}, fmt.Errorf("Node: %w", err)
	}
	if _, err := os.Stat(filepath.Join(dir, driver.NodePath)); err != nil {
		return driver.Built{}, fmt.Errorf("Node's archive has no %sbin/node", top)
	}
	for _, l := range locked {
		if err := extract(tarballs[l.Name], dir, func(name string) string {
			rest, ok := strings.CutPrefix(name, "package/")
			if !ok {
				return ""
			}
			return "node_modules/" + l.Name + "/" + rest
		}); err != nil {
			return driver.Built{}, fmt.Errorf("%s: %w", l.Name, err)
		}
	}
	if err := addServers(dir); err != nil {
		return driver.Built{}, err
	}
	manifest, err := driver.WriteManifest(dir, platform)
	if err != nil {
		return driver.Built{}, err
	}
	packed := filepath.Join(out, fmt.Sprintf("browser-driver-%s.tar.gz", platform))
	size, unpacked, sum, err := pack(dir, packed)
	if err != nil {
		return driver.Built{}, err
	}
	return driver.Built{Manifest: manifest, Archive: sum, Size: size, Unpacked: unpacked}, nil
}

// extract copies the files of a compressed tar that rename gives a place to into
// dir. Only files are taken, and only whether one runs is kept of its mode.
func extract(archive, dir string, rename func(string) string) error {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer in.Close()
	z, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	r := tar.NewReader(z)
	for {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		to := rename(h.Name)
		if to == "" || h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("%s isn't a file, and the bundle takes nothing else", h.Name)
		}
		if !fs.ValidPath(to) {
			return fmt.Errorf("%s would land outside the bundle", h.Name)
		}
		target := filepath.Join(dir, filepath.FromSlash(to))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if h.Mode&0o100 != 0 {
			mode = 0o755
		}
		w, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, r); err != nil {
			w.Close()
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
	}
}

// pack writes dir as a compressed tar that depends only on what is in it: names in
// order, no times, owners or modes beyond whether a file runs.
func pack(dir, to string) (size, unpacked int64, sum string, err error) {
	var buf bytes.Buffer
	z, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return 0, 0, "", err
	}
	w := tar.NewWriter(z)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		h := &tar.Header{Name: filepath.ToSlash(rel), ModTime: time.Unix(0, 0), Format: tar.FormatPAX}
		if d.IsDir() {
			h.Typeflag, h.Name, h.Mode = tar.TypeDir, h.Name+"/", 0o755
			return w.WriteHeader(h)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h.Typeflag, h.Size, h.Mode = tar.TypeReg, info.Size(), 0o644
		if info.Mode()&0o100 != 0 {
			h.Mode = 0o755
		}
		unpacked += info.Size()
		if err := w.WriteHeader(h); err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(w, in)
		return err
	})
	if err != nil {
		return 0, 0, "", err
	}
	if err := w.Close(); err != nil {
		return 0, 0, "", err
	}
	if err := z.Close(); err != nil {
		return 0, 0, "", err
	}
	hash := sha256.Sum256(buf.Bytes())
	if err := os.WriteFile(to, buf.Bytes(), 0o644); err != nil {
		return 0, 0, "", err
	}
	return int64(buf.Len()), unpacked, hex.EncodeToString(hash[:]), nil
}

// addServers puts the servers that run on the driver in the bundle, from the copy
// compiled into this build, so that what is pinned is what is in the repository.
func addServers(dir string) error {
	return fs.WalkDir(driver.Servers, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := driver.Servers.ReadFile(name)
		if err != nil {
			return err
		}
		to := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		return os.WriteFile(to, data, 0o644)
	})
}
