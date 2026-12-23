package docs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Arg is the argument that makes omni's binary the document worker. The daemon
// runs it under the sandbox; it isn't a command a person runs, so it is checked
// before any of omni's own arguments are parsed.
const Arg = "__omni-doc-worker"

const (
	// maxJob bounds what the worker reads of its job, and maxReply what anyone
	// reads of an answer.
	maxJob   = 16 << 20
	maxReply = 64 << 20
	// maxStderr is what is kept of what an engine printed, to tell a crash from
	// running out of memory. None of it is passed on.
	maxStderr = 16 << 10
	// checkedName is the rebuilt copy the engine opens; outDir is where it writes.
	checkedName = "checked"
	outDir      = "out"
)

// job is what the daemon sends the worker: one call.
type job struct {
	Request Request `json:"request"`
	Format  Format  `json:"format"`
	// Dir is the call's own directory, the one place the worker can write.
	Dir string `json:"dir"`
	// Engine is how to run the engine, with the path of the checked copy as the
	// placeholder engineInput; Env is all of its environment.
	Engine []string `json:"engine,omitempty"`
	Env    []string `json:"env,omitempty"`
	// PDF is set for a call on a PDF.
	PDF *pdfJob `json:"pdf,omitempty"`
}

type reply struct {
	Result *Result `json:"result,omitempty"`
	Error  *Error  `json:"error,omitempty"`
}

// engineRequest is what engine.mjs reads.
type engineRequest struct {
	Op       Op          `json:"op"`
	Engine   Engine      `json:"engine,omitempty"`
	Format   Format      `json:"format"`
	Input    string      `json:"input"`
	Out      string      `json:"out"`
	Edits    []Edit      `json:"edits,omitempty"`
	Pages    []int       `json:"pages,omitempty"`
	MaxPages int         `json:"maxPages,omitempty"`
	Sheet    string      `json:"sheet,omitempty"`
	Range    string      `json:"range,omitempty"`
	Cells    []CellRange `json:"cells,omitempty"`
	// MaxCells bounds a check's recalculation.
	MaxCells int `json:"maxCells,omitempty"`
}

// engineReply is what engine.mjs prints.
type engineReply struct {
	Locations  []wordLocation `json:"locations,omitempty"`
	OK         bool           `json:"ok"`
	Code       string         `json:"code"`
	RSS        int64          `json:"rss"`
	Paragraphs []TextItem     `json:"paragraphs"`
	Sheets     []Sheet        `json:"sheets"`
	Cells      []Cell         `json:"cells"`
	Slides     []Slide        `json:"slides"`
	Pages      []Page         `json:"pages"`
	PageCount  int            `json:"pageCount"`
	Applied    []Applied      `json:"applied"`
	Added      []AddedPlace   `json:"added"`
	Saved      bool           `json:"saved"`
	// Truncated names what a read stopped short of: paragraphs, cells or slides.
	Truncated string `json:"truncated"`
	// A check's recalculation: each formula cell as both engines computed it,
	// or TooLarge with the workbook's CellCount.
	Formulas  []engineFormula `json:"formulas"`
	TooLarge  bool            `json:"tooLarge"`
	CellCount int             `json:"cellCount"`
}

// Worker runs one job: what omni's binary does when given Arg. It answers on
// stdout, always as a reply, and exits 0 unless it couldn't say anything.
func Worker(stdin io.Reader, stdout io.Writer) int {
	res, err := work(stdin)
	r := reply{Result: res}
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			e = errorf(Failed, "The document worker failed.")
		}
		r = reply{Error: e}
	}
	if err := json.NewEncoder(stdout).Encode(r); err != nil {
		return 1
	}
	return 0
}

