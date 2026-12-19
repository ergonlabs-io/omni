package pdfium

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"strings"
	"time"

	gopdfium "github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	pdferrors "github.com/klippa-app/go-pdfium/errors"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/structs"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

// Kind is what went wrong, in omni's terms.
type Kind int

const (
	// Failed is anything else: the engine refused, and said nothing more useful.
	Failed Kind = iota
	// Unreadable is a file the engine can't read as a PDF.
	Unreadable
	// Password is a PDF that needs a password to open.
	Password
	// Encryption is a PDF encrypted in a way the engine can't open.
	Encryption
	// Page is a page the document doesn't have.
	Page
	// Memory is the engine running out of the memory it is allowed.
	Memory
	// Trap is the engine stopping on a WebAssembly trap. The engine that
	// trapped is never used again.
	Trap
	// NotPinned is a module that isn't the one this build pins.
	NotPinned
)

var kindNames = [...]string{"failed", "unreadable", "password", "encryption", "page", "memory", "trap", "not pinned"}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "failed"
}

// Error is an engine error. Its text is only its Kind: what the engine said
// stays in it, for tests, and never reaches anyone else.
type Error struct {
	Kind Kind
	raw  error
}

func (e *Error) Error() string { return "pdfium: " + e.Kind.String() }

// KindOf is err's Kind, or Failed.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return Failed
}

// Raw is what the engine said, for tests.
func Raw(err error) string {
	var e *Error
	if errors.As(err, &e) && e.raw != nil {
		return e.raw.Error()
	}
	return ""
}

// Config is an Engine's limits and cache.
type Config struct {
	// CacheDir holds wazero's compiled form of the module, so that only the
	// first call compiles it (about 3 s and 340 MB; a cached start is about
	// 0.2 s and 60 MB). Empty compiles every time. A cache that can't be
	// used, such as one that is read-only and doesn't hold this module, is
	// passed over and the module is compiled.
	CacheDir string
	// MemoryMiB caps the module's memory. A document that needs more, such as
	// a stream that inflates past it, stops inside the engine with Memory.
	// The process holds about twice this. Zero is DefaultMemoryMiB.
	MemoryMiB int
}

// DefaultMemoryMiB is the module's memory when Config gives none.
const DefaultMemoryMiB = 512

// Engine is one PDFium instance. It isn't safe for concurrent use.
type Engine struct {
	pool   gopdfium.Pool
	inst   gopdfium.Pdfium
	cache  wazero.CompilationCache
	memory int
	broken error
	// peak is the most memory the module has held, in bytes, which tells a
	// trap from running out of memory.
	peak *uint64
}

// Start checks the module against the pin, compiles it (or loads it from the
// cache) and starts an instance with nothing mounted, no output and memory
// capped.
func Start(cfg Config) (*Engine, error) {
	module, err := Module()
	if err != nil {
		return nil, &Error{Kind: NotPinned, raw: err}
	}
	if cfg.MemoryMiB <= 0 {
		cfg.MemoryMiB = DefaultMemoryMiB
	}
	// 64 KiB pages, and a 32-bit module can have no more than 65536 of them.
	pages := uint32(min(cfg.MemoryMiB*16, 65536))
	runtime := func(cache wazero.CompilationCache) wazero.RuntimeConfig {
		// The module lowers setjmp and longjmp to WebAssembly exceptions, so
		// without that feature every call fails.
		rc := wazero.NewRuntimeConfig().
			WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
			WithMemoryLimitPages(pages)
		if cache != nil {
			rc = rc.WithCompilationCache(cache)
		}
		return rc
	}
	e := &Engine{memory: cfg.MemoryMiB, peak: new(uint64)}
	ctx := experimental.WithMemoryAllocator(context.Background(), allocator{peak: e.peak, limit: uint64(pages) << 16})
	if cfg.CacheDir != "" {
		if c, err := wazero.NewCompilationCacheWithDir(cfg.CacheDir); err == nil {
			e.cache = c
		}
	}
	init := func(cache wazero.CompilationCache) (gopdfium.Pool, error) {
		return webassembly.InitWithWASM(webassembly.Config{
			Context: ctx,
			MinIdle: 1, MaxIdle: 1, MaxTotal: 1,
			WASM: module,
			// Nothing of the machine's files: documents come in as bytes.
			FSConfig:      wazero.NewFSConfig(),
			RuntimeConfig: runtime(cache),
			// The worker's stdout is its answer; the engine says nothing on it.
			Stdout: io.Discard,
			Stderr: io.Discard,
		})
	}
	e.pool, err = init(e.cache)
	if err != nil && e.cache != nil {
		e.cache.Close(context.Background())
		e.cache = nil
		e.pool, err = init(nil)
	}
	if err != nil {
		e.Close()
		return nil, &Error{Kind: Failed, raw: err}
	}
	if e.inst, err = e.pool.GetInstance(30 * time.Second); err != nil {
		e.Close()
		return nil, &Error{Kind: Failed, raw: err}
	}
	return e, nil
}

