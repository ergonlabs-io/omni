package docs

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/docs/pdfium"
)

// pdfWork is a PDF call in the worker. The file is read once and the engine
// opens those bytes, never the file again. The engine is PDFium in
// WebAssembly, in this process: it mounts nothing, prints nothing, and holds
// no more memory than the job allows, so a stream that inflates past that
// stops inside it. An engine that traps is never used again: the call goes on
// with a fresh one, a few times, then says what it couldn't read.
func pdfWork(j job) (*Result, error) {
	pj := j.PDF
	if pj == nil {
		return nil, errorf(Failed, "The document worker was given a job it couldn't read.")
	}
	cfg := pdfium.Config{CacheDir: pj.Cache, MemoryMiB: pj.MemoryMiB}
	if j.Request.Op == opPrime {
		e, err := pdfium.Start(cfg)
		if err != nil {
			return nil, pdfError(err, pj.MemoryMiB, "")
		}
		e.Close()
		return &Result{Format: PDF}, nil
	}
	data, err := readInput(j.Request.Input)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(j.Request.Input)
	if !looksPDF(data) {
		return nil, errorf(Unreadable, "%s isn't a PDF: it doesn't start as one.", name)
	}
	res := &Result{Format: PDF, Hash: HashOf(data)}
	s := &pdfSession{cfg: cfg, data: data, name: name}
	if d := j.Request.Drawn; d != nil && d.Hash == res.Hash {
		// What a check found of these bytes. For any others it says nothing.
		s.drawnIn = d
	}
	if pj.Key != nil && pj.Key.Hash == res.Hash {
		// A password a person gave for this file, as it was then. For any other
		// bytes it is no one's, and the file opens as though none were given.
		s.password = pj.Key.Password
	}
	defer s.close()
	if err := s.start(); err != nil {
		if e, ok := err.(*Error); ok && (e.Kind == NeedsPassword || e.Kind == WrongPassword) {
			e.Hash = res.Hash
		}
		return nil, err
	}
	res.PageCount = s.doc.Pages
	req := j.Request
	switch req.Op {
	case OpInventory:
		if res.PDF, err = s.inventory(); err != nil {
			return nil, err
		}
	case OpView:
		info, err := s.inventory()
		if err != nil {
			return nil, err
		}
		rng, err := viewRange(req, res.PageCount)
		if err != nil {
			return nil, err
		}
		res.PDF = info
		off := ""
		if s.drawnIn != nil {
			off = s.drawnIn.Off
		}
		if res.View, err = buildPDFView(name, res.Hash, info, res.PageCount, rng, req.Offset, off, s.readPage); err != nil {
			return nil, err
		}
	case OpRead:
		pages, err := pickPages(req, res.PageCount, pdfReadPages)
		if err != nil {
			return nil, err
		}
		if res.Text, err = s.texts(pages); err != nil {
			return nil, err
		}
	case OpCrossCheck:
		if len(pj.OCR) == 0 {
			return nil, errorf(Unavailable, "omni can't compare a PDF's pages with how they are drawn here: no OCR engine (tesseract) is installed.")
		}
		tmp, err := os.MkdirTemp(j.Dir, "ocr-")
		if err != nil {
			return nil, errorf(Failed, "The document worker couldn't make a directory for OCR.")
		}
		ocr := tesseract{argv: pj.OCR, env: append(slices.Clone(pj.OCREnv), "TMPDIR="+tmp, "HOME="+tmp), tmp: tmp}
		if res.Drawn, err = s.crossCheck(context.Background(), req, ocr); err != nil {
			return nil, err
		}
	case OpRender:
		pages, err := pickPages(req, res.PageCount, pdfRenderPages)
		if err != nil {
			return nil, err
		}
		out := filepath.Join(j.Dir, outDir)
		if err := os.Mkdir(out, 0o700); err != nil {
			return nil, errorf(Failed, "The document worker couldn't make its output directory.")
		}
		if res.Pages, err = s.render(pages, out); err != nil {
			return nil, err
		}
		s.mark(res.Pages)
	case OpEdit:
		if err := s.fillForm(req, j, res); err != nil {
			return nil, err
		}
	default:
		return nil, errorf(Invalid, "A PDF can be listed, viewed, read, rendered, compared with how it is drawn and have its form filled, not otherwise changed.")
	}
	return res, nil
}

// looksPDF is a file whose first KiB holds the PDF header, as readers require.
func looksPDF(data []byte) bool {
	return bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-"))
}