func work(stdin io.Reader) (*Result, error) {
	var j job
	if err := json.NewDecoder(io.LimitReader(stdin, maxJob)).Decode(&j); err != nil {
		return nil, errorf(Failed, "The document worker was given a job it couldn't read.")
	}
	if j.Request.Op == OpDiff {
		return diffWork(j)
	}
	if j.Format == PDF {
		return pdfWork(j)
	}
	data, err := readInput(j.Request.Input)
	if err != nil {
		return nil, err
	}
	hash := HashOf(data)
	if j.Request.Op == OpCheck {
		return checkWork(j, data, hash)
	}
	// An edit is checked against the bytes the engine will be given, so the
	// file can't change between the check and the edit.
	if j.Request.Op == OpEdit && !sameHash(j.Request.Hash, hash) {
		return nil, staleError(j.Request.Input)
	}
	checked := filepath.Join(j.Dir, checkedName+"."+string(j.Format))
	f, err := os.OpenFile(checked, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, errorf(Failed, "The document worker couldn't write its checked copy.")
	}
	w := bufio.NewWriter(f)
	pkg, err := checkPackage(data, j.Format, w)
	if err == nil {
		err = w.Flush()
	}
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		os.Remove(checked)
		return nil, err
	}
	res := &Result{Format: j.Format, Hash: hash, Package: pkg}
	switch j.Request.Op {
	case OpInventory:
		return res, nil
	case OpView:
		// The view reads the bytes that passed the check, never the file again.
		parts, err := newPartReader(data)
		if err != nil {
			return nil, err
		}
		if res.View, err = buildView(j.Request.Input, j.Format, hash, pkg, parts, j.Request.Offset); err != nil {
			return nil, err
		}
		return res, nil
	case OpInspect:
		return checkDocument(j, res, data, checked)
	}
	if j.Request.Op == OpEdit {
		// Each edit's anchor becomes a place the engine can find and check.
		parts, err := newPartReader(data)
		if err != nil {
			return nil, err
		}
		if j.Request.Edits, err = resolveAnchors(j.Format, parts, j.Request.Edits); err != nil {
			return nil, err
		}
		if err := structureLocked(j.Format, parts, j.Request.Edits); err != nil {
			return nil, err
		}
		if err := linesLocked(j.Format, parts, j.Request.Edits); err != nil {
			return nil, err
		}
	}
	data = nil
	out := filepath.Join(j.Dir, outDir)
	if err := os.Mkdir(out, 0o700); err != nil {
		return nil, errorf(Failed, "The document worker couldn't make its output directory.")
	}
	reply, err := runEngine(j, checked, out)
	if err != nil {
		return nil, err
	}
	res.Paragraphs, res.Sheets, res.Cells, res.Slides = reply.Paragraphs, reply.Sheets, reply.Cells, reply.Slides
	res.PageCount, res.Applied, res.Truncated = reply.PageCount, reply.Applied, reply.Truncated
	res.Added = addedPlaces(reply.Added)
	for _, p := range reply.Pages {
		if !okOutput(out, p.File) {
			return nil, errorf(Failed, "The document engine wrote a page omni didn't ask for, so the result was discarded.")
		}
		res.Pages = append(res.Pages, p)
	}
	if reply.Saved {
		saved := filepath.Join(out, "document."+string(j.Format))
		if !okOutput(out, filepath.Base(saved)) {
			return nil, errorf(Failed, "The document engine said it saved the document but wrote nothing.")
		}
		if j.Request.Op == OpEdit {
			if err := mendSaved(saved, j.Format, j.Request.Edits); err != nil {
				return nil, err
			}
		}
		savedHash, err := checkSaved(saved, j.Format, pkg)
		if err != nil {
			return nil, err
		}
		res.Saved, res.SavedHash = saved, savedHash
	}
	return res, nil
}

// readInput reads the document once. Everything after works from these bytes,
// so the file changing meanwhile changes nothing.
func readInput(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, errorf(Unreadable, "The document worker can't read %s: it is outside this session's folders.", filepath.Base(path))
		}
		return nil, errorf(Unreadable, "The document worker can't open %s.", filepath.Base(path))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errorf(Unreadable, "%s isn't a regular file.", filepath.Base(path))
	}
	if info.Size() > MaxInput {
		return nil, errTooBig
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxInput+1))
	if err != nil {
		return nil, errorf(Unreadable, "The document worker can't read %s.", filepath.Base(path))
	}
	if int64(len(data)) > MaxInput {
		return nil, errTooBig
	}
	return data, nil
}

// okOutput is a plain file the engine wrote at the top of its directory.
func okOutput(dir, name string) bool {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return false
	}
	info, err := os.Lstat(filepath.Join(dir, name))
	return err == nil && info.Mode().IsRegular()
}

