package docs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PDF is a PDF. Unlike the Office formats, no Node engine reads it: PDFium,
// compiled to WebAssembly, runs inside the worker itself (package pdfium),
// still under the worker's sandbox and limits. Only OpInventory, OpView,
// OpRead and OpRender take a PDF.
//
// FormatOf doesn't name PDF, so nothing that takes Office documents takes a
// PDF until it is made to; a Client call names one by its .pdf extension.
const PDF Format = "pdf"

func isPDF(path string) bool { return strings.EqualFold(filepath.Ext(path), ".pdf") }

const (
	// DefaultPDFMemoryMiB caps the PDF engine's WebAssembly memory. The spike
	// behind it found ordinary files read well within it, and a stream that
	// inflates to 400 MB stop inside the engine at it.
	DefaultPDFMemoryMiB = 512
	// pdfReadPages is how many pages a read takes when it names none.
	pdfReadPages = maxPages
	// pdfRenderPages is how many pages a render draws when it names none.
	pdfRenderPages = 12
	// pdfViewPages bounds the pages a view holds; pdfActivePages the pages
	// whose links and annotations an inventory looks at.
	pdfViewPages   = 1000
	pdfActivePages = 1000
	// pdfDPI is a render's resolution, lowered for a page that would come to
	// more than pdfMaxPixels.
	pdfDPI       = 150
	pdfMaxPixels = 16_000_000
	// pdfRestarts is how many fresh engines a call starts after the engine
	// traps on a page, before it gives up on the rest.
	pdfRestarts = 2
	// opPrime is the call that compiles the PDF engine into a cache. It reads
	// no document.
	opPrime Op = "prime-pdf"
)

// NeedsPassword: the PDF needs a password to open. Nothing was read.
const NeedsPassword Kind = "password"

// PDFInfo is what a PDF holds besides its text: what it says of itself, and its
// active and embedded content, listed and never run or extracted.
type PDFInfo struct {
	// Version is the PDF version, as "1.7", when the file says.
	Version string `json:"version,omitempty"`
	// Encrypted is a PDF that is encrypted and opened with no password, as most
	// encrypted PDFs do.
	Encrypted bool `json:"encrypted,omitempty"`
	// Form is "AcroForm", "XFA" or "XFA foreground", for a PDF with a form.
	Form string `json:"form,omitempty"`
	// XFA names the form's XFA packets. omni's PDF engine has no XFA support,
	// so they are never run.
	XFA []string `json:"xfa,omitempty"`
	// JavaScript is the document's named scripts, by name, hash and size. The
	// engine has no JavaScript support, so none ever runs.
	JavaScript []PDFScript `json:"javascript,omitempty"`
	// Actions are what links, the outline and pages do when followed or
	// opened, besides jumps within the document. None is ever followed here.
	Actions []PDFAction `json:"actions,omitempty"`
	// Attachments are the embedded files, by name. None is extracted.
	Attachments []string `json:"attachments,omitempty"`
	// Annotations counts annotations that act or embed, by kind.
	Annotations map[string]int `json:"annotations,omitempty"`
	// Signatures is how many signature fields it has, none of them verified.
	Signatures int `json:"signatures,omitempty"`
	// Mentions are names of active content that omni's own scan found in the
	// file's bytes, where they aren't compressed: /OpenAction or /JavaScript
	// in a catalog, say, which PDFium has no call to list. A hint, not a list.
	Mentions []string `json:"mentions,omitempty"`
	// PagesChecked is how many pages' links and annotations were looked at.
	PagesChecked int `json:"pagesChecked"`
	// More is set when a list was cut short.
	More bool `json:"more,omitempty"`
}

// PDFScript is a document-level script. Its text is never returned.
type PDFScript struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
}

// PDFAction is something a PDF does when a person follows or opens something.
type PDFAction struct {
	// Page is where it is, from 1; 0 is the outline.
	Page int `json:"page,omitempty"`
	// Where is "link", "outline", "page open" or "page close".
	Where string `json:"where"`
	// Kind is "uri", "launch", "remote document", "embedded document" or
	// "other", which includes JavaScript and form submission.
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
}

// PageText is one page of a PDF as the engine reads it, in its order. It is
// the text layer: what is drawn invisibly is in it too, unlabelled.
type PageText struct {
	Page int    `json:"page"`
	Text string `json:"text"`
	// Width and Height are the page's size in points.
	Width  float64 `json:"width,omitempty"`
	Height float64 `json:"height,omitempty"`
	// Cut is how much of the page's text, in bytes, was too long to return.
	Cut int `json:"cut,omitempty"`
	// Failed says why the page couldn't be read, when it couldn't.
	Failed string `json:"failed,omitempty"`
}