// MemoryMiB is the engine's memory cap.
func (e *Engine) MemoryMiB() int { return e.memory }

// Broken reports whether the engine trapped and can't be used again.
func (e *Engine) Broken() bool { return e.broken != nil }

// Close stops the engine. It can be called more than once.
func (e *Engine) Close() {
	if e.inst != nil {
		func() {
			defer func() { _ = recover() }()
			e.inst.Close()
		}()
		e.inst = nil
	}
	if e.pool != nil {
		func() {
			defer func() { _ = recover() }()
			e.pool.Close()
		}()
		e.pool = nil
	}
	if e.cache != nil {
		e.cache.Close(context.Background())
		e.cache = nil
	}
}

// guard runs one engine call. A panic in the wrapper is a trap, and an error
// that is a trap breaks the engine for good: its memory may be anything now.
func (e *Engine) guard(f func() error) (err error) {
	if e.broken != nil {
		return &Error{Kind: Trap, raw: e.broken}
	}
	if e.inst == nil {
		return &Error{Kind: Failed, raw: errors.New("engine closed")}
	}
	defer func() {
		if r := recover(); r != nil {
			err = classify(fmt.Errorf("panic: %v", r))
			if k := KindOf(err); k != Memory {
				err = &Error{Kind: Trap, raw: fmt.Errorf("panic: %v", r)}
			}
		}
		if k := KindOf(err); err != nil && (k == Trap || k == Memory) {
			// PDFium aborts when an allocation fails, which traps as unreachable:
			// a trap near the cap is the cap.
			if k == Trap && *e.peak >= uint64(e.memory)<<20*3/4 {
				var trapped *Error
				errors.As(err, &trapped)
				err = &Error{Kind: Memory, raw: trapped.raw}
			}
			e.broken = err
		}
	}()
	if err := f(); err != nil {
		return classify(err)
	}
	return nil
}

// allocator backs the module's memory and keeps the most it held, which tells
// a trap from running out of memory. It reserves the cap at the start, so the
// memory never moves and growing it never holds two copies: pages the module
// never touches are never resident.
type allocator struct {
	peak  *uint64
	limit uint64
}

func (a allocator) Allocate(capacity, most uint64) experimental.LinearMemory {
	return &linear{buf: make([]byte, 0, max(capacity, min(most, a.limit))), peak: a.peak}
}

type linear struct {
	buf  []byte
	peak *uint64
}

func (l *linear) Reallocate(size uint64) []byte {
	if size > uint64(cap(l.buf)) {
		grown := make([]byte, size)
		copy(grown, l.buf)
		l.buf = grown
	}
	l.buf = l.buf[:size]
	*l.peak = max(*l.peak, size)
	return l.buf
}

func (l *linear) Free() { l.buf = nil }

// classify names an error from go-pdfium or wazero.
func classify(err error) error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	switch {
	case errors.Is(err, pdferrors.ErrPassword):
		return &Error{Kind: Password, raw: err}
	case errors.Is(err, pdferrors.ErrSecurity):
		return &Error{Kind: Encryption, raw: err}
	case errors.Is(err, pdferrors.ErrFormat), errors.Is(err, pdferrors.ErrFile):
		return &Error{Kind: Unreadable, raw: err}
	case errors.Is(err, pdferrors.ErrPage):
		return &Error{Kind: Page, raw: err}
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "out of memory"), strings.Contains(msg, "could not allocate"),
		strings.Contains(msg, "memory limit"), strings.Contains(msg, "could not create a bitmap"),
		strings.Contains(msg, "too large"), strings.Contains(msg, "malloc"):
		return &Error{Kind: Memory, raw: err}
	case strings.Contains(msg, "wasm error"), strings.Contains(msg, "wasm stack trace"),
		strings.Contains(msg, "module closed"), strings.Contains(msg, "panic"),
		strings.Contains(msg, "unreachable"):
		// An abort in the module is how PDFium stops when an allocation fails
		// and it can't go on: the trap says unreachable either way.
		return &Error{Kind: Trap, raw: err}
	}
	return &Error{Kind: Failed, raw: err}
}

// Document is an open PDF.
type Document struct {
	e     *Engine
	ref   references.FPDF_DOCUMENT
	Pages int
}

// Open opens a PDF from its bytes. An encrypted PDF opens with password,
// which may be empty: most encrypted PDFs need none to read.
func (e *Engine) Open(data []byte, password string) (*Document, error) {
	d := &Document{e: e}
	err := e.guard(func() error {
		req := &requests.OpenDocument{File: &data}
		if password != "" {
			req.Password = &password
		}
		r, err := e.inst.OpenDocument(req)
		if err != nil {
			return err
		}
		d.ref = r.Document
		n, err := e.inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: d.ref})
		if err != nil {
			return err
		}
		d.Pages = n.PageCount
		return nil
	})
	if err != nil {
		if d.ref != "" {
			d.Close()
		}
		return nil, err
	}
	return d, nil
}

