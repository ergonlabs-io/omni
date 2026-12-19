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

	"github.com/ergonlabs-io/omni/internal/scratch"
)

// PDF is a PDF. Unlike the Office formats, no Node engine reads it: PDFium,
// compiled to WebAssembly, runs inside the worker itself (package pdfium),
// still under the worker's sandbox and limits. Only OpInventory, OpView,
// OpRead and OpRender take a PDF.
//
// FormatOf doesn't name PDF, so nothing that checks or changes Office
// documents takes a PDF; a Client call names one by its .pdf extension, and
// `omni doc read` and `omni doc render` take one.
const PDF Format = "pdf"

func isPDF(path string) bool { return strings.EqualFold(filepath.Ext(path), ".pdf") }

const (
	// DefaultPDFMemoryMiB caps the PDF engine's WebAssembly memory. Ordinary
	// files read well within it, and a stream that inflates to 400 MB stops
	// inside the engine at it.
	DefaultPDFMemoryMiB = 512
	// pdfReadPages is how many pages a read takes when it names none.
	pdfReadPages = maxPages
	// pdfRenderPages is how many pages a render draws when it names none.
	pdfRenderPages = 12
	// pdfViewPages bounds the pages one view reads; pdfActivePages the pages
	// whose links, annotations and fields an inventory looks at.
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
	// Encrypted is a PDF that is encrypted. Most open with no password.
	Encrypted bool `json:"encrypted,omitempty"`
	// Password says it opened with the password a person gave, which no part of
	// the result holds.
	Password bool `json:"password,omitempty"`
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
	// Signatures is how many signature fields it has, none of them verified;
	// Signed describes them.
	Signatures int            `json:"signatures,omitempty"`
	Signed     []PDFSignature `json:"signed,omitempty"`
	// Tagged is a PDF that says it is tagged: it has a structure tree that
	// gives a reading order, which may or may not match its pages.
	Tagged bool `json:"tagged,omitempty"`
	// Fields are its form's fields, with what they hold.
	Fields []PDFField `json:"fields,omitempty"`
	// Mentions are names of active content that omni's own scan found in the
	// file's bytes, where they aren't compressed: /OpenAction or /JavaScript
	// in a catalog, say, which PDFium has no call to list. A hint, not a list.
	Mentions []string `json:"mentions,omitempty"`
	// PagesChecked is how many pages' links and annotations were looked at.
	PagesChecked int `json:"pagesChecked"`
	// More is set when a list was cut short.
	More bool `json:"more,omitempty"`
}

