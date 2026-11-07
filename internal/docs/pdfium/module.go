// Package pdfium is omni's interface over PDFium, which reads and renders PDFs
// for the document worker. PDFium is compiled to WebAssembly and runs on
// wazero, inside the worker's own process, so no cgo enters the build and a
// broken PDF can reach no more than the module's own memory.
//
// Nothing here is the daemon's: only the document worker (package docs) starts
// an Engine, inside its sandbox. What an Engine returns is plain data in this
// package's types. Its errors carry a Kind and never the engine's own words,
// which arrive as WebAssembly stack traces and can name the document's bytes.
package pdfium

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// The module is kept compressed, as it came from go-pdfium and checked against
// pin.json, and is checked again every time it is loaded.
//
//go:embed pdfium.wasm.gz
var archive []byte

//go:embed pin.json
var pinJSON []byte

// Pin is what this build pins of the module.
type Pin struct {
	Module  Hashed `json:"module"`
	Archive Hashed `json:"archive"`
	Source  Source `json:"source"`
}

// Hashed is a file by name, SHA-256 and size.
type Hashed struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Source is where the module came from.
type Source struct {
	GoModule        string `json:"go_module"`
	GoModuleVersion string `json:"go_module_version"`
	GoModulePath    string `json:"go_module_path"`
	Build           string `json:"build"`
	BuildPatchesAt  string `json:"build_patches_at"`
	BuildConfig     string `json:"build_config"`
	Licence         string `json:"licence"`
	BuiltFromSource bool   `json:"built_from_source_by_omni"`
}

var pin = func() Pin {
	var p Pin
	if err := json.Unmarshal(pinJSON, &p); err != nil {
		panic(fmt.Sprintf("pdfium: pin.json: %v", err))
	}
	return p
}()

// Pinned is the module this build pins.
func Pinned() Pin { return pin }

// ErrNotPinned is a module that isn't the one this build pins.
var ErrNotPinned = errors.New("pdfium: the module isn't the one this build pins")

// Module is the pinned module, checked: the archive's hash, then the module's
// size and hash once it is inflated.
func Module() ([]byte, error) { return unpack(archive, pin) }

func unpack(gz []byte, p Pin) ([]byte, error) {
	if sum := sha256.Sum256(gz); hex.EncodeToString(sum[:]) != p.Archive.SHA256 || int64(len(gz)) != p.Archive.Size {
		return nil, ErrNotPinned
	}
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, ErrNotPinned
	}
	var out bytes.Buffer
	out.Grow(int(p.Module.Size))
	if _, err := io.Copy(&out, io.LimitReader(r, p.Module.Size+1)); err != nil {
		return nil, ErrNotPinned
	}
	module := out.Bytes()
	if sum := sha256.Sum256(module); int64(len(module)) != p.Module.Size || hex.EncodeToString(sum[:]) != p.Module.SHA256 {
		return nil, ErrNotPinned
	}
	return module, nil
}