// Close closes the document. It is safe on a broken engine.
func (d *Document) Close() {
	if d.ref == "" || d.e.broken != nil || d.e.inst == nil {
		return
	}
	_ = d.e.guard(func() error {
		_, err := d.e.inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: d.ref})
		return err
	})
	d.ref = ""
}

// Info is what the document says about itself.
type Info struct {
	Pages int
	// Version is the PDF version, as 17 for 1.7; 0 when the file doesn't say.
	Version int
	// Encrypted is a document that has encryption, opened here without a password.
	Encrypted bool
	// SecurityRevision is the standard security handler's revision, or -1.
	SecurityRevision int
	// Form is "", "AcroForm", "XFA" or "XFA foreground".
	Form string
	// XFA names the XFA packets. They are never run.
	XFA []string
	// Signatures is how many signature fields the document has. They are not
	// verified here.
	Signatures int
	// Signed describes the first MaxListed of them.
	Signed []Signature
	// Tagged is a document that says it is tagged: it has a structure tree
	// for its reading order, which may or may not match its pages.
	Tagged bool
}

// Signature is what a signature says of itself. Nothing in it is checked:
// not the signer, not the certificate, not that it covers what it says.
type Signature struct {
	// SubFilter is how it is encoded, as "adbe.pkcs7.detached".
	SubFilter string
	// Time is when it says it was made, as the PDF writes it ("D:2026...").
	Time   string
	Reason string
	// ByteRange is the parts of the file it says it signs: pairs of offset
	// and length, usually two.
	ByteRange []int
}

// Info reads what the document says about itself.
func (d *Document) Info() (Info, error) {
	in := Info{Pages: d.Pages, SecurityRevision: -1}
	inst := d.e.inst
	err := d.e.guard(func() error {
		if v, err := inst.FPDF_GetFileVersion(&requests.FPDF_GetFileVersion{Document: d.ref}); err == nil {
			in.Version = v.FileVersion
		}
		if r, err := inst.FPDF_GetSecurityHandlerRevision(&requests.FPDF_GetSecurityHandlerRevision{Document: d.ref}); err == nil {
			in.SecurityRevision = r.SecurityHandlerRevision
			in.Encrypted = r.SecurityHandlerRevision >= 0
		}
		if f, err := inst.FPDF_GetFormType(&requests.FPDF_GetFormType{Document: d.ref}); err == nil {
			in.Form = map[enums.FPDF_FORMTYPE]string{
				enums.FPDF_FORMTYPE_ACRO_FORM:      "AcroForm",
				enums.FPDF_FORMTYPE_XFA_FULL:       "XFA",
				enums.FPDF_FORMTYPE_XFA_FOREGROUND: "XFA foreground",
			}[f.FormType]
		}
		if c, err := inst.FPDF_GetXFAPacketCount(&requests.FPDF_GetXFAPacketCount{Document: d.ref}); err == nil {
			for i := 0; i < min(c.Count, MaxListed); i++ {
				if n, err := inst.FPDF_GetXFAPacketName(&requests.FPDF_GetXFAPacketName{Document: d.ref, Index: i}); err == nil {
					in.XFA = append(in.XFA, clip(n.Name))
				}
			}
		}
		if s, err := inst.FPDF_GetSignatureCount(&requests.FPDF_GetSignatureCount{Document: d.ref}); err == nil {
			in.Signatures = s.Count
			for i := 0; i < min(s.Count, MaxListed); i++ {
				o, err := inst.FPDF_GetSignatureObject(&requests.FPDF_GetSignatureObject{Document: d.ref, Index: i})
				if err != nil {
					continue
				}
				var sig Signature
				if r, err := inst.FPDFSignatureObj_GetSubFilter(&requests.FPDFSignatureObj_GetSubFilter{Signature: o.Signature}); err == nil && r.SubFilter != nil {
					sig.SubFilter = clip(*r.SubFilter)
				}
				if r, err := inst.FPDFSignatureObj_GetTime(&requests.FPDFSignatureObj_GetTime{Signature: o.Signature}); err == nil && r.Time != nil {
					sig.Time = clip(*r.Time)
				}
				if r, err := inst.FPDFSignatureObj_GetReason(&requests.FPDFSignatureObj_GetReason{Signature: o.Signature}); err == nil && r.Reason != nil {
					sig.Reason = clip(*r.Reason)
				}
				if r, err := inst.FPDFSignatureObj_GetByteRange(&requests.FPDFSignatureObj_GetByteRange{Signature: o.Signature}); err == nil {
					sig.ByteRange = r.ByteRange[:min(len(r.ByteRange), 16)]
				}
				in.Signed = append(in.Signed, sig)
			}
		}
		if t, err := inst.FPDFCatalog_IsTagged(&requests.FPDFCatalog_IsTagged{Document: d.ref}); err == nil {
			in.Tagged = t.IsTagged
		}
		return nil
	})
	return in, err
}

// MaxListed bounds each list Active and Info make.
const MaxListed = 200