// pdfJob is what a PDF call needs besides the request.
type pdfJob struct {
	// Cache is the engine's compile cache: read-only for a call, and written
	// by the priming call, which reads no document.
	Cache     string `json:"cache,omitempty"`
	Prime     bool   `json:"prime,omitempty"`
	MemoryMiB int    `json:"memoryMiB"`
}

func validatePDF(req Request) error {
	switch {
	case req.Op != OpInventory && req.Op != OpView && req.Op != OpRead && req.Op != OpRender:
		return errorf(Invalid, "A PDF can be listed, viewed, read and rendered, not changed or checked.")
	case req.Engine != BetterOffice:
		return errorf(Invalid, "A PDF is read by omni's PDF engine; there is no other to choose.")
	case req.Before != "" || req.DiffDeleted:
		return errorf(Invalid, "Only a check or diff compares a document with an earlier one.")
	case req.Offset < 0:
		return errorf(Invalid, "A view's offset is 0 or more.")
	case req.MaxPages < 0 || req.MaxPages > maxPages || len(req.Pages) > maxPages:
		return errorf(Invalid, "A call can take at most %d pages of a PDF.", maxPages)
	}
	for _, p := range req.Pages {
		if p < 1 {
			return errorf(Invalid, "Pages are numbered from 1.")
		}
	}
	return nil
}

// limits are one call's time and memory.
type limits struct {
	timeout time.Duration
	maxRSS  int64
}

func (c *Client) limits() limits { return limits{c.opts.Timeout, c.opts.MaxRSS} }

// primeLimits are the priming call's: compiling the engine takes about 3 s and
// 350 MB, whatever a session's documents are given.
func primeLimits(l limits) limits {
	return limits{max(l.timeout, DefaultTimeout), max(l.maxRSS, DefaultMaxRSS)}
}

// doPDF is a call on a PDF: no Node engine to stage, the compiled PDF engine
// to read.
func (c *Client) doPDF(ctx context.Context, req Request) (*Result, error) {
	if c.stage.closed() {
		return nil, errorf(Unavailable, "The document worker has stopped.")
	}
	// The cache is the stage's, not this call's: priming goes on to its own
	// limit if this call is cancelled, so the next call has it.
	cache := c.stage.pdfCacheDir(func(into string) error { return c.primePDF(context.WithoutCancel(ctx), into) })
	call, err := os.MkdirTemp("", "omni-doc-")
	if err != nil {
		return nil, errorf(Unavailable, "The document worker couldn't make a directory for this call.")
	}
	res, err := c.run(ctx, req, PDF, "", call, &pdfJob{Cache: cache, MemoryMiB: c.opts.PDFMemoryMiB})
	if err != nil {
		os.RemoveAll(call)
		return nil, err
	}
	return res, nil
}

// primePDF runs the worker once, with no document, to compile the PDF engine
// into a cache in its own directory, then copies what it made into into, where
// the calls after it read it and can't change it.
func (c *Client) primePDF(ctx context.Context, into string) error {
	call, err := os.MkdirTemp("", "omni-doc-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(call)
	if call, err = filepath.EvalSymlinks(call); err != nil {
		return err
	}
	made := filepath.Join(call, "cache")
	res, err := c.run(ctx, Request{Op: opPrime}, PDF, "", call, &pdfJob{Cache: made, Prime: true, MemoryMiB: c.opts.PDFMemoryMiB})
	if err != nil {
		return err
	}
	res.Dir = ""
	return copyCache(made, into)
}

// copyCache copies a wazero compile cache: one directory named for wazero's
// version and platform, holding files named by 64 hex digits. Anything else in
// it is refused.
func copyCache(from, into string) error {
	subs, err := os.ReadDir(from)
	if err != nil || len(subs) != 1 || !subs[0].IsDir() || !strings.HasPrefix(subs[0].Name(), "wazero-") {
		return errors.New("docs: the PDF engine's cache isn't what wazero makes")
	}
	src, dst := filepath.Join(from, subs[0].Name()), filepath.Join(into, subs[0].Name())
	files, err := os.ReadDir(src)
	if err != nil || len(files) == 0 || len(files) > 4 {
		return errors.New("docs: the PDF engine's cache isn't what wazero makes")
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		name := f.Name()
		if !isHex64(name) || !f.Type().IsRegular() {
			return errors.New("docs: the PDF engine's cache isn't what wazero makes")
		}
		if err := copyFile(filepath.Join(src, name), filepath.Join(dst, name), 256<<20); err != nil {
			return err
		}
	}
	return nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func copyFile(from, to string, most int64) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	if info, err := in.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() > most {
		return fmt.Errorf("docs: %s isn't a cache file", filepath.Base(from))
	}
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o400)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(in, most)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