// checkSaved holds what the engine saved to the same rules as what it was
// given, and to one more: every macro comes back byte for byte.
func checkSaved(path string, format Format, before *Package) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", errorf(Failed, "The document worker couldn't read back what the engine saved.")
	}
	after, err := checkPackage(data, format, io.Discard)
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			return "", errorf(Failed, "What the document engine saved doesn't pass omni's checks, so it was discarded: %s", e.Sentence)
		}
		return "", err
	}
	for _, m := range before.Macros {
		if !slices.ContainsFunc(after.Macros, func(a Macro) bool { return a.SHA256 == m.SHA256 }) {
			return "", errorf(Failed, "The document engine didn't keep the document's macros as they were, so the result was discarded.")
		}
	}
	return HashOf(data), nil
}

// staleError is what an edit against an old view gets back.
func staleError(input string) *Error {
	return errorf(Stale, "%s has changed since the view this edit names was made, so nothing was changed. Read the document again and make the edit against the new view.", filepath.Base(input))
}

// runEngine runs the engine on the checked copy and reads its one line.
func runEngine(j job, checked, out string) (*engineReply, error) {
	if len(j.Engine) == 0 {
		return nil, errorf(Unavailable, "No document engine is installed for this call.")
	}
	req := engineRequest{
		Op: j.Request.Op, Engine: j.Request.Engine, Format: j.Format, Input: checked, Out: out,
		Edits: j.Request.Edits, Pages: j.Request.Pages, MaxPages: j.Request.MaxPages,
		Sheet: j.Request.Sheet, Range: j.Request.Range, Cells: j.Request.Cells,
	}
	if j.Request.Op == OpCheck {
		req.MaxCells = maxGuardCells
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, errorf(Failed, "The document worker failed.")
	}
	cmd := exec.Command(j.Engine[0], j.Engine[1:]...)
	cmd.Env = j.Env
	cmd.Dir = j.Dir
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr capped
	stdout.max, stderr.max = maxReply, maxStderr
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	line := lastLine(stdout.Bytes())
	var r engineReply
	if len(line) == 0 || json.Unmarshal(line, &r) != nil {
		if bytes.Contains(stderr.Bytes(), []byte("heap out of memory")) || bytes.Contains(stderr.Bytes(), []byte("Allocation failed")) {
			return nil, errorf(Limit, "The document engine ran out of memory on this document, so it was stopped.")
		}
		if runErr != nil {
			return nil, errorf(Failed, "The document engine stopped without an answer.")
		}
		return nil, errorf(Failed, "The document engine gave an answer omni couldn't read.")
	}
	if !r.OK {
		return nil, engineSentence(j.Request.Op, sanitizeCode(r.Code))
	}
	return &r, nil
}

func lastLine(b []byte) []byte {
	b = bytes.TrimRight(b, "\r\n")
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		b = b[i+1:]
	}
	return b
}

// sanitizeCode keeps the code an engine gave, up to the first character a code
// can't have, and drops whatever followed it.
func sanitizeCode(code string) string {
	for i, r := range code {
		if !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '_' || i >= 40 {
			return code[:i]
		}
	}
	return code
}

// capped keeps the first max bytes written to it and drops the rest.
type capped struct {
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (c *capped) Bytes() []byte { return c.buf.Bytes() }

// structureLocked refuses to add a sheet to a workbook whose structure is
// protected, as Excel does. The engine's package would add it anyway.
func structureLocked(format Format, parts *partReader, edits []Edit) error {
	if format != Excel || !slices.ContainsFunc(edits, func(e Edit) bool { return e.Op == AddSheet }) {
		return nil
	}
	locked := false
	err := stream(parts, "xl/workbook.xml", func(_ []string, se xml.StartElement) {
		if se.Name.Local == "workbookProtection" {
			v := attr(se, "lockStructure")
			locked = locked || v == "1" || strings.EqualFold(v, "true")
		}
	}, nil, nil)
	if err != nil {
		return err
	}
	if locked {
		return &Error{Kind: Invalid, Code: "LOCKED_TARGET", Sentence: "The workbook's structure is protected, so a sheet can't be added. Nothing was changed."}
	}
	return nil
}

// addedPlaces keeps the places an engine says an edit made that are anchors a
// view gives, at most maxAdded of them: anything else isn't passed on.
func addedPlaces(in []AddedPlace) []AddedPlace {
	var out []AddedPlace
	for _, a := range in {
		if len(out) == maxAdded {
			break
		}
		if wordAnchor.MatchString(a.At) || shapeAnchor.MatchString(a.At) {
			a.Text = clip(a.Text, 80)
			out = append(out, a)
		}
	}
	return out
}

// maxAdded bounds the new places an edit's answer names.
const maxAdded = 50