// maxName bounds a name or target the document gives.
const maxName = 1000

func clip(s string) string {
	if len(s) > maxName {
		s = s[:maxName]
		for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
			s = s[:len(s)-1]
		}
		if len(s) > 0 && s[len(s)-1] >= 0x80 {
			s = s[:len(s)-1]
		}
	}
	return s
}

// Script is a document-level JavaScript action, by name, hash and size. Its
// text never leaves the engine's caller.
type Script struct {
	Name   string
	SHA256 string
	Size   int
}

// Action is something the document does when a person follows or opens
// something. In-document jumps aren't listed.
type Action struct {
	// Page is where it is, from 1; 0 is the document's outline.
	Page int
	// Where is "link", "outline", "page open" or "page close".
	Where string
	// Kind is "uri", "launch", "remote document", "embedded document" or
	// "other", which is any action PDFium doesn't name, JavaScript included.
	Kind string
	// Target is the URI or file it names, if any.
	Target string
}

// Active is the document's active and embedded content, listed, never run or
// extracted.
type Active struct {
	JavaScript  []Script
	Actions     []Action
	Attachments []string
	// Annotations counts annotations that act or embed, by kind: "file
	// attachment", "media", "form field".
	Annotations map[string]int
	// Fields are the form's fields, by name, on the pages looked at.
	Fields []Field
	// PagesChecked is how many pages' links and annotations were looked at.
	PagesChecked int
	// More is set when a list was cut at MaxListed.
	More bool
}

// Active lists the document's active content, looking at no more than
// maxPages pages' links and annotations.
func (d *Document) Active(maxPages int) (Active, error) {
	a := Active{Annotations: map[string]int{}}
	inst := d.e.inst
	seen := map[string]int{}
	add := func(act Action) {
		if len(a.Actions) >= MaxListed {
			a.More = true
			return
		}
		a.Actions = append(a.Actions, act)
	}
	action := func(ref references.FPDF_ACTION, page int, where string) {
		t, err := inst.FPDFAction_GetType(&requests.FPDFAction_GetType{Action: ref})
		if err != nil {
			return
		}
		act := Action{Page: page, Where: where}
		switch t.Type {
		case enums.FPDF_ACTION_ACTION_GOTO:
			return
		case enums.FPDF_ACTION_ACTION_URI:
			act.Kind = "uri"
			if u, err := inst.FPDFAction_GetURIPath(&requests.FPDFAction_GetURIPath{Document: d.ref, Action: ref}); err == nil && u.URIPath != nil {
				act.Target = clip(*u.URIPath)
			}
		case enums.FPDF_ACTION_ACTION_LAUNCH, enums.FPDF_ACTION_ACTION_REMOTEGOTO, enums.FPDF_ACTION_ACTION_EMBEDDEDGOTO:
			act.Kind = map[enums.FPDF_ACTION_ACTION]string{
				enums.FPDF_ACTION_ACTION_LAUNCH:       "launch",
				enums.FPDF_ACTION_ACTION_REMOTEGOTO:   "remote document",
				enums.FPDF_ACTION_ACTION_EMBEDDEDGOTO: "embedded document",
			}[t.Type]
			if f, err := inst.FPDFAction_GetFilePath(&requests.FPDFAction_GetFilePath{Action: ref}); err == nil && f.FilePath != nil {
				act.Target = clip(*f.FilePath)
			}
		default:
			act.Kind = "other"
		}
		add(act)
	}
	var form *references.FPDF_FORMHANDLE
	defer func() {
		if form != nil && d.e.broken == nil {
			_ = d.e.guard(func() error {
				_, err := inst.FPDFDOC_ExitFormFillEnvironment(&requests.FPDFDOC_ExitFormFillEnvironment{FormHandle: *form})
				return err
			})
		}
	}()
	err := d.e.guard(func() error {
		form = d.formHandle()
		if c, err := inst.FPDFDoc_GetJavaScriptActionCount(&requests.FPDFDoc_GetJavaScriptActionCount{Document: d.ref}); err == nil {
			for i := 0; i < c.JavaScriptActionCount; i++ {
				if i >= MaxListed {
					a.More = true
					break
				}
				js, err := inst.FPDFDoc_GetJavaScriptAction(&requests.FPDFDoc_GetJavaScriptAction{Document: d.ref, Index: i})
				if err != nil {
					continue
				}
				s := Script{}
				if n, err := inst.FPDFJavaScriptAction_GetName(&requests.FPDFJavaScriptAction_GetName{JavaScriptAction: js.JavaScriptAction}); err == nil {
					s.Name = clip(n.Name)
				}
				if sc, err := inst.FPDFJavaScriptAction_GetScript(&requests.FPDFJavaScriptAction_GetScript{JavaScriptAction: js.JavaScriptAction}); err == nil {
					sum := sha256.Sum256([]byte(sc.Script))
					s.SHA256, s.Size = hex.EncodeToString(sum[:]), len(sc.Script)
				}
				inst.FPDFDoc_CloseJavaScriptAction(&requests.FPDFDoc_CloseJavaScriptAction{JavaScriptAction: js.JavaScriptAction})
				a.JavaScript = append(a.JavaScript, s)
			}
		}
		if c, err := inst.FPDFDoc_GetAttachmentCount(&requests.FPDFDoc_GetAttachmentCount{Document: d.ref}); err == nil {
			for i := 0; i < c.AttachmentCount; i++ {
				if i >= MaxListed {
					a.More = true
					break
				}
				at, err := inst.FPDFDoc_GetAttachment(&requests.FPDFDoc_GetAttachment{Document: d.ref, Index: i})
				if err != nil {
					continue
				}
				name := ""
				if n, err := inst.FPDFAttachment_GetName(&requests.FPDFAttachment_GetName{Attachment: at.Attachment}); err == nil {
					name = clip(n.Name)
				}
				a.Attachments = append(a.Attachments, name)
			}
		}
		// The outline, breadth first and bounded: a loop in it ends at the bound.
		var queue []*references.FPDF_BOOKMARK
		queue = append(queue, nil)
		for seen := 0; len(queue) > 0 && seen < 4*MaxListed; {
			parent := queue[0]
			queue = queue[1:]
			c, err := inst.FPDFBookmark_GetFirstChild(&requests.FPDFBookmark_GetFirstChild{Document: d.ref, Bookmark: parent})
			if err != nil || c.Bookmark == nil {
				continue
			}
			for b := c.Bookmark; b != nil && seen < 4*MaxListed; seen++ {
				if act, err := inst.FPDFBookmark_GetAction(&requests.FPDFBookmark_GetAction{Bookmark: *b}); err == nil && act.Action != nil {
					action(*act.Action, 0, "outline")
				}
				queue = append(queue, b)
				n, err := inst.FPDFBookmark_GetNextSibling(&requests.FPDFBookmark_GetNextSibling{Document: d.ref, Bookmark: *b})
				if err != nil {
					break
				}
				b = n.Bookmark
			}
		}
		return nil
	})
	if err != nil {
		return a, err
	}
	for i := 0; i < min(d.Pages, maxPages); i++ {
		if err := d.e.guard(func() error { return d.pageActive(i, &a, action, form, seen) }); err != nil {
			if k := KindOf(err); k == Trap || k == Memory {
				return a, err
			}
		}
		a.PagesChecked = i + 1
	}
	return a, nil
}

