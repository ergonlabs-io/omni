package build

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

func packageManifest(file string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	r := tar.NewReader(z)
	var data []byte
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if h.Name != "package/package.json" {
			continue
		}
		if data != nil || h.Typeflag != tar.TypeReg || h.Size > 4<<20 {
			return nil, fmt.Errorf("invalid or duplicate package.json")
		}
		data, err = io.ReadAll(io.LimitReader(r, 4<<20))
		if err != nil {
			return nil, err
		}
	}
	if data == nil {
		return nil, fmt.Errorf("tarball has no package/package.json")
	}
	return data, nil
}

// writeNotices records every locked package, including foreign optional binaries
// excluded from this platform. Distributed licence texts remain in each package.
func writeNotices(dir string, p nodebundle.Pins, locked []nodebundle.Locked) error {
	var b strings.Builder
	fmt.Fprintf(&b, "omni document-engine third-party notices\n\nNode %s: see LICENSE.node in the Node runtime bundle it runs on, for Node and its bundled dependencies.\n", p.Node.Version)
	b.WriteString("Package licence texts and copyright notices are retained under node_modules.\n")
	fmt.Fprintf(&b, "Texts a package ships without, and the notices of what is compiled into its native and WASM files, are under %s/.\n", LicencesDir)
	b.WriteString("The following inventory includes all locked optional platform packages.\n\n")
	for _, l := range locked {
		if l.License == "" {
			return fmt.Errorf("%s has no licence for NOTICES", l.Name)
		}
		fmt.Fprintf(&b, "%s@%s: %s\n", l.Name, l.Version, l.License)
	}
	b.WriteString("\n@betteroffice/fonts contains metric-compatible font substitutes under Apache-2.0 and OFL-1.1.\nSee its bundled licence files for the font-specific copyright notices and terms.\n")
	return os.WriteFile(filepath.Join(dir, "NOTICES"), []byte(b.String()), 0o644)
}