// PDFSignature is a signature as the PDF describes it. omni checks none of
// it: not the signer, not the certificate, not the signature's bytes.
type PDFSignature struct {
	// SubFilter is how it is encoded, as "adbe.pkcs7.detached".
	SubFilter string `json:"subFilter,omitempty"`
	// Time is when it says it was made, as the PDF writes it.
	Time   string `json:"time,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Signed is how many bytes of the file it says it covers, from the start.
	Signed int `json:"signed"`
	// EditsAfter is how many times the file was saved again after it was
	// signed: revisions added past what it covers.
	EditsAfter int `json:"editsAfter"`
	// Odd says what is wrong with the range it covers, if anything: it doesn't
	// start at the file's start, runs past its end, or leaves bytes out that
	// aren't a later revision.
	Odd string `json:"odd,omitempty"`
}

// PDFField is a form field and what it holds.
type PDFField struct {
	Name string `json:"name"`
	// Type is "text", "check box", "radio button", "combo box", "list box",
	// "push button", "signature" or "other".
	Type  string `json:"type"`
	Value string `json:"value,omitempty"`
	// Checked is a check box or radio button that is on.
	Checked bool `json:"checked,omitempty"`
	// Page is the first page it is on, from 1.
	Page int `json:"page"`
	// Hidden is a field whose widget isn't shown or printed: a person filling
	// the form never sees it.
	Hidden   bool `json:"hidden,omitempty"`
	ReadOnly bool `json:"readOnly,omitempty"`
	Required bool `json:"required,omitempty"`
	// Options are the choices of a drop-down or list box, or the buttons of a
	// radio group by the name each is picked by.
	Options []string `json:"options,omitempty"`
}

// FormFill is one value for one field of a PDF form: text for a text field or
// a choice, On for a check box. A fill of a check box says so with IsOn.
type FormFill struct {
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
	On   bool   `json:"on,omitempty"`
	IsOn bool   `json:"isOn,omitempty"`
}

// FilledField says what became of a FormFill when the form couldn't be filled
// as asked: Problem is why, in a phrase, and Options the choices it has.
type FilledField struct {
	Name    string   `json:"name"`
	Problem string   `json:"problem,omitempty"`
	Options []string `json:"options,omitempty"`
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
	PageFacts
	Text string `json:"text"`
	// Cut is how many of the page's characters were too many to return.
	Cut int `json:"cut,omitempty"`
	// Failed says why the page couldn't be read, when it couldn't.
	Failed string `json:"failed,omitempty"`
}

// PageFacts is what omni found of one page of a PDF, besides its text: how
// much of the text layer is to be trusted to say what the page shows.
type PageFacts struct {
	Page int `json:"page"`
	// Width and Height are the page's size in points.
	Width  float64 `json:"width,omitempty"`
	Height float64 `json:"height,omitempty"`
	// Chars counts the characters the page's text layer draws, spaces and
	// the breaks the engine puts between words and lines left out.
	Chars int `json:"chars,omitempty"`
	// Unmapped is how many of them have no Unicode in their font, so the
	// engine guessed what they are; Implausible how many are characters text
	// isn't made of (private-use, unassigned or control characters).
	Unmapped    int `json:"unmapped,omitempty"`
	Implausible int `json:"implausible,omitempty"`
	// Picture is how much of the page, from 0 to 1, its largest image covers.
	Picture float64 `json:"picture,omitempty"`
	// Unreliable says why the text may not be what the page shows, as
	// Unmapped, Implausible, OCRLayer or NoTextLayer. Empty is a text layer
	// nothing found wrong with, which isn't the same as one that was checked
	// against the page.
	Unreliable []string `json:"unreliable,omitempty"`
	// Hidden counts the characters a person can't see, by omni's rules, and
	// Possibly those in a layer whose state omni couldn't read; HiddenWhy is
	// the codes found on the page, such as HiddenCoveredImage, in the order
	// hiddenCodes gives, with HiddenAnnotation for a hidden annotation.
	// Unchecked counts the characters whose drawing omni couldn't find, so
	// only their own colour, size and place were judged.
	Hidden    int      `json:"hidden,omitempty"`
	Possibly  int      `json:"possiblyHidden,omitempty"`
	HiddenWhy []string `json:"hiddenWhy,omitempty"`
	Unchecked int      `json:"unchecked,omitempty"`
	// Drawn says whether the page was compared with how it is drawn, as
	// DrawnChecked, DrawnUnchecked (being compared, not yet) or DrawnFailed;
	// empty is not asked. DrawnLines of its DrawnOf lines were compared.
	// NotDrawn counts the characters the page as drawn doesn't show,
	// Mismatched those where it shows other text, and ShownDrawn those the
	// rules call hidden that it shows.
	Drawn      string `json:"drawn,omitempty"`
	DrawnLines int    `json:"drawnLines,omitempty"`
	DrawnOf    int    `json:"drawnOf,omitempty"`
	NotDrawn   int    `json:"notDrawn,omitempty"`
	Mismatched int    `json:"mismatched,omitempty"`
	ShownDrawn int    `json:"shownDrawn,omitempty"`
}

// Why a page's text may not be what it shows.
const (
	// Unmapped: many of its characters' fonts give no Unicode for them.
	Unmapped = "unmapped"
	// Implausible: many of its characters aren't ones text is made of.
	Implausible = "implausible"
	// OCRLayer: the page is a picture, and its text a scanner's reading of
	// it, drawn invisibly over the picture or hidden under it.
	OCRLayer = "ocr"
	// NoTextLayer: the page is a picture with no text at all, as a scan is.
	NoTextLayer = "picture"
)

// pdfJob is what a PDF call needs besides the request.
type pdfJob struct {
	// Cache is the engine's compile cache: read-only for a call, and written
	// by the priming call, which reads no document.
	Cache     string `json:"cache,omitempty"`
	Prime     bool   `json:"prime,omitempty"`
	MemoryMiB int    `json:"memoryMiB"`
	// Key is the password a person gave for this file, used only if the file
	// still has its hash. It travels on the worker's stdin and nowhere else.
	Key *pdfKey `json:"key,omitempty"`
	// OCR is how the worker runs the OCR engine a person installed, for a
	// cross-check, and OCREnv all of its environment. Empty is none.
	OCR    []string `json:"ocr,omitempty"`
	OCREnv []string `json:"ocrEnv,omitempty"`
}

func validatePDF(req Request) error {
	switch {
	case req.Op != OpInventory && req.Op != OpView && req.Op != OpRead && req.Op != OpRender && req.Op != OpCrossCheck && req.Op != OpEdit:
		return errorf(Invalid, "A PDF can be listed, viewed, read, rendered, compared with how it is drawn and have its form filled, not otherwise changed.")
	case req.Op == OpEdit && (len(req.Fill) == 0 || len(req.Edits) > 0):
		return errorf(Invalid, "A PDF is changed by filling its form: an edit names the fields to fill.")
	case req.Op == OpEdit && req.Hash == "":
		return errorf(Invalid, "An edit names the hash of the view it was made from. Read the document first, then make the edit with that view's hash.")
	case req.Op != OpEdit && len(req.Fill) > 0:
		return errorf(Invalid, "Only an edit fills a form.")
	case req.Drawn != nil && req.Op != OpView && req.Op != OpRead && req.Op != OpRender:
		return errorf(Invalid, "Only a view, a read or a render is told what the drawn check found.")
	case req.Op == OpCrossCheck && len(req.Pages) > drawnPages:
		return errorf(Invalid, "A cross-check compares at most %d pages a call.", drawnPages)
	case req.Engine != BetterOffice:
		return errorf(Invalid, "A PDF is read by omni's PDF engine; there is no other to choose.")
	case req.Before != "" || req.DiffDeleted:
		return errorf(Invalid, "Only a check or diff compares a document with an earlier one.")
	case req.Offset < 0:
		return errorf(Invalid, "A view's offset is 0 or more.")
	case req.MaxPages < 0 || req.MaxPages > maxPages || req.Op != OpView && len(req.Pages) > maxPages:
		return errorf(Invalid, "A call can take at most %d pages of a PDF.", maxPages)
	case len(req.Pages) > pdfViewPages:
		return errorf(Invalid, "A view can name at most %d pages of a PDF.", pdfViewPages)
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
	var key *pdfKey
	if k, ok := c.opts.Passwords.key(req.Input); ok {
		key = &k
	}
	res, err := c.pdfCall(ctx, req, key)
	var e *Error
	if errors.As(err, &e) && (e.Kind == NeedsPassword || e.Kind == WrongPassword) {
		c.opts.Passwords.asked(c, req.Input, e.Hash, e.Kind == WrongPassword)
	}
	return res, err
}

// pdfCall is one call on a PDF, with the password for it, if a person gave one.
func (c *Client) pdfCall(ctx context.Context, req Request, key *pdfKey) (*Result, error) {
	if c.stage.closed() {
		return nil, errorf(Unavailable, "The document worker has stopped.")
	}
	// The cache is the stage's, not this call's: priming goes on to its own
	// limit if this call is cancelled, so the next call has it.
	cache := c.stage.pdfCacheDir(func(into string) error { return c.primePDF(context.WithoutCancel(ctx), into) })
	call, err := scratch.MkdirTemp(scratch.Doc)
	if err != nil {
		return nil, errorf(Unavailable, "The document worker couldn't make a directory for this call.")
	}
	job := &pdfJob{Cache: cache, MemoryMiB: c.opts.PDFMemoryMiB, Key: key}
	if req.Op == OpCrossCheck && len(c.opts.OCR) > 0 {
		job.OCR, job.OCREnv = c.opts.OCR, []string{"LANG=C.UTF-8", "OMP_THREAD_LIMIT=1"}
	}
	res, err := c.run(ctx, req, PDF, "", call, job)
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
	call, err := scratch.MkdirTemp(scratch.Doc)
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