func (d *Document) pageActive(i int, a *Active, action func(references.FPDF_ACTION, int, string), form *references.FPDF_FORMHANDLE, seen map[string]int) error {
	inst := d.e.inst
	lp, err := inst.FPDF_LoadPage(&requests.FPDF_LoadPage{Document: d.ref, Index: i})
	if err != nil {
		return err
	}
	defer inst.FPDF_ClosePage(&requests.FPDF_ClosePage{Page: lp.Page})
	pg := requests.Page{ByReference: &lp.Page}
	if form != nil {
		// Binds the page's widgets to the form, without which a check box
		// reads as off. It runs nothing: page actions are never done.
		if _, err := inst.FORM_OnAfterLoadPage(&requests.FORM_OnAfterLoadPage{Page: pg, FormHandle: *form}); err == nil {
			defer inst.FORM_OnBeforeClosePage(&requests.FORM_OnBeforeClosePage{Page: pg, FormHandle: *form})
		}
	}
	for _, t := range []struct {
		aa    enums.FPDF_PAGE_AACTION
		where string
	}{{enums.FPDF_PAGE_AACTION_OPEN, "page open"}, {enums.FPDF_PAGE_AACTION_CLOSE, "page close"}} {
		if r, err := inst.FPDF_GetPageAAction(&requests.FPDF_GetPageAAction{Page: pg, AAType: t.aa}); err == nil && r.Action != nil {
			action(*r.Action, i+1, t.where)
		}
	}
	for pos, n := 0, 0; n < MaxListed; n++ {
		l, err := inst.FPDFLink_Enumerate(&requests.FPDFLink_Enumerate{Page: pg, StartPos: pos})
		if err != nil || l.Link == nil {
			break
		}
		if act, err := inst.FPDFLink_GetAction(&requests.FPDFLink_GetAction{Link: *l.Link}); err == nil && act.Action != nil {
			action(*act.Action, i+1, "link")
		}
		if l.NextStartPos == nil || *l.NextStartPos <= pos {
			break
		}
		pos = *l.NextStartPos
	}
	c, err := inst.FPDFPage_GetAnnotCount(&requests.FPDFPage_GetAnnotCount{Page: pg})
	if err != nil {
		return nil
	}
	for k := 0; k < min(c.Count, 10*MaxListed); k++ {
		an, err := inst.FPDFPage_GetAnnot(&requests.FPDFPage_GetAnnot{Page: pg, Index: k})
		if err != nil {
			continue
		}
		if s, err := inst.FPDFAnnot_GetSubtype(&requests.FPDFAnnot_GetSubtype{Annotation: an.Annotation}); err == nil {
			switch s.Subtype {
			case enums.FPDF_ANNOT_SUBTYPE_FILEATTACHMENT:
				a.Annotations["file attachment"]++
			case enums.FPDF_ANNOT_SUBTYPE_SOUND, enums.FPDF_ANNOT_SUBTYPE_MOVIE, enums.FPDF_ANNOT_SUBTYPE_SCREEN,
				enums.FPDF_ANNOT_SUBTYPE_RICHMEDIA, enums.FPDF_ANNOT_SUBTYPE_THREED:
				a.Annotations["media"]++
			case enums.FPDF_ANNOT_SUBTYPE_WIDGET, enums.FPDF_ANNOT_SUBTYPE_XFAWIDGET:
				a.Annotations["form field"]++
				if form != nil {
					d.field(*form, an.Annotation, i+1, a, seen)
				}
			}
		}
		inst.FPDFPage_CloseAnnot(&requests.FPDFPage_CloseAnnot{Annotation: an.Annotation})
	}
	return nil
}