// pickPages is the pages a read or render takes: those it names, in order,
// once each, or the first ones up to its MaxPages or def.
func pickPages(req Request, count, def int) ([]int, error) {
	if len(req.Pages) > 0 {
		pages := slices.Clone(req.Pages)
		slices.Sort(pages)
		pages = slices.Compact(pages)
		if last := pages[len(pages)-1]; last > count {
			return nil, errorf(Invalid, "This PDF has %d pages, so there is no page %d.", count, last)
		}
		if req.MaxPages > 0 && len(pages) > req.MaxPages {
			pages = pages[:req.MaxPages]
		}
		return pages, nil
	}
	n := def
	if req.MaxPages > 0 {
		n = req.MaxPages
	}
	pages := make([]int, min(n, count))
	for i := range pages {
		pages[i] = i + 1
	}
	return pages, nil
}

// pdfSession is the engine and the open document, started again after a trap.
type pdfSession struct {
	cfg      pdfium.Config
	data     []byte
	name     string
	password string
	eng      *pdfium.Engine
	doc      *pdfium.Document
	restarts int
	failed   error // the trap that used up the restarts
	// layers is the document's layer configuration, once read.
	layers     *layers
	layersRead bool
	// drawnIn is what the drawn check found of this file, for a view.
	drawnIn *DrawnInput
	// margins are the margin lines of the pages read, by page, so that a
	// running header or footer is known for what it is.
	margins map[int][]marginLine
}

func (s *pdfSession) start() error {
	eng, err := pdfium.Start(s.cfg)
	if err != nil {
		return pdfError(err, s.cfg.MemoryMiB, s.name)
	}
	doc, err := eng.Open(s.data, s.password)
	if err != nil {
		eng.Close()
		if s.password != "" && pdfium.KindOf(err) == pdfium.Password {
			return errorf(WrongPassword, "That password didn't open %s. Check it and try again.", s.name)
		}
		return pdfError(err, s.cfg.MemoryMiB, s.name)
	}
	s.eng, s.doc = eng, doc
	return nil
}

// scrub takes the password, if a person gave one, out of what the document says.
func (s *pdfSession) scrub() scrubber { return scrubber(s.password) }

func (s *pdfSession) close() {
	if s.doc != nil {
		s.doc.Close()
		s.doc = nil
	}
	if s.eng != nil {
		s.eng.Close()
		s.eng = nil
	}
}

// do runs f on the document, first starting a fresh engine if the last one
// trapped and restarts are left.
func (s *pdfSession) do(f func(*pdfium.Document) error) error {
	if s.failed != nil {
		return s.failed
	}
	if s.eng.Broken() {
		s.close()
		if s.restarts >= pdfRestarts {
			s.failed = errorf(Failed, "The PDF engine failed on this document %d times, so the rest of it wasn't read.", pdfRestarts+1)
			return s.failed
		}
		s.restarts++
		if err := s.start(); err != nil {
			s.failed = err
			return err
		}
	}
	if err := f(s.doc); err != nil {
		return pdfError(err, s.cfg.MemoryMiB, s.name)
	}
	return nil
}

// texts reads pages, from 1. A page the engine fails on says why and the rest
// go on; if every page failed, so does the call.
func (s *pdfSession) texts(pages []int) ([]PageText, error) {
	out := make([]PageText, 0, len(pages))
	var first error
	read := 0
	for _, p := range pages {
		pg, err := s.readPage(p)
		if err != nil {
			first = cmpOr(first, err)
		} else {
			read++
		}
		out = append(out, pg.PageText)
	}
	if read == 0 && first != nil {
		return nil, first
	}
	return out, nil
}

// viewRange is the pages a view is of: those it names, in order, once each,
// or every page.
func viewRange(req Request, count int) ([]int, error) {
	if len(req.Pages) == 0 {
		pages := make([]int, count)
		for i := range pages {
			pages[i] = i + 1
		}
		return pages, nil
	}
	return pickPages(Request{Pages: req.Pages}, count, 0)
}

