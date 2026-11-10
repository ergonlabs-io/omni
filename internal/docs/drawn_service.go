package docs

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The service's side of the drawn check (pdf_drawn.go). A PDF from outside
// (D74) is compared with how it is drawn by default: each page a view shows
// is queued, a session's queue is worked through in the background, one
// worker call at a time, and until a page's comparison is done every view of
// it says its visibility is unchecked. What a check found is kept by the
// file's hash, so the next view of those bytes labels it, and a file that
// changes is compared afresh. `omni doc check` compares any PDF's pages on
// demand, and waits.
//
// The check decides what the model is told it can trust, so it fails closed:
// a page that couldn't be compared says so, never that it was, and a PDF
// from outside with no OCR engine to compare it says that on every view.

// TaintDrawnText is the mark a document leaves when the page as drawn
// doesn't show its text, or shows other text: whoever made the file wrote
// text for a model that a person doesn't see.
var TaintDrawnText = event.Taint{Reason: "a document whose text layer differs from its pages as drawn", Source: "doc:drawn-text", By: event.TaintPeer}

// maxDrawnFiles bounds the files whose checks a session keeps.
const maxDrawnFiles = 64

// noOCR is why PDFs aren't compared with how they are drawn on this machine.
const noOCR = "no OCR engine is installed: install tesseract, and omni uses it"

// drawnState is a session's drawn checks: what each file's were, which pages
// are queued, and the one goroutine working through the queue.
type drawnState struct {
	mu      sync.Mutex
	checks  map[string]map[int]DrawnCheck // by hash, then page
	order   []string                      // hashes, oldest first
	pending map[string]map[int]bool
	queue   []drawnJob
	running bool
	ctx     context.Context
	cancel  context.CancelFunc
	// idle is closed and replaced each time the queue runs dry, for tests.
	idle chan struct{}
}

type drawnJob struct {
	file, hash string
	pages      []int
}

func (d *drawnState) init() {
	if d.checks == nil {
		d.checks, d.pending = map[string]map[int]DrawnCheck{}, map[string]map[int]bool{}
		d.ctx, d.cancel = context.WithCancel(context.Background())
		d.idle = make(chan struct{})
	}
}

// input is what a view of the file with hash is told: its checks, the pages
// queued, and, for a file that is compared by default, that every other page
// is unchecked too, as it will be queued.
func (d *drawnState) input(hash string, auto bool, off string) *DrawnInput {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.init()
	in := &DrawnInput{Hash: hash, Off: off, Auto: auto && off == ""}
	for _, c := range d.checks[hash] {
		in.Checks = append(in.Checks, c)
	}
	slices.SortFunc(in.Checks, func(a, b DrawnCheck) int { return a.Page - b.Page })
	for p := range d.pending[hash] {
		in.Pending = append(in.Pending, p)
	}
	slices.Sort(in.Pending)
	if len(in.Checks) == 0 && len(in.Pending) == 0 && !in.Auto && off == "" {
		return nil
	}
	return in
}

// DrawnResults is what the drawn check has found of the file with hash, and
// nothing else: no page is called pending or unchecked. It is nil when nothing
// is found. A caller that only shows what was found uses it, so it runs no
// comparison and queues none.
func (s *Service) DrawnResults(hash string) *DrawnInput {
	d := &s.drawn
	d.mu.Lock()
	defer d.mu.Unlock()
	d.init()
	return foundIn(hash, d.checks[hash])
}

// FrozenDrawn is DrawnResults as it is now, kept apart from the service.
func (s *Service) FrozenDrawn() func(hash string) *DrawnInput {
	d := &s.drawn
	d.mu.Lock()
	d.init()
	kept := map[string]*DrawnInput{}
	for hash, checks := range d.checks {
		kept[hash] = foundIn(hash, checks)
	}
	d.mu.Unlock()
	return func(hash string) *DrawnInput { return kept[hash] }
}

// foundIn is the input that shows a file's checks in page order, or nil.
func foundIn(hash string, checks map[int]DrawnCheck) *DrawnInput {
	if len(checks) == 0 {
		return nil
	}
	in := &DrawnInput{Hash: hash}
	for _, c := range checks {
		in.Checks = append(in.Checks, c)
	}
	slices.SortFunc(in.Checks, func(a, b DrawnCheck) int { return a.Page - b.Page })
	return in
}

