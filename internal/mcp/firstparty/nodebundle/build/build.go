package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// Config selects the independently pinned bundle built by the shared builder.
type Config struct {
	Kind     nodebundle.Kind
	PinsPath string
	Out      string
	Only     string
	Write    bool
	Servers  fs.FS
	Notices  bool
	// NodePinsPath requires exactly the Node pin another bundle uses.
	NodePinsPath string
	// Entries are the bare module names the engine script imports. With npm.prune
	// set, the build fails if any of them can reach a pruned package.
	Entries []string

	// licences and texts are the bundle's licences.json and the folder of texts it
	// names, beside the pins.
	licences Licences
	texts    string
}

// Run verifies every locked package before building any platform. It never runs npm.
func Run(ctx context.Context, c Config, now time.Time) error {
	pinsPath, out, only, write := c.PinsPath, c.Out, c.Only, c.Write
	raw, err := os.ReadFile(pinsPath)
	if err != nil {
		return fmt.Errorf("%w (run it from the module root)", err)
	}
	var p nodebundle.Pins
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("%s: %w", pinsPath, err)
	}
	dir := filepath.Dir(pinsPath)
	if c.licences, err = ReadLicences(dir); err != nil {
		return err
	}
	c.texts = filepath.Join(dir, LicenceTexts)
	var sharedRuntime map[string]nodebundle.Built
	lockfile, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
	if err != nil {
		return err
	}
	pkg, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return err
	}
	if c.NodePinsPath != "" {
		raw, err := os.ReadFile(c.NodePinsPath)
		if err != nil {
			return err
		}
		var shared nodebundle.Pins
		if err := json.Unmarshal(raw, &shared); err != nil {
			return err
		}
		// The Node runtime's bundle hashes are compared once built, below: with -write
		// one file is written before the other.
		mine, theirs := p.Node, shared.Node
		mine.Bundle, theirs.Bundle = nil, nil
		if !reflect.DeepEqual(mine, theirs) {
			return fmt.Errorf("Node pin differs from %s", c.NodePinsPath)
		}
		sharedRuntime = shared.Node.Bundle
	}
	locked, err := nodebundle.CheckLockfile(lockfile, pkg, p)
	if err != nil {
		return err
	}
	shipped, pruned, err := nodebundle.Prune(locked, pkg, p.NPM.Prune)
	if err != nil {
		return err
	}
	if len(pruned) > 0 {
		fmt.Printf("pruned %d of %d locked packages from the bundle: %s\n", len(pruned), len(locked), strings.Join(p.NPM.Prune, ", "))
	}
	f := fetcher{client: &http.Client{Timeout: 15 * time.Minute}, cache: filepath.Join(out, "cache")}

	if err := checkNode(ctx, f, p, now); err != nil {
		return err
	}
	tarballs := map[string]string{}
	var packageErrors []error
	for _, l := range locked {
		file, err := checkPackage(ctx, f, p, l, now)
		if err != nil {
			packageErrors = append(packageErrors, fmt.Errorf("%s: %w", l.Name, err))
			continue
		}
		tarballs[l.Name] = file
	}

	if err := errors.Join(packageErrors...); err != nil {
		return err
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
		p.Bundle = map[string]nodebundle.Built{}
	}
	if p.Node.Bundle == nil {
		p.Node.Bundle = map[string]nodebundle.Built{}
	}
	var mismatched []string
	for _, platform := range platforms {
		runtime, built, err := buildPlatform(ctx, f, p, platform, shipped, pruned, tarballs, c)
		if err != nil {
			return fmt.Errorf("%s: %w", platform, err)
		}
		fmt.Printf("%-13s manifest %s  archive %s  %6.1f MB compressed  %6.1f MB unpacked\n",
			platform, built.Manifest, built.Archive, mb(built.Size), mb(built.Unpacked))
		fmt.Printf("%-13s Node runtime: manifest %s  archive %s  %6.1f MB compressed  %6.1f MB unpacked\n",
			"", runtime.Manifest, runtime.Archive, mb(runtime.Size), mb(runtime.Unpacked))
		if p.Bundle[platform] != built || p.Node.Bundle[platform] != runtime {
			mismatched = append(mismatched, platform)
		}
		if other, ok := sharedRuntime[platform]; ok && other != runtime && !write {
			return fmt.Errorf("%s: the Node runtime built isn't the one %s pins", platform, c.NodePinsPath)
		}
		p.Bundle[platform] = built
		p.Node.Bundle[platform] = runtime
	}
	if !write {
		if len(mismatched) > 0 {
			return fmt.Errorf("pins.json doesn't pin what was built for %s; if the pins changed on purpose, run it again with -write", strings.Join(mismatched, ", "))
		}
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	fields["bundle"], err = json.Marshal(p.Bundle)
	if err != nil {
		return err
	}
	var node map[string]json.RawMessage
	if err := json.Unmarshal(fields["node"], &node); err != nil {
		return err
	}
	if node["bundle"], err = json.Marshal(p.Node.Bundle); err != nil {
		return err
	}
	if fields["node"], err = json.Marshal(node); err != nil {
		return err
	}
	b, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(pinsPath, append(b, '\n'), 0o644)
}

