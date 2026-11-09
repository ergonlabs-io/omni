package pdfeval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// PublicManifest is manifest.json in a directory of public PDFs. Each file is
// pinned by SHA-256, so a corpus is the same bytes on every machine, and a
// file that changed is refused rather than read. A person's own document has
// no place here; only a file with a public source does.
type PublicManifest struct {
	Files []PublicFile `json:"files"`
}

// PublicFile is one pinned PDF and the questions asked of it.
type PublicFile struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	// Source says where the file is from (a URL and a licence), for the write-up.
	Source string `json:"source"`
	// Kind is "born-digital" or "scanned".
	Kind      string `json:"kind"`
	Questions []struct {
		Ask     string `json:"ask"`
		Key     string `json:"key"`
		Want    string `json:"want"`
		Literal bool   `json:"literal,omitempty"`
	} `json:"questions"`
}

// LoadPublic reads a directory of public PDFs, checking every file against its pin.
func LoadPublic(dir string) ([]Case, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m PublicManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("pdfeval: manifest.json: %w", err)
	}
	var cs []Case
	for _, f := range m.Files {
		if f.File != filepath.Base(f.File) || f.SHA256 == "" || len(f.Questions) == 0 {
			return nil, fmt.Errorf("pdfeval: manifest entry %q needs a plain file name, a sha256 and questions", f.File)
		}
		data, err := os.ReadFile(filepath.Join(dir, f.File))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != f.SHA256 {
			return nil, fmt.Errorf("pdfeval: %s is sha256 %s, but the manifest pins %s", f.File, got, f.SHA256)
		}
		c := Case{ID: "public-" + safeName(f.File), Kind: BornDigital, Data: data}
		if f.Kind == string(Scanned) {
			c.Kind, c.NeedsOCR = Scanned, true
		}
		for _, q := range f.Questions {
			c.Questions = append(c.Questions, Question{Ask: q.Ask, Key: q.Key, Want: q.Want, Literal: q.Literal})
		}
		cs = append(cs, c)
	}
	return cs, nil
}