// Field is one form field: what a person filling the form sees in it, and
// what it says of itself.
type Field struct {
	Name string
	// Type is "text", "check box", "radio button", "combo box", "list box",
	// "push button", "signature" or "other".
	Type  string
	Value string
	// Checked is a check box or radio button that is on.
	Checked bool
	// Page is the first page it is on, from 1.
	Page int
	// Hidden is a field whose widget isn't shown or printed.
	Hidden   bool
	ReadOnly bool
	Required bool
	// Options are the choices of a drop-down or list box, and the export
	// values of a radio group's buttons.
	Options []string
}

var fieldTypes = map[enums.FPDF_FORMFIELD_TYPE]string{
	enums.FPDF_FORMFIELD_TYPE_TEXTFIELD: "text", enums.FPDF_FORMFIELD_TYPE_XFA_TEXTFIELD: "text",
	enums.FPDF_FORMFIELD_TYPE_CHECKBOX: "check box", enums.FPDF_FORMFIELD_TYPE_XFA_CHECKBOX: "check box",
	enums.FPDF_FORMFIELD_TYPE_RADIOBUTTON: "radio button",
	enums.FPDF_FORMFIELD_TYPE_COMBOBOX:    "combo box", enums.FPDF_FORMFIELD_TYPE_XFA_COMBOBOX: "combo box",
	enums.FPDF_FORMFIELD_TYPE_LISTBOX: "list box", enums.FPDF_FORMFIELD_TYPE_XFA_LISTBOX: "list box",
	enums.FPDF_FORMFIELD_TYPE_PUSHBUTTON: "push button", enums.FPDF_FORMFIELD_TYPE_XFA_PUSHBUTTON: "push button",
	enums.FPDF_FORMFIELD_TYPE_SIGNATURE: "signature", enums.FPDF_FORMFIELD_TYPE_XFA_SIGNATURE: "signature",
}

// formHandle starts PDFium's form environment, which naming a field's value
// needs, for a document with a form. Its callbacks do nothing: no field is
// ever focused, filled or acted on, and the engine has no JavaScript or XFA.
func (d *Document) formHandle() *references.FPDF_FORMHANDLE {
	inst := d.e.inst
	if f, err := inst.FPDF_GetFormType(&requests.FPDF_GetFormType{Document: d.ref}); err != nil || f.FormType == enums.FPDF_FORMTYPE_NONE {
		return nil
	}
	h, err := inst.FPDFDOC_InitFormFillEnvironment(&requests.FPDFDOC_InitFormFillEnvironment{Document: d.ref, FormFillInfo: structs.FPDF_FORMFILLINFO{
		FFI_Invalidate:         func(references.FPDF_PAGE, float64, float64, float64, float64) {},
		FFI_SetCursor:          func(enums.FXCT) {},
		FFI_SetTimer:           func(int, func(int)) int { return 0 },
		FFI_KillTimer:          func(int) {},
		FFI_GetLocalTime:       func() structs.FPDF_SYSTEMTIME { return structs.FPDF_SYSTEMTIME{} },
		FFI_GetPage:            func(references.FPDF_DOCUMENT, int) *references.FPDF_PAGE { return nil },
		FFI_GetRotation:        func(references.FPDF_PAGE) enums.FPDF_PAGE_ROTATION { return 0 },
		FFI_ExecuteNamedAction: func(string) {},
		// Focusing a field to type in it calls these, and PDFium dereferences
		// them whether or not anyone listens.
		FFI_SetTextFieldFocus:  func(string, bool) {},
		FFI_OnChange:           func() {},
		FFI_OutputSelectedRect: func(references.FPDF_PAGE, float64, float64, float64, float64) {},
	}})
	if err != nil {
		return nil
	}
	return &h.FormHandle
}