func mb(n int64) float64 { return float64(n) / (1 << 20) }

// cooled reports whether a release may be pinned now.
func cooled(name string, r nodebundle.Release, days int, now time.Time) error {
	if days < 7 || r.Published.IsZero() || r.Published.After(now) {
		return fmt.Errorf("%s has invalid cooldown or publication", name)
	}
	if r.SecurityFix != "" {
		return nil
	}
	if age := now.Sub(r.Published); age < time.Duration(days)*24*time.Hour {
		return fmt.Errorf("%s %s was published %s, less than the %d-day cooldown ago; wait, or name the advisory it fixes in security_fix", name, r.Version, r.Published.Format(time.DateOnly), days)
	}
	return nil
}

// checkNode holds the pinned Node release to Node's own list of releases.
func checkNode(ctx context.Context, f fetcher, p nodebundle.Pins, now time.Time) error {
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
func checkPackage(ctx context.Context, f fetcher, p nodebundle.Pins, l nodebundle.Locked, now time.Time) (string, error) {
	body, err := f.get(ctx, p.NPM.Registry+"/"+l.Name)
	if err != nil {
		return "", err
	}
	var doc struct {
		Time     map[string]time.Time `json:"time"`
		Versions map[string]struct {
			Dist struct {
				Integrity  string                 `json:"integrity"`
				Signatures []nodebundle.Signature `json:"signatures"`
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
	if err := nodebundle.VerifySignature(p.NPM.Keys, l, pinned.Published, v.Dist.Signatures); err != nil {
		return "", err
	}
	want, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(l.Integrity, "sha512-"))
	if err != nil {
		return "", fmt.Errorf("%s: %w", l.Name, err)
	}
	file, err := f.file(ctx, l.Resolved, sha512.New, hex.EncodeToString(want))
	if err != nil {
		return "", err
	}
	data, err := packageManifest(file)
	if err != nil {
		return "", fmt.Errorf("%s: %w", l.Name, err)
	}
	if err := nodebundle.CheckPackageJSON(data, l, p); err != nil {
		return "", err
	}
	return file, nil
}

// buildPlatform lays out one platform's Node runtime and bundle, writes each one's
// manifest and packs them. The runtime is Node alone, built the same way by every
// bundle that pins this Node, so each build checks it.
func buildPlatform(ctx context.Context, f fetcher, p nodebundle.Pins, platform string, locked []nodebundle.Locked, pruned []string, tarballs map[string]string, c Config) (runtime, built nodebundle.Built, err error) {
	runtime, err = buildRuntime(ctx, f, p, platform, c.Out)
	if err != nil {
		return
	}
	built, err = buildBundle(ctx, p, platform, locked, pruned, tarballs, c)
	return
}

// buildRuntime lays out Node for one platform as a bundle of its own.
func buildRuntime(ctx context.Context, f fetcher, p nodebundle.Pins, platform, out string) (nodebundle.Built, error) {
	archive := p.Node.Archives[platform]
	node, err := f.file(ctx, archive.URL, sha256.New, archive.SHA256)
	if err != nil {
		return nodebundle.Built{}, err
	}
	dir := filepath.Join(out, string(nodebundle.NodeRuntime), platform)
	if err := os.RemoveAll(dir); err != nil {
		return nodebundle.Built{}, err
	}
	top := strings.TrimSuffix(path.Base(archive.URL), ".tar.gz") + "/"
	if err := extract(node, dir, func(name string) string {
		switch name {
		case top + "bin/node":
			return nodebundle.NodePath
		case top + "LICENSE":
			return "LICENSE.node"
		}
		return ""
	}); err != nil {
		return nodebundle.Built{}, fmt.Errorf("Node: %w", err)
	}
	if _, err := os.Stat(filepath.Join(dir, nodebundle.NodePath)); err != nil {
		return nodebundle.Built{}, fmt.Errorf("Node's archive has no %sbin/node", top)
	}
	return packBundle(dir, out, platform, nodebundle.NodeRuntime)
}

// buildBundle lays out one platform's bundle, which runs on the Node runtime and
// doesn't carry it.
func buildBundle(ctx context.Context, p nodebundle.Pins, platform string, locked []nodebundle.Locked, pruned []string, tarballs map[string]string, c Config) (nodebundle.Built, error) {
	selected, err := nodebundle.ForPlatform(locked, p, platform)
	if err != nil {
		return nodebundle.Built{}, err
	}
	dir := filepath.Join(c.Out, platform)
	if err := os.RemoveAll(dir); err != nil {
		return nodebundle.Built{}, err
	}
	for _, l := range selected {
		if err := extract(tarballs[l.Name], dir, func(name string) string {
			rest, ok := strings.CutPrefix(name, "package/")
			if !ok {
				return ""
			}
			return "node_modules/" + l.Name + "/" + rest
		}); err != nil {
			return nodebundle.Built{}, fmt.Errorf("%s: %w", l.Name, err)
		}
	}
	if len(pruned) > 0 {
		notes, err := checkReach(dir, c.Entries, pruned)
		if err != nil {
			return nodebundle.Built{}, err
		}
		for _, n := range notes {
			fmt.Printf("%-13s reach check: %s\n", platform, n)
		}
	}
	if err := addServers(dir, c.Servers); err != nil {
		return nodebundle.Built{}, err
	}
	names := make([]string, len(selected))
	for i, l := range selected {
		names[i] = l.Name
	}
	gaps, err := addLicences(dir, c.licences, c.texts, names)
	if err != nil {
		return nodebundle.Built{}, fmt.Errorf("licences: %w", err)
	}
	for _, g := range gaps {
		fmt.Printf("%-13s licence gap: %s\n", platform, g)
	}
	if c.Notices {
		if err := writeNotices(dir, p, locked); err != nil {
			return nodebundle.Built{}, err
		}
	}
	return packBundle(dir, c.Out, platform, c.Kind)
}

// packBundle writes dir's manifest and packs it as out/<kind>-<platform>.tar.gz, the
// name a release carries it by.
func packBundle(dir, out, platform string, kind nodebundle.Kind) (nodebundle.Built, error) {
	manifest, err := nodebundle.WriteManifest(dir, platform, kind)
	if err != nil {
		return nodebundle.Built{}, err
	}
	packed := filepath.Join(out, fmt.Sprintf("%s-%s.tar.gz", kind, platform))
	size, unpacked, sum, err := pack(dir, packed)
	if err != nil {
		return nodebundle.Built{}, err
	}
	return nodebundle.Built{Manifest: manifest, Archive: sum, Size: size, Unpacked: unpacked}, nil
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
		_, err = io.Copy(w, in)
		closeErr := in.Close()
		if err != nil {
			return err
		}
		return closeErr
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
func addServers(dir string, servers fs.FS) error {
	if servers == nil {
		return nil
	}
	return fs.WalkDir(servers, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(servers, name)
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
