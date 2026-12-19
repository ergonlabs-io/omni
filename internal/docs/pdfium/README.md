# The PDF engine

PDFium, compiled to WebAssembly, run on [wazero](https://wazero.io) through
[go-pdfium](https://github.com/klippa-app/go-pdfium) inside the document worker. No cgo, no
native library, nothing downloaded at run time. The worker (package `docs`) is the only caller,
and only inside its sandbox.

## What is pinned

[pin.json](pin.json) is compiled into omni. `pdfium.wasm.gz` is the module, compressed with
`gzip -9 -n`. Every time an engine starts, the archive's SHA-256 and size are checked, then the
module's once it is inflated. A module that doesn't match never compiles.

| | |
|---|---|
| Module | `pdfium.wasm`, 5,828,543 bytes, SHA-256 `e6f77e01dce34de05ad62515114152da580b64c23871e3e3e2afef3f7bb88ade` |
| Came from | go-pdfium v1.21.4, `internal/pdfium_wasm/pdfium.wasm`, byte for byte (`TestModuleIsGoPdfiums` checks it against the module cache) |
| Built by | go-pdfium's maintainer, from the `wasm-standalone` branch of [jerbob92/pdfium-binaries](https://github.com/jerbob92/pdfium-binaries/tree/wasm-standalone) (patches as of `e33a1ef`, 2026-08-23) |
| Build | Release, AGG renderer, **no V8 and no XFA**: the module can't run a PDF's JavaScript or XFA forms at all |
| Licences | PDFium Apache-2.0 and BSD-3-Clause; go-pdfium MIT; wazero Apache-2.0 |
| Reproduced by omni | **Not yet.** The module is trusted as go-pdfium's maintainer built it. Reproducing the build from source is a follow-up |

The module is kept here rather than taken from go-pdfium's own embed so that its hash can be
checked at launch: go-pdfium's copy is in an internal package. `webassembly.InitWithWASM` keeps
go-pdfium's copy out of the binary.

## How it runs

- **Nothing mounted, nothing printed.** The module gets an empty filesystem, and its stdout and
  stderr are discarded: the worker's stdout is its answer. Documents go in as bytes.
- **Memory is capped** (`Config.MemoryMiB`, 512 MiB by default, at most half the worker's
  memory limit). The module's memory is reserved up front, so it never moves and growing it never
  holds two copies. A content stream that inflates past the cap stops inside the engine: PDFium
  aborts when an allocation fails, the trap comes back as `Memory`, and the process stays well
  under the worker's own limit. A 400 MB flate bomb stops in about 0.1 s.
- **A trap ends the engine.** After any WebAssembly trap the engine is never used again; the
  worker starts a fresh one for the rest of the call, twice at most.
- **Errors carry a Kind, never words.** What PDFium and wazero say (WebAssembly stack traces,
  which can carry the document's bytes) stays inside `Error` for tests.
- **Forms are filled only by `FillForm`, and run nothing.** Naming a field's value needs PDFium's
  form environment, so `Active` starts one for a document with a form, with callbacks that do
  nothing, and ends it when done. `FillForm` uses the same environment to focus a field, type in
  it, tick it or pick a choice, as a person would, and saves the result incrementally (the
  original's bytes first, unchanged). Nothing is saved unless every field asked for took its value.
  No page or field action is ever done, and the module has no JavaScript or XFA to run.
- **A compile cache.** Compiling the module takes about 3 s and 340 MB. The daemon runs one
  priming call per stage, which reads no document, then copies the cache into omni's home, where
  every later call can read and run it and none can write it. A cached start is about 0.2 s and
  60 MB. A call that can't use the cache compiles the module itself.

## Changing the module

1. Update go-pdfium in `go.mod` to a release at least seven days old.
2. Copy its module: `gzip -9 -n -c "$(go list -m -f '{{.Dir}}' github.com/klippa-app/go-pdfium)/internal/pdfium_wasm/pdfium.wasm" > pdfium.wasm.gz`
3. Write both SHA-256s and sizes, the version and the build's patch commit into `pin.json`.
4. Review the PDFium section of [THIRD_PARTY_NOTICES.md](../../../THIRD_PARTY_NOTICES.md) for
   the libraries the new module has, and put the new module's SHA-256 in it. `make notices`
   fails until the hash there matches the pin.
5. `go test ./internal/docs/...`, which checks the pin against the archive and against go-pdfium.
