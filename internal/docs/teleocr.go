package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// TeleOCR is the local OCR model omni runs when a person turns on
// native.local_ocr (D80, DOC-27): about 1.2B parameters, Apache-2.0, run by a
// llama-server the person installed. DOC-27 measured it on an M1 Pro: 1% of
// characters wrong on bad scans, where tesseract got 65% wrong.
//
// Its files are pinned by hash. omni fetches them only when the person asks,
// after naming the model, its licence, where they come from and their size,
// and keeps a file only if its hash is the one pinned here.
var TeleOCR = OCRModel{
	Name:     "TeleOCR",
	Licence:  "Apache-2.0",
	Repo:     "nandraj/NaviDC-OCR-GGUF",
	Revision: "53dcb6bfd439ccd0f552e6667592f0653270f9c4",
	Files: []ModelFile{
		{Name: "NaviDC-OCR-Q4_K_M.gguf", Size: 484_216_960, SHA256: "b53172a41c528ca15f900f00b92a6f35bd9e03ba62a77ad52241ce4daabab5ab"},
		{Name: "NaviDC-OCR-mmproj-q8_0.gguf", Size: 842_193_952, SHA256: "240002b4a74b77066510de1f4a4395930a4a4ef31fc2d5c36fec2e7282f8d60e"},
	},
}

// OCRModel is a local OCR model's files, as omni fetches and checks them.
type OCRModel struct {
	Name, Licence string
	// Repo and Revision are where on Hugging Face the files come from: a full
	// commit, so the files can't change under the same name.
	Repo, Revision string
	// Files are the model's weights then its vision projector.
	Files []ModelFile
}

// ModelFile is one file of a model, pinned by its size and SHA-256.
type ModelFile struct {
	Name   string
	Size   int64
	SHA256 string
}

// Size is what fetching every file downloads.
func (m OCRModel) Size() int64 {
	var n int64
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

// Source is where the files come from, as a person reads it.
func (m OCRModel) Source() string {
	return fmt.Sprintf("huggingface.co/%s at revision %s", m.Repo, m.Revision[:8])
}

// URL is where a file is fetched from, under base (https://huggingface.co).
func (m OCRModel) URL(base string, f ModelFile) string {
	return strings.TrimSuffix(base, "/") + "/" + m.Repo + "/resolve/" + m.Revision + "/" + f.Name
}

// OCRModelDir is where omni keeps a local OCR model's files, in its own home.
// Nothing a session runs can reach it: only the model's own server reads it.
func OCRModelDir(omniHome string) string {
	return filepath.Join(omniHome, "models", "teleocr")
}

// verifiedName is the record of the files' hashes as omni last checked them,
// by size and modification time, so that a session's run need not read 1.3 GB
// to know they are the ones pinned.
const verifiedName = "verified.json"

type verifiedFile struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
	ModTime int64  `json:"mtime_ns"`
}

// Describe says what fetching the model downloads, for a person to say yes to.
func (m OCRModel) Describe(dir string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s, an OCR model (licence %s), from %s:\n", m.Name, m.Licence, m.Source())
	for _, f := range m.Files {
		fmt.Fprintf(&b, "  %s  %s\n", f.Name, sizeWords(f.Size))
	}
	fmt.Fprintf(&b, "%s in all, into %s. Each file is kept only if its SHA-256 is the one omni pins.\n", sizeWords(m.Size()), dir)
	return b.String()
}

// sizeWords is a size in decimal units, as a download page gives it.
func sizeWords(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.2f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.0f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%d bytes", n)
}

// Missing lists the model's files that aren't in dir as omni last checked
// them: absent, a different size, changed since, or never checked. Empty means
// every file is there and is the one pinned.
func (m OCRModel) Missing(dir string) []string {
	var rec []verifiedFile
	if data, err := os.ReadFile(filepath.Join(dir, verifiedName)); err == nil {
		json.Unmarshal(data, &rec)
	}
	var missing []string
	for _, f := range m.Files {
		fi, err := os.Stat(filepath.Join(dir, f.Name))
		ok := err == nil && fi.Mode().IsRegular() && fi.Size() == f.Size
		if ok {
			ok = false
			for _, r := range rec {
				if r.Name == f.Name && r.Size == f.Size && r.SHA256 == f.SHA256 && r.ModTime == fi.ModTime().UnixNano() {
					ok = true
				}
			}
		}
		if !ok {
			missing = append(missing, f.Name)
		}
	}
	return missing
}

// FetchOptions say where a model is fetched from and how it goes.
type FetchOptions struct {
	// BaseURL is where files are fetched from. Empty means https://huggingface.co.
	BaseURL string
	// Client fetches them. Nil means http.DefaultClient.
	Client *http.Client
	// Progress is told about each file. Nil says nothing.
	Progress io.Writer
}

// ErrHashMismatch is a file that isn't the one pinned.
var ErrHashMismatch = errors.New("its SHA-256 isn't the one omni pins")

// Fetch puts the model's files in dir, each only if its hash is the one
// pinned. A file already there that is the one pinned is kept, not fetched
// again; one that isn't is replaced. Call it only once a person has said yes to
// what Describe says.
func (m OCRModel) Fetch(ctx context.Context, dir string, o FetchOptions) error {
	if o.BaseURL == "" {
		o.BaseURL = "https://huggingface.co"
	}
	if o.Client == nil {
		o.Client = http.DefaultClient
	}
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var rec []verifiedFile
	for _, f := range m.Files {
		path := filepath.Join(dir, f.Name)
		if sum, err := fileSHA256(path, f.Size); err == nil && sum == f.SHA256 {
			fmt.Fprintf(o.Progress, "%s is already here, and is the one pinned.\n", f.Name)
		} else {
			fmt.Fprintf(o.Progress, "Fetching %s (%s)…\n", f.Name, sizeWords(f.Size))
			if err := m.fetchFile(ctx, o, f, path); err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
		}
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		rec = append(rec, verifiedFile{Name: f.Name, Size: f.Size, SHA256: f.SHA256, ModTime: fi.ModTime().UnixNano()})
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, verifiedName), data)
}

func (m OCRModel) fetchFile(ctx context.Context, o FetchOptions, f ModelFile, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.URL(o.BaseURL, f), nil)
	if err != nil {
		return err
	}
	resp, err := o.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	part := path + ".part"
	out, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(part)
	h := sha256.New()
	// One byte more than the file should have says it has more.
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, f.Size+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return err
	case n != f.Size:
		return fmt.Errorf("refused: it had %d bytes, not the %d pinned", n, f.Size)
	case hex.EncodeToString(h.Sum(nil)) != f.SHA256:
		return fmt.Errorf("refused: %w", ErrHashMismatch)
	}
	return os.Rename(part, path)
}

// fileSHA256 is a file's SHA-256, if it is a regular file of the size given.
func fileSHA256(path string, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() != size {
		return "", errors.New("not the size pinned")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