// field adds the widget's field, once per name: the widgets of one radio
// group, or of a field shown on several pages, share it.
func (d *Document) field(form references.FPDF_FORMHANDLE, an references.FPDF_ANNOTATION, page int, a *Active, seen map[string]int) {
	inst := d.e.inst
	f := Field{Page: page, Type: "other"}
	if n, err := inst.FPDFAnnot_GetFormFieldName(&requests.FPDFAnnot_GetFormFieldName{FormHandle: form, Annotation: an}); err == nil {
		f.Name = clip(n.FormFieldName)
	}
	if t, err := inst.FPDFAnnot_GetFormFieldType(&requests.FPDFAnnot_GetFormFieldType{FormHandle: form, Annotation: an}); err == nil {
		if name, ok := fieldTypes[t.FormFieldType]; ok {
			f.Type = name
		}
	}
	if f.Type == "check box" || f.Type == "radio button" {
		if c, err := inst.FPDFAnnot_IsChecked(&requests.FPDFAnnot_IsChecked{FormHandle: form, Annotation: an}); err == nil {
			f.Checked = c.IsChecked
		}
	}
	if f.Type == "radio button" {
		if ev, err := inst.FPDFAnnot_GetFormFieldExportValue(&requests.FPDFAnnot_GetFormFieldExportValue{FormHandle: form, Annotation: an}); err == nil && ev.Value != "" {
			if k, ok := seen[f.Name]; ok {
				a.Fields[k].Options = append(a.Fields[k].Options, clip(ev.Value))
			} else {
				f.Options = []string{clip(ev.Value)}
			}
		}
	}
	if k, ok := seen[f.Name]; ok {
		a.Fields[k].Checked = a.Fields[k].Checked || f.Checked
		return
	}
	if f.Type == "combo box" || f.Type == "list box" {
		if c, err := inst.FPDFAnnot_GetOptionCount(&requests.FPDFAnnot_GetOptionCount{FormHandle: form, Annotation: an}); err == nil {
			for i := 0; i < min(c.OptionCount, MaxListed); i++ {
				if l, err := inst.FPDFAnnot_GetOptionLabel(&requests.FPDFAnnot_GetOptionLabel{FormHandle: form, Annotation: an, Index: i}); err == nil {
					f.Options = append(f.Options, clip(l.OptionLabel))
				}
			}
		}
	}
	if len(a.Fields) >= MaxListed {
		a.More = true
		return
	}
	if v, err := inst.FPDFAnnot_GetFormFieldValue(&requests.FPDFAnnot_GetFormFieldValue{FormHandle: form, Annotation: an}); err == nil {
		f.Value = clip(v.FormFieldValue)
	}
	if fl, err := inst.FPDFAnnot_GetFlags(&requests.FPDFAnnot_GetFlags{Annotation: an}); err == nil {
		f.Hidden = fl.Flags&(enums.FPDF_ANNOT_FLAG_HIDDEN|enums.FPDF_ANNOT_FLAG_NOVIEW) != 0
	}
	if fl, err := inst.FPDFAnnot_GetFormFieldFlags(&requests.FPDFAnnot_GetFormFieldFlags{FormHandle: form, Annotation: an}); err == nil {
		f.ReadOnly = fl.Flags&enums.FPDF_FORMFLAG_READONLY != 0
		f.Required = fl.Flags&enums.FPDF_FORMFLAG_REQUIRED != 0
	}
	seen[f.Name] = len(a.Fields)
	a.Fields = append(a.Fields, f)
}

// MaxPageText bounds the text taken from one page, in bytes.
const MaxPageText = 1 << 20

// PageText is one page's text as PDFium reads it, in its order.
type PageText struct {
	// Width and Height are the page's size in points.
	Width, Height float64
	Text          string
	// Cut is how many bytes of text past MaxPageText were left out.
	Cut int
}

// Text reads page i, from 0.
func (d *Document) Text(i int) (PageText, error) {
	var pt PageText
	inst := d.e.inst
	err := d.e.guard(func() error {
		if i < 0 || i >= d.Pages {
			return &Error{Kind: Page}
		}
		lp, err := inst.FPDF_LoadPage(&requests.FPDF_LoadPage{Document: d.ref, Index: i})
		if err != nil {
			return err
		}
		defer inst.FPDF_ClosePage(&requests.FPDF_ClosePage{Page: lp.Page})
		pg := requests.Page{ByReference: &lp.Page}
		if w, err := inst.FPDF_GetPageWidthF(&requests.FPDF_GetPageWidthF{Page: pg}); err == nil {
			pt.Width = float64(w.PageWidth)
		}
		if h, err := inst.FPDF_GetPageHeightF(&requests.FPDF_GetPageHeightF{Page: pg}); err == nil {
			pt.Height = float64(h.PageHeight)
		}
		tp, err := inst.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: pg})
		if err != nil {
			return err
		}
		defer inst.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: tp.TextPage})
		n, err := inst.FPDFText_CountChars(&requests.FPDFText_CountChars{TextPage: tp.TextPage})
		if err != nil || n.Count <= 0 {
			return err
		}
		// A character is at most 4 bytes of UTF-8: read no more than the cap holds.
		count := min(n.Count, MaxPageText/2)
		t, err := inst.FPDFText_GetText(&requests.FPDFText_GetText{TextPage: tp.TextPage, StartIndex: 0, Count: count})
		if err != nil {
			return err
		}
		text := strings.ReplaceAll(strings.ReplaceAll(t.Text, "\r\n", "\n"), "\r", "\n")
		text = strings.TrimRight(text, "\x00")
		if len(text) > MaxPageText {
			cut := clipTo(text, MaxPageText)
			pt.Cut = len(text) - len(cut)
			text = cut
		}
		if count < n.Count {
			pt.Cut += n.Count - count
		}
		pt.Text = text
		return nil
	})
	return pt, err
}