func cmpOr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// render draws pages, from 1, as PNG files in out.
func (s *pdfSession) render(pages []int, out string) ([]Page, error) {
	var res []Page
	var first error
	for _, p := range pages {
		var page Page
		err := s.do(func(d *pdfium.Document) error {
			img, done, err := d.Render(p-1, pdfDPI, pdfMaxPixels)
			if err != nil {
				return err
			}
			defer done()
			name := fmt.Sprintf("page-%04d.png", p)
			f, err := os.OpenFile(filepath.Join(out, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			w := bufio.NewWriter(f)
			err = png.Encode(w, img)
			if err == nil {
				err = w.Flush()
			}
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			b := img.Bounds()
			page = Page{Page: p, File: name, Width: b.Dx(), Height: b.Dy()}
			return err
		})
		if err != nil {
			first = cmpOr(first, err)
			continue
		}
		res = append(res, page)
	}
	if len(res) == 0 && first != nil {
		return nil, first
	}
	return res, nil
}

// inventory is what the PDF says of itself and its active content.
func (s *pdfSession) inventory() (*PDFInfo, error) {
	var in pdfium.Info
	var act pdfium.Active
	err := s.do(func(d *pdfium.Document) (err error) {
		if in, err = d.Info(); err != nil {
			return err
		}
		act, err = d.Active(pdfActivePages)
		return err
	})
	if err != nil {
		return nil, err
	}
	sc := s.scrub()
	info := &PDFInfo{
		Encrypted: in.Encrypted, Password: s.password != "", Form: sc.text(in.Form), XFA: sc.all(in.XFA), Signatures: in.Signatures, Tagged: in.Tagged,
		Signed: sc.signatures(signatures(s.data, in.Signed)), Fields: sc.fields(fieldsOf(act.Fields)),
		Attachments: sc.all(act.Attachments), PagesChecked: act.PagesChecked, More: act.More,
		Mentions: mentions(s.data),
	}
	if in.Version > 0 {
		info.Version = fmt.Sprintf("%d.%d", in.Version/10, in.Version%10)
	}
	for _, js := range act.JavaScript {
		info.JavaScript = append(info.JavaScript, PDFScript{Name: sc.text(js.Name), SHA256: js.SHA256, Size: js.Size})
	}
	for _, a := range act.Actions {
		info.Actions = append(info.Actions, PDFAction{Page: a.Page, Where: a.Where, Kind: a.Kind, Target: sc.text(a.Target)})
	}
	if len(act.Annotations) > 0 {
		info.Annotations = make(map[string]int, len(act.Annotations))
		for k, n := range act.Annotations {
			info.Annotations[sc.text(k)] += n
		}
	}
	return info, nil
}

// pdfNames are the names of active content a PDF can hold, in the order a
// view lists them. PDFium lists most of what they lead to; not a catalog's
// /OpenAction or /AA, which is why omni looks for the names themselves.
var pdfNames = []string{"/OpenAction", "/AA", "/JavaScript", "/JS", "/Launch", "/SubmitForm", "/ImportData", "/GoToR", "/GoToE", "/URI", "/EmbeddedFile", "/RichMedia", "/XFA"}

// mentions are the pdfNames in the file's bytes, each followed by a delimiter
// so that /JSX isn't /JS. A name inside a compressed stream isn't seen, and a
// name written with #-escapes isn't either: it says what is there, not what
// isn't.
func mentions(data []byte) []string {
	var found []string
	for _, n := range pdfNames {
		for rest := data; ; {
			i := bytes.Index(rest, []byte(n))
			if i < 0 {
				break
			}
			end := i + len(n)
			if end == len(rest) || isPDFDelimiter(rest[end]) {
				found = append(found, n)
				break
			}
			rest = rest[end:]
		}
	}
	return found
}

func isPDFDelimiter(c byte) bool {
	return strings.IndexByte(" \t\r\n\f\x00()<>[]{}/%", c) >= 0
}

// pdfError is an engine error in omni's words.
func pdfError(err error, memoryMiB int, name string) error {
	if e, ok := err.(*Error); ok {
		return e
	}
	if name == "" {
		name = "This PDF"
	}
	switch pdfium.KindOf(err) {
	case pdfium.Password:
		return errorf(NeedsPassword, "%s needs a password to open, so nothing in it was read.", name)
	case pdfium.Encryption:
		return errorf(Unreadable, "%s is encrypted in a way omni's PDF engine can't open.", name)
	case pdfium.Unreadable:
		return errorf(Unreadable, "omni's PDF engine couldn't read %s: it isn't a PDF, or it is damaged past repair.", name)
	case pdfium.Page:
		return errorf(Invalid, "That page isn't in the document.")
	case pdfium.Memory:
		return errorf(Limit, "The PDF engine needed more than its %d MiB of memory, so it was stopped. Something in the document, such as a compressed stream, is larger than omni allows.", memoryMiB)
	case pdfium.Trap:
		return errorf(Failed, "The PDF engine failed on this document and was stopped.")
	case pdfium.NotPinned:
		return errorf(Unavailable, "The PDF engine isn't the one this build of omni pins, so it won't run.")
	}
	return errorf(Failed, "The PDF engine couldn't read this document.")
}

// mark puts on each drawn page the places a person is told about. A page that
// can't be read for them is drawn without, and says so.
func (s *pdfSession) mark(pages []Page) {
	for i := range pages {
		pg, err := s.readPage(pages[i].Page)
		if err != nil {
			pages[i].Warnings = append(pages[i].Warnings, "Hidden text on this page couldn't be checked, so none is marked.")
			continue
		}
		pages[i].Marks = marksOf(pg)
	}
}