// enqueue queues the pages of file with hash that have no check and aren't
// queued, and starts the queue if it isn't running.
func (s *Service) enqueue(file, hash string, pages []int) {
	d := &s.drawn
	d.mu.Lock()
	defer d.mu.Unlock()
	d.init()
	if d.ctx.Err() != nil {
		return
	}
	var want []int
	for _, p := range pages {
		if _, ok := d.checks[hash][p]; ok || d.pending[hash][p] {
			continue
		}
		if d.pending[hash] == nil {
			d.pending[hash] = map[int]bool{}
		}
		d.pending[hash][p] = true
		want = append(want, p)
	}
	for len(want) > 0 {
		n := min(len(want), drawnPages)
		d.queue = append(d.queue, drawnJob{file: file, hash: hash, pages: want[:n]})
		want = want[n:]
	}
	if !d.running && len(d.queue) > 0 {
		d.running = true
		go s.work()
	}
}

// work runs the queue until it is empty or the service closes.
func (s *Service) work() {
	d := &s.drawn
	for {
		d.mu.Lock()
		if len(d.queue) == 0 || d.ctx.Err() != nil {
			d.running = false
			close(d.idle)
			d.idle = make(chan struct{})
			d.mu.Unlock()
			return
		}
		job := d.queue[0]
		d.queue = d.queue[1:]
		ctx := d.ctx
		d.mu.Unlock()
		c := s.compare(ctx, job.file, job.pages)
		d.mu.Lock()
		if c.err == nil && c.hash != job.hash {
			c = compared{err: errorf(Failed, "The file changed while it was being compared.")}
		}
		if ctx.Err() == nil {
			s.store(job.hash, job.pages, c)
		}
		for _, p := range job.pages {
			delete(d.pending[job.hash], p)
		}
		d.mu.Unlock()
	}
}

// compared is what one worker call found, and of which bytes.
type compared struct {
	hash   string
	checks []DrawnCheck
	err    error
}

// compare runs one cross-check call.
func (s *Service) compare(ctx context.Context, file string, pages []int) compared {
	res, err := s.Client.Do(ctx, Request{Op: OpCrossCheck, Input: file, Pages: pages})
	if err != nil {
		return compared{err: err}
	}
	res.RemoveOutput()
	return compared{hash: res.Hash, checks: res.Drawn}
}

// store keeps the checks of hash's pages, with d.mu held. A page the call
// didn't answer for, or a call that failed, is kept as failed: it is never
// left unchecked for good, and never passes for checked.
func (s *Service) store(hash string, pages []int, c compared) {
	d := &s.drawn
	if _, ok := d.checks[hash]; !ok {
		if len(d.order) >= maxDrawnFiles {
			delete(d.checks, d.order[0])
			d.order = d.order[1:]
		}
		d.checks[hash] = map[int]DrawnCheck{}
		d.order = append(d.order, hash)
	}
	why := "the document worker didn't compare it"
	if c.err != nil {
		why = sentence(c.err)
	}
	for _, p := range pages {
		k := DrawnCheck{Page: p, Failed: why}
		for _, g := range c.checks {
			if g.Page == p {
				k = g
			}
		}
		d.checks[hash][p] = k
	}
}

// drawnFor is what a view of file is told of the drawn check, and whether
// the file is compared by default: one from outside, on a machine with an
// OCR engine. The hash is the file's as omni reads it now; the worker uses
// what it is told only if the bytes it reads have that hash.
func (s *Service) drawnFor(file string, outside bool) (*DrawnInput, string) {
	if !isPDF(file) {
		return nil, ""
	}
	hash, err := hashFile(file)
	if err != nil {
		return nil, ""
	}
	off := ""
	if outside && !s.Client.CanCompare() {
		off = s.Client.noOCRReason()
	}
	return s.drawn.input(hash, outside, off), hash
}

