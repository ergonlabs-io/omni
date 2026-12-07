// Command notices writes the third-party notices a binary release carries: a
// hand-kept base file, then the licence texts of Go and of every module compiled
// into the package, read from the module cache. It fails when a module has no
// licence text, so a release can't leave one out.
//
//	go run ./scripts/notices -base THIRD_PARTY_NOTICES.md -out FILE ./cmd/omni
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// The package that embeds the PDFium module, and where its pin is. Its notices
// are in the base file, written by hand for the one module the pin names.
const (
	pdfiumPkg = "/internal/docs/pdfium"
	pdfiumPin = "pin.json"
)

type pkg struct {
	ImportPath string
	Dir        string
	Module     *module
}

type module struct {
	Path, Version, Dir string
	Main               bool
	Replace            *module
}

type config struct {
	dir       string   // where go list runs
	pkg       string   // the package that is released
	platforms []string // os/arch; none means go's own
	base      string   // the hand-kept file, or ""
}

func main() {
	var c config
	var platforms, out string
	flag.StringVar(&c.base, "base", "", "hand-kept notices to start from")
	flag.StringVar(&platforms, "platforms", "", `release platforms, as "os/arch os/arch" (default: this one)`)
	flag.StringVar(&out, "out", "", "file to write")
	flag.Parse()
	if flag.NArg() != 1 || out == "" {
		fmt.Fprintln(os.Stderr, "usage: notices [-base file] [-platforms list] -out file package")
		os.Exit(2)
	}
	c.dir, c.pkg, c.platforms = ".", flag.Arg(0), strings.Fields(platforms)
	b, err := notices(c)
	if err == nil {
		err = os.WriteFile(out, b, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func notices(c config) ([]byte, error) {
	var base []byte
	if c.base != "" {
		b, err := os.ReadFile(c.base)
		if err != nil {
			return nil, err
		}
		base = b
	}

	mods := map[string]module{}          // path to module
	dirs := map[string]map[string]bool{} // path to the directories compiled from it
	platforms := c.platforms
	if len(platforms) == 0 {
		platforms = []string{""}
	}
	for _, p := range platforms {
		pkgs, err := list(c, p)
		if err != nil {
			return nil, err
		}
		for _, pk := range pkgs {
			if c.base != "" && pk.Module != nil && pk.Module.Main && strings.HasSuffix(pk.ImportPath, pdfiumPkg) {
				if err := checkPDFium(pk.Dir, base); err != nil {
					return nil, err
				}
			}
			if pk.Module == nil || pk.Module.Main {
				continue
			}
			m := *pk.Module
			if m.Replace != nil {
				m.Dir, m.Version = m.Replace.Dir, m.Replace.Version
			}
			mods[m.Path] = m
			if dirs[m.Path] == nil {
				dirs[m.Path] = map[string]bool{m.Dir: true}
			}
			// A directory between the package and the module's root can hold the
			// licence of code copied in from elsewhere.
			for d := pk.Dir; strings.HasPrefix(d, m.Dir+string(filepath.Separator)); d = filepath.Dir(d) {
				dirs[m.Path][d] = true
			}
		}
	}

	var out bytes.Buffer
	out.Write(base)
	if err := goItself(c, &out); err != nil {
		return nil, err
	}

	paths := make([]string, 0, len(mods))
	for p := range mods {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	if len(paths) > 0 {
		out.WriteString("\n## Go modules\n")
	}
	var missing []string
	for _, p := range paths {
		m := mods[p]
		var files []string
		for d := range dirs[p] {
			found, err := licenceFiles(d)
			if err != nil {
				return nil, err
			}
			files = append(files, found...)
		}
		slices.Sort(files)
		if !slices.ContainsFunc(files, func(f string) bool {
			return filepath.Dir(f) == m.Dir && isLicence(filepath.Base(f))
		}) {
			missing = append(missing, p+" "+m.Version)
			continue
		}
		fmt.Fprintf(&out, "\n### %s %s\n", p, m.Version)
		for _, f := range files {
			rel, err := filepath.Rel(m.Dir, f)
			if err != nil {
				return nil, err
			}
			if err := quote(&out, filepath.ToSlash(rel), f); err != nil {
				return nil, err
			}
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("no licence text for: %s", strings.Join(missing, ", "))
	}
	return out.Bytes(), nil
}

// list is every package compiled into c.pkg on one platform.
func list(c config, platform string) ([]pkg, error) {
	cmd := exec.Command("go", "list", "-deps", "-json=ImportPath,Dir,Module", c.pkg)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if platform != "" {
		goos, arch, ok := strings.Cut(platform, "/")
		if !ok {
			return nil, fmt.Errorf("platform %q isn't os/arch", platform)
		}
		cmd.Env = append(cmd.Env, "GOOS="+goos, "GOARCH="+arch)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w: %s", err, stderr.String())
	}
	var pkgs []pkg
	for dec := json.NewDecoder(bytes.NewReader(b)); ; {
		var p pkg
		if err := dec.Decode(&p); err == io.EOF {
			return pkgs, nil
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
}

// goItself adds the licence of the standard library and runtime, which are in
// every binary.
func goItself(c config, out *bytes.Buffer) error {
	cmd := exec.Command("go", "env", "GOROOT", "GOVERSION")
	cmd.Dir = c.dir
	b, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go env: %w", err)
	}
	root, version, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	// Some packagings, Homebrew's among them, keep LICENSE beside GOROOT.
	for _, dir := range []string{root, filepath.Dir(root)} {
		licence := filepath.Join(dir, "LICENSE")
		text, err := os.ReadFile(licence)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !bytes.Contains(text, []byte("The Go Authors")) {
			continue
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "\n## Go %s: standard library and runtime\n", strings.TrimPrefix(version, "go"))
		if err := quote(out, "LICENSE", licence); err != nil {
			return err
		}
		patents := filepath.Join(root, "PATENTS")
		if _, err := os.Stat(patents); err == nil {
			return quote(out, "PATENTS", patents)
		}
		return nil
	}
	return fmt.Errorf("no licence text for Go: no LICENSE at or beside %s", root)
}

func isLicence(name string) bool {
	n := strings.ToUpper(name)
	return strings.HasPrefix(n, "LICENSE") || strings.HasPrefix(n, "LICENCE") || strings.HasPrefix(n, "COPYING")
}

// licenceFiles are the licence, notice and patent grant files directly in dir.
func licenceFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		n := strings.ToUpper(e.Name())
		if !e.Type().IsRegular() || strings.HasSuffix(n, ".GO") {
			continue
		}
		if isLicence(n) || strings.HasPrefix(n, "NOTICE") || strings.HasPrefix(n, "PATENTS") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files, nil
}

// quote adds a file as it is, in a fence longer than any it could hold.
func quote(out *bytes.Buffer, name, file string) error {
	text, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(text)) == 0 {
		return fmt.Errorf("%s is empty", file)
	}
	fence := "```"
	for bytes.Contains(text, []byte(fence)) {
		fence += "`"
	}
	fmt.Fprintf(out, "\n%s:\n\n%stext\n%s\n%s\n", name, fence, bytes.TrimRight(text, "\n"), fence)
	return nil
}

// checkPDFium fails unless the base file names the module the pin holds, so a new
// module can't ship with the old one's notices unread.
func checkPDFium(dir string, base []byte) error {
	b, err := os.ReadFile(filepath.Join(dir, pdfiumPin))
	if err != nil {
		return err
	}
	var pin struct {
		Module struct {
			SHA256 string `json:"sha256"`
		} `json:"module"`
	}
	if err := json.Unmarshal(b, &pin); err != nil {
		return fmt.Errorf("%s: %w", pdfiumPin, err)
	}
	if pin.Module.SHA256 == "" || !bytes.Contains(base, []byte(pin.Module.SHA256)) {
		return fmt.Errorf("the notices aren't for the pinned PDFium module %s: review its section and put that hash in it", pin.Module.SHA256)
	}
	return nil
}