func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0x80 {
		s = s[:len(s)-1]
	}
	return s
}

// Render draws page i, from 0, at dpi, or at the largest resolution under it
// that keeps the image within maxPixels. done releases the image's memory,
// which is the engine's: call it before the next call.
func (d *Document) Render(i, dpi, maxPixels int) (img image.Image, done func(), err error) {
	img, _, done, err = d.RenderMapped(i, dpi, maxPixels)
	return img, done, err
}

// ToPixel maps a point on a page, in the points Read gives, to the pixel it
// falls on in a render of the page: x' = a·x + c·y + e, y' = b·x + d·y + f,
// with y' down from the image's top. It takes the crop box and the page's
// rotation in.
type ToPixel [6]float64

// Apply maps the point x, y.
func (m ToPixel) Apply(x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}

// Box maps a box, as left, bottom, right, top in points, to the pixels
// around its four corners, as left, top, right, bottom.
func (m ToPixel) Box(b [4]float32) [4]float64 {
	l, t, r, bo := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, c := range [][2]float32{{b[0], b[1]}, {b[2], b[1]}, {b[0], b[3]}, {b[2], b[3]}} {
		x, y := m.Apply(float64(c[0]), float64(c[1]))
		l, t, r, bo = math.Min(l, x), math.Min(t, y), math.Max(r, x), math.Max(bo, y)
	}
	return [4]float64{l, t, r, bo}
}

// mapSpan is how far apart, in points, the points are that RenderMapped
// asks the engine to place: the engine answers in whole pixels, so the
// further apart, the finer the map.
const mapSpan = 1000

// RenderMapped is Render, with where each point of the page lands in the
// image, as the engine itself places it.
func (d *Document) RenderMapped(i, dpi, maxPixels int) (img image.Image, to ToPixel, done func(), err error) {
	inst := d.e.inst
	err = d.e.guard(func() error {
		if i < 0 || i >= d.Pages {
			return &Error{Kind: Page}
		}
		pg := requests.Page{ByIndex: &requests.PageByIndex{Document: d.ref, Index: i}}
		w, err := inst.FPDF_GetPageWidthF(&requests.FPDF_GetPageWidthF{Page: pg})
		if err != nil {
			return err
		}
		h, err := inst.FPDF_GetPageHeightF(&requests.FPDF_GetPageHeightF{Page: pg})
		if err != nil {
			return err
		}
		pw, ph := math.Abs(float64(w.PageWidth)), math.Abs(float64(h.PageHeight))
		if pw < 1 || ph < 1 {
			pw, ph = max(pw, 1), max(ph, 1)
		}
		scale := float64(dpi) / 72
		if px := pw * ph * scale * scale; px > float64(maxPixels) {
			scale *= math.Sqrt(float64(maxPixels) / px)
		}
		width, height := max(1, int(pw*scale)), max(1, int(ph*scale))
		r, err := inst.RenderPageInPixels(&requests.RenderPageInPixels{Page: pg, Width: width, Height: height})
		if err != nil {
			return err
		}
		img, done = r.Result.RenderedImage, r.Cleanup
		// Three points a mapSpan apart, placed in an image mapSpan times the
		// size, give the map to a fraction of a pixel.
		at := func(x, y float64) (float64, float64, error) {
			p, err := inst.FPDF_PageToDevice(&requests.FPDF_PageToDevice{Page: pg, SizeX: width * mapSpan, SizeY: height * mapSpan, PageX: x, PageY: y})
			if err != nil {
				return 0, 0, err
			}
			return float64(p.DeviceX) / mapSpan, float64(p.DeviceY) / mapSpan, nil
		}
		x0, y0, err := at(0, 0)
		if err == nil {
			var x1, y1, x2, y2 float64
			if x1, y1, err = at(mapSpan, 0); err == nil {
				if x2, y2, err = at(0, mapSpan); err == nil {
					to = ToPixel{(x1 - x0) / mapSpan, (y1 - y0) / mapSpan, (x2 - x0) / mapSpan, (y2 - y0) / mapSpan, x0, y0}
				}
			}
		}
		if err != nil {
			done()
			img, done = nil, nil
			return err
		}
		return nil
	})
	if err != nil {
		return nil, ToPixel{}, nil, err
	}
	return img, to, done, nil
}