// afterView queues the pages a view of a file from outside showed, and
// taints the session for what a check found, before the view leaves.
func (s *Service) afterView(env tools.Env, file string, outside bool, v *View, hash string) error {
	if v == nil {
		return nil
	}
	var pages []int
	found := false
	for _, f := range v.PageFacts {
		found = found || f.NotDrawn > 0 || f.Mismatched > 0
		if f.Drawn == DrawnUnchecked {
			pages = append(pages, f.Page)
		}
	}
	if found {
		if err := tools.MarkTaint(env, TaintDrawnText); err != nil {
			return errorf(Failed, "This session's taint couldn't be recorded, so nothing of %s is shown: %v", filepath.Base(file), err)
		}
	}
	if outside && s.Client.CanCompare() && len(pages) > 0 && v.Hash == hash {
		s.enqueue(file, hash, pages)
	}
	return nil
}

// checkPDF is `omni doc check` on a PDF: its pages compared with how they
// are drawn, now, and then the view of them, labelled.
func (s *Service) checkPDF(ctx context.Context, req docwire.CLIRequest, env tools.Env, file string) (string, bool, error) {
	if !s.Client.CanCompare() {
		return "", false, errorf(Unavailable, "omni can't compare %s with how its pages are drawn: %s.", filepath.Base(file), s.Client.noOCRReason())
	}
	if len(req.Pages) > drawnPages {
		return "", false, usage("omni doc check compares at most %d pages of a PDF a call: name fewer with --pages", drawnPages)
	}
	if _, err := s.markOrigin(ctx, env, file); err != nil {
		return "", false, err
	}
	pages := req.Pages
	c := s.compare(ctx, file, pages)
	if c.err != nil {
		return "", false, c.err
	}
	got := c.checks
	if len(pages) == 0 {
		for _, k := range got {
			pages = append(pages, k.Page)
		}
	}
	d := &s.drawn
	d.mu.Lock()
	d.init()
	s.store(c.hash, pages, c)
	d.mu.Unlock()
	in := s.drawn.input(c.hash, false, "")
	res, err := s.Client.Do(ctx, Request{Op: OpView, Input: file, Pages: pages, Drawn: in})
	if err != nil {
		return "", false, err
	}
	defer res.RemoveOutput()
	if err := s.afterView(env, file, false, res.View, c.hash); err != nil {
		return "", false, err
	}
	found := false
	for _, f := range res.View.PageFacts {
		found = found || f.NotDrawn > 0 || f.Mismatched > 0 || f.Drawn == DrawnFailed
	}
	if req.JSON {
		out, err := jsonText(map[string]any{"hash": res.Hash, "checks": got, "view": res.View})
		return out, found, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, %s: pages compared with how they are drawn.\n", filepath.Base(file), res.Hash)
	for _, c := range got {
		switch {
		case c.Failed != "":
			fmt.Fprintf(&b, "Problem: page %d couldn't be compared: %s\n", c.Page, strings.TrimSuffix(c.Failed, "."))
		default:
			fmt.Fprintf(&b, "Page %d: %d of its %d lines, %d words, in %d ms", c.Page, c.Compared, c.Lines, c.Words, c.Millis)
			if c.Unread > 0 {
				fmt.Fprintf(&b, "; %d words in a script omni's OCR doesn't read weren't compared", c.Unread)
			}
			b.WriteString(".\n")
		}
	}
	if !found {
		b.WriteString("No text the page as drawn doesn't show, or shows differently, was found.\n")
	}
	b.WriteString(res.View.Text)
	return b.String(), found, nil
}

// CanCompare says whether this client can compare a PDF's pages with how
// they are drawn with an English OCR model omni has checked.
func (c *Client) CanCompare() bool { return len(c.opts.OCR) > 0 }

// The OCR engine is tesseract, as DOC-13 chose: Apache-2.0, as its LICENSE
// file says (tesseract-ocr/tesseract, read from Homebrew's 5.5.0 build), with
// leptonica under a BSD-2-Clause-style licence and English from
// tessdata_fast, Apache-2.0, pinned in checkedEnglishModels.
// omni ships none of it and downloads none of it: it
// runs the one a person installed with their system's packages (Homebrew,
// apt, dnf), inside the worker's sandbox, with no network. Bundling a pinned
// build, native or WebAssembly, is left for later; see DOC-18's notes.

// tesseractRoots are where a system's packages install programs: the only
// places omni takes tesseract from, so that nothing a session can write
// stands in for it. Each is readable in the worker's sandbox.
var tesseractRoots = map[string][]string{
	"darwin": {"/opt/homebrew/", "/usr/local/", "/opt/local/", "/usr/bin/"},
	"linux":  {"/usr/bin/", "/usr/local/bin/", "/opt/", "/nix/store/"},
}

// FindTesseract is how to run the tesseract a person installed, as the
// argv a worker's OCR starts with, or nil if there is none omni will run.
// lookPath nil is the system's.
func FindTesseract(lookPath func(string) (string, error)) []string {
	argv, _ := findTesseract(lookPath)
	return argv
}

// noOCRReason explains why this client cannot compare pages.
func (c *Client) noOCRReason() string {
	_, why := findTesseract(nil)
	if why == "" {
		return noOCR
	}
	return why
}

func findTesseract(lookPath func(string) (string, error)) ([]string, string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	bin, err := lookPath("tesseract")
	if err != nil || !filepath.IsAbs(bin) {
		return nil, noOCR
	}
	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return nil, noOCR
	}
	roots := tesseractRoots[runtime.GOOS]
	if !tesseractInRoots(real, roots) {
		return nil, noOCR
	}
	dirs := tesseractDataDirs(real)
	// Homebrew links its executable from a Cellar into the shared prefix.
	if bin != real && tesseractInRoots(bin, roots) {
		dirs = append(tesseractDataDirs(bin), dirs...)
	}
	return checkedTesseract(real, dirs, checkedEnglishModels)
}

func tesseractInRoots(bin string, roots []string) bool {
	for _, root := range roots {
		if strings.HasPrefix(bin, root) {
			return true
		}
	}
	return false
}

// tesseractDataDirs derives the usual package layouts from the executable's prefix.
func tesseractDataDirs(bin string) []string {
	prefix := filepath.Dir(filepath.Dir(bin))
	// Homebrew keeps tesseract and its language data in separate packages.
	if shared, _, ok := strings.Cut(prefix, "/Cellar/"); ok {
		prefix = shared
	}
	dirs := []string{filepath.Join(prefix, "share", "tessdata")}
	versioned, _ := filepath.Glob(filepath.Join(prefix, "share", "tesseract-ocr", "*", "tessdata"))
	dirs = append(dirs, versioned...)
	return append(dirs, filepath.Join(prefix, "share", "tesseract-ocr", "tessdata"))
}

// checkedEnglishModels lists the English models omni has checked.
var checkedEnglishModels = map[string]bool{
	// Homebrew and Debian/Ubuntu install tessdata_fast English 4.1.0, 4,113,088 bytes.
	"7d4322bd2a7749724879683fc3912cb542f19906c83bcc1a52132556427170b2": true,
}

type englishModelKey struct {
	path  string
	size  int64
	mtime time.Time
}

// englishModelHashes keeps each file's hash until its size or modification time changes.
var englishModelHashes = struct {
	sync.Mutex
	hashes map[englishModelKey]string
}{hashes: make(map[englishModelKey]string)}

func englishModelHash(path string) (string, error) {
	englishModelHashes.Lock()
	defer englishModelHashes.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	key := englishModelKey{path: path, size: info.Size(), mtime: info.ModTime()}
	if hash, ok := englishModelHashes.hashes[key]; ok {
		return hash, nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	hash := fmt.Sprintf("%x", h.Sum(nil))
	englishModelHashes.hashes[key] = hash
	return hash, nil
}

func checkedTesseract(bin string, dirs []string, allowed map[string]bool) ([]string, string) {
	for _, dir := range dirs {
		hash, err := englishModelHash(filepath.Join(dir, "eng.traineddata"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, "the installed English OCR model could not be read"
		}
		if !allowed[hash] {
			return nil, fmt.Sprintf("the installed English OCR model isn't one omni has checked (sha256:%s)", hash[:12])
		}
		return []string{bin, "--tessdata-dir", dir}, ""
	}
	return nil, "the installed tesseract's English OCR model (eng.traineddata) could not be found"
}

// drawnMarked is whether drawn pages carry what the drawn check found: text
// the page as drawn doesn't show, or shows differently.
func drawnMarked(pages []Page) bool {
	for _, p := range pages {
		for _, m := range p.Marks {
			if slices.Contains(m.Codes, DrawnHidden) || slices.Contains(m.Codes, DrawnMismatch) {
				return true
			}
		}
	}
	return false
}
