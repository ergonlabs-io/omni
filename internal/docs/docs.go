// Package docs is omni's document worker: the one place an Office document or
// a PDF is parsed, and the interface omni owns over the engines that do it.
//
// Documents are untrusted input, and the engines are young (BetterOffice) or
// have a history of parser bugs, so nothing here parses a document in the
// daemon. Each call is a process of its own, run under the sandbox:
//
//	daemon (Client) ── stdin/stdout ──▶ sandbox ▶ omni __omni-doc-worker ▶ node engine.mjs
//
// The worker is omni's own binary. It reads the document the call names,
// inflates every part with the bounds checked in the central directory,
// now held while the bytes actually come out (512 MiB in all, 10,000 entries,
// 1,000:1 for any entry), refuses a DTD anywhere a part is XML, and lists macros
// and external relationships itself. Only then does it write a copy, rebuilt from
// the bytes it checked, for the engine to open: the engine never sees the file
// the session named, so a package that reads one way to omni and another way to
// a zip library can't get past the check.
//
// The sandbox gives a call the session's folders to read, never to write, the
// staged engine to read and run, its own directory to write (the output path the
// daemon names, which is the sandbox's scratch), and no network. Node runs under
// its own permission model as well, which allows less again. A call is stopped
// past its time, or when the process group's resident memory passes its limit.
//
// A PDF goes through the same client and the same sandboxed worker, but no
// Node engine: PDFium, compiled to WebAssembly, runs inside the worker itself
// (package pdfium), with its memory capped and nothing of the machine mounted.
// See PDF.
//
// What comes back is omni's: a Result, or an *Error with a sentence omni wrote.
// Nothing an engine printed reaches the caller, since it can carry the
// document's text, a path or a stack.
package docs

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Format is an Office Open XML format.
type Format string

const (
	Word       Format = "docx"
	Excel      Format = "xlsx"
	PowerPoint Format = "pptx"
)

// FormatOf is a file's format by its extension, macro-enabled ones included.
func FormatOf(path string) (Format, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".docx", ".docm":
		return Word, true
	case ".xlsx", ".xlsm":
		return Excel, true
	case ".pptx", ".pptm":
		return PowerPoint, true
	}
	return "", false
}

// Engine chooses what does the work behind the interface. The zero value is
// BetterOffice, which does everything. DocxCore does Word only: read, edit and
// save, and no rendering.
//
// It is for omni's own tests, which compare the two engines. Nothing a person or a
// session runs can choose one: `omni doc` has no flag for it and the daemon never
// sets it, so every document a session touches goes through BetterOffice, and the
// choice is no part of `omni doc`'s surface.
type Engine string

const (
	BetterOffice Engine = ""
	DocxCore     Engine = "docx-core"
)

// Op is what a call does. Every call opens the document; there is no state
// between calls.
type Op string

const (
	// OpInventory lists the package's parts, macros and external relationships.
	// omni's own code does it: no engine runs.
	OpInventory Op = "inventory"
	// OpDiff compares checked snapshots by their views inside the worker.
	OpDiff Op = "diff"
	// OpView returns a page of the document's view: its text with anchors,
	// what a person can't see labelled, and its active content listed first.
	// omni's own code does it, in the worker: no engine runs.
	OpView Op = "view"
	// OpRead returns the document's text: paragraphs, sheets and cells, or slides.
	OpRead Op = "read"
	// OpEdit applies Edits in order and saves the result. It names the Hash
	// of the view it was made from, and is refused if the file has changed.
	// Every anchor and slide number is that view's: the engine finds each place
	// before it makes the first edit, so an earlier edit doesn't renumber a
	// later one's. A place an earlier edit changed (a replace's or comment's
	// paragraph or shape text) or removed (a slide) is refused, OVERLAPPING_EDITS.
	// Additions after one place keep their order.
	OpEdit Op = "edit"
	// OpRender draws pages or slides as PNG files.
	OpRender Op = "render"
	// OpRecalculate returns the computed value of each cell in Cells.
	OpRecalculate Op = "recalculate"
	// OpSave opens the document and saves it unchanged.
	OpSave Op = "save"
	// OpCheck is the guard's check of a document a turn changed: it compares the
	// document with Before, reopens it in the engine and, for a workbook,
	// recalculates it with two engines. It reports and never changes the file.
	OpCheck Op = "check"
)

// EditOp is one kind of edit.
type EditOp string

const (
	// ReplaceText replaces the first Find with Replace (Word), or every one on any
	// slide (PowerPoint). Tracked makes it a tracked change, in Word.
	ReplaceText EditOp = "replace_text"
	// InsertParagraph adds Text, in Style, after the first paragraph holding After.
	// Tracked makes the new paragraph a tracked insertion, signed by Author.
	// Each line of Text is a paragraph, and each takes the look of a paragraph
	// near it: the one Like names, one in the same style, or for text typed as a
	// bullet, a list item.
	InsertParagraph EditOp = "insert_paragraph"
	// DeleteParagraph removes the body paragraph At names (Word).
	DeleteParagraph EditOp = "delete_paragraph"
	// SetCells writes Values, or Formulas, to Range on Sheet.
	SetCells EditOp = "set_cells"
	// SetNumberFormat gives the cells of Range on Sheet the number format
	// NumberFormat, a pattern such as #,##0.00; "General" is a cell's own.
	SetNumberFormat EditOp = "set_number_format"
	// DeleteSlide removes slide number Slide.
	DeleteSlide EditOp = "delete_slide"
	// MoveSlide moves slide number Slide after slide number To.
	MoveSlide EditOp = "move_slide"
	// AddComment comments on Find in the paragraph At names (Word), with Text.
	AddComment EditOp = "add_comment"
	// AddSlide adds a slide after slide number To, or first with To 0, in the
	// layout of the slide it follows, or the layout named Layout, with that
	// layout's placeholders and no text.
	AddSlide EditOp = "add_slide"
	// SetText replaces all of the text of the shape At names on a slide with
	// Text, a paragraph a line. An empty placeholder takes text this way.
	SetText EditOp = "set_text"
	// SetChart gives the chart At names on a slide new Categories and the
	// values of each of its Series, in the chart and in its embedded workbook.
	SetChart EditOp = "set_chart"
	// AddChart draws Range on Sheet as a chart of kind Chart (column, bar,
	// line or pie), titled Text: its first column the categories, each other
	// column a series named by its first row. It goes beside the sheet's cells.
	AddChart EditOp = "add_chart"
	// AddSheet adds an empty sheet named Sheet to a workbook: after the sheet
	// named After, first with First, or last with neither.
	AddSheet EditOp = "add_sheet"
	// Recalculate calculates every formula in a workbook and saves the values.
	Recalculate EditOp = "recalculate"
	// InsertRows puts Count empty rows on Sheet at row Index, from 1, moving
	// that row and those below it down; they take the formatting of the row
	// above. InsertColumns does the same with columns, which take the
	// formatting of the column to their left. DeleteRows and DeleteColumns
	// remove Count rows or columns from Index. What points at the cells moves
	// with them: see rows.go.
	InsertRows    EditOp = "insert_rows"
	DeleteRows    EditOp = "delete_rows"
	InsertColumns EditOp = "insert_columns"
	DeleteColumns EditOp = "delete_columns"
)

// An Edit is one change, in omni's words rather than any engine's.
type Edit struct {
	Op       EditOp     `json:"op"`
	Find     string     `json:"find,omitempty"`
	Replace  string     `json:"replace,omitempty"`
	Tracked  bool       `json:"tracked,omitempty"`
	After    string     `json:"after,omitempty"`
	Text     string     `json:"text,omitempty"`
	Style    string     `json:"style,omitempty"`
	Sheet    string     `json:"sheet,omitempty"`
	Range    string     `json:"range,omitempty"`
	Values   [][]any    `json:"values,omitempty"`
	Formulas [][]string `json:"formulas,omitempty"`
	// NumberFormat is the pattern a SetNumberFormat gives its cells.
	NumberFormat string `json:"numberFormat,omitempty"`
	Slide        int    `json:"slide,omitempty"`
	To           int    `json:"to,omitempty"`
	// First puts an added sheet before every other.
	First bool `json:"first,omitempty"`
	// Index and Count are the rows or columns a row or column edit inserts or
	// deletes, numbered from 1 as the workbook stands when the edit is made.
	Index int `json:"index,omitempty"`
	Count int `json:"count,omitempty"`
	// At is the anchor of a view the edit is scoped to: a paragraph (p12), a
	// shape (s3.sp5) or slide (s3), or cells (Sheet1!B2:C3). An edit that names
	// one changes nothing outside it. See resolveAnchors.
	At string `json:"at,omitempty"`
	// Author signs a tracked change or a comment. Empty is "omni".
	Author string `json:"author,omitempty"`
	// Layout is the layout an added slide takes, by name.
	Layout string `json:"layout,omitempty"`
	// Chart is the kind of chart an AddChart draws.
	Chart string `json:"chart,omitempty"`
	// Categories and Series are a chart's new data: a label each, and each
	// series' values, one a category, with a new name where it has one.
	Categories []string      `json:"categories,omitempty"`
	Series     []ChartSeries `json:"series,omitempty"`

	// What the worker found At to be, for the engine to find the same place
	// and check it is the same: the engine's own paragraph number in the body,
	// or a shape's name, with the text the worker read there.
	Story     string `json:"story,omitempty"`
	Para      int    `json:"para,omitempty"`
	Shape     string `json:"shape,omitempty"`
	PlaceText string `json:"placeText,omitempty"`
	// Part is the package part of the chart a SetChart changes.
	Part string `json:"part,omitempty"`
	// Like is the paragraph an inserted one takes its look from (Word), by its
	// anchor. The worker finds it as LikeText, the text it read there, and
	// LikeIndex, its number in the view.
	Like      string `json:"like,omitempty"`
	LikeText  string `json:"likeText,omitempty"`
	LikeIndex int    `json:"likeIndex,omitempty"`
}

// ChartSeries is one series of a chart's new data. An empty Name keeps the
// series' own.
type ChartSeries struct {
	Name   string    `json:"name,omitempty"`
	Values []float64 `json:"values"`
}

// CellRange names cells on a sheet, as A1 or A1:C9.
type CellRange struct {
	Sheet string `json:"sheet"`
	Range string `json:"range"`
}

// Request is one call.
type Request struct {
	Op     Op     `json:"op"`
	Engine Engine `json:"engine,omitempty"`
	// Input is the document, an absolute path the session can read.
	Input string `json:"input"`
	Edits []Edit `json:"edits,omitempty"`
	// Fill is what an edit of a PDF puts in its form's fields.
	Fill []FormFill `json:"fill,omitempty"`
	// Hash is the file's hash as a view gave it. An edit must name it, and is
	// refused if the file no longer has it.
	Hash string `json:"hash,omitempty"`
	// Offset is the first item of a view's page, from 0.
	Offset int `json:"offset,omitempty"`
	// Pages to render, from 1. None means from the first, up to MaxPages.
	Pages    []int `json:"pages,omitempty"`
	MaxPages int   `json:"maxPages,omitempty"`
	// Sheet and Range narrow a Read of a workbook to those cells.
	Sheet string      `json:"sheet,omitempty"`
	Range string      `json:"range,omitempty"`
	Cells []CellRange `json:"cells,omitempty"`
	// Before is the document as it was before the change a Check is of: an
	// absolute path the call can read, or empty for a document that is new.
	Before string `json:"before,omitempty"`
	// DiffDeleted compares Before to an absent document; Input still names its format.
	DiffDeleted bool `json:"diffDeleted,omitempty"`
	// MaxDiffBytes bounds a semantic diff, including its omission summary.
	MaxDiffBytes int `json:"maxDiffBytes,omitempty"`
	// Drawn is what the drawn check found of a PDF, for a view or a read to
	// label.
	Drawn *DrawnInput `json:"drawn,omitempty"`
	// Grant is directories of the daemon's own that the call reads, as a check's
	// copies are: an edit's private result, for a diff to compare. The worker is
	// never sent it; the sandbox gives them to it to read and no more.
	Grant []string `json:"-"`
}

// Result is what a call found or made. Files are in Dir, which the caller owns
// and removes; nothing else a call writes survives it.
type Result struct {
	Format Format        `json:"format"`
	Diff   *SemanticDiff `json:"diff,omitempty"`
	// Hash is the SHA-256 of the file the call read, as "sha256:<hex>".
	Hash       string     `json:"hash"`
	View       *View      `json:"view,omitempty"`
	Package    *Package   `json:"package,omitempty"`
	Paragraphs []TextItem `json:"paragraphs,omitempty"`
	Sheets     []Sheet    `json:"sheets,omitempty"`
	Cells      []Cell     `json:"cells,omitempty"`
	Slides     []Slide    `json:"slides,omitempty"`
	// Truncated is what a read gave only the first of, when the document has more
	// than one read returns: "paragraphs", "cells" or "slides".
	Truncated string `json:"truncated,omitempty"`
	Pages     []Page `json:"pages,omitempty"`
	PageCount int    `json:"pageCount,omitempty"`
	// PDF is what an inventory or view found in a PDF besides its text.
	PDF *PDFInfo `json:"pdf,omitempty"`
	// Text is a read PDF's pages.
	Text []PageText `json:"text,omitempty"`
	// Drawn is what a cross-check found, a page at a time.
	Drawn   []DrawnCheck `json:"drawn,omitempty"`
	Applied []Applied    `json:"applied,omitempty"`
	// Unfilled is, when a PDF's form wasn't filled and nothing was saved, each
	// field asked for and why it couldn't be.
	Unfilled []FilledField `json:"unfilled,omitempty"`
	// Added is the places an edit made, by the anchors a read of the saved
	// document gives them: new paragraphs, and a new slide's placeholders.
	Added []AddedPlace `json:"added,omitempty"`
	// Inspect is what an OpInspect found.
	Inspect *Inspection `json:"inspect,omitempty"`
	// Check is what a Check found.
	Check *Check `json:"check,omitempty"`
	// Saved is the document an Edit or a Save wrote, a path in Dir.
	Saved string `json:"saved,omitempty"`
	// SavedHash is the hash of Saved, which a next edit of it names.
	SavedHash string `json:"savedHash,omitempty"`
	// Dir holds the call's output files.
	Dir string `json:"-"`
	// PeakRSS is the most resident memory the call's processes were seen to
	// hold, in bytes, as sampled.
	PeakRSS int64 `json:"-"`
}

// Package is what the worker read of the package itself, before any engine.
type Package struct {
	Parts    []PartInfo `json:"parts"`
	Inflated int64      `json:"inflated"`
	// Macros are the VBA projects, by part name and SHA-256. They are kept as
	// they are and never run.
	Macros []Macro `json:"macros,omitempty"`
	// External are relationships to anything outside the package. None is ever
	// fetched here, but Office fetches them when a person opens the file.
	External []External `json:"external,omitempty"`
}

type PartInfo struct {
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	ContentType string `json:"contentType,omitempty"`
}

type Macro struct {
	Part   string `json:"part"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type External struct {
	Part   string `json:"part"`
	ID     string `json:"id"`
	Type   string `json:"type"`
	Target string `json:"target"`
}

type TextItem struct {
	Ref   string `json:"ref"`
	Text  string `json:"text"`
	Style string `json:"style,omitempty"`
}

type Sheet struct {
	Name  string `json:"name"`
	Range string `json:"range,omitempty"`
}

type Cell struct {
	Sheet   string `json:"sheet"`
	Cell    string `json:"cell"`
	Value   *Value `json:"value"`
	Formula string `json:"formula,omitempty"`
	Text    string `json:"text,omitempty"`
}

// Value is a cell's value: Kind is number, bool, string or error. A nil *Value
// is an empty cell.
type Value struct {
	Kind  string `json:"kind"`
	Value any    `json:"value"`
}

type Slide struct {
	Index int      `json:"index"`
	Title string   `json:"title"`
	Text  []string `json:"text,omitempty"`
}

type Page struct {
	Page   int    `json:"page"`
	File   string `json:"file"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// Warnings say what the renderer couldn't draw. A preview is approximate.
	Warnings []string `json:"warnings,omitempty"`
	// Marks are the places on a PDF's page that a person is told about, such as
	// text labelled hidden.
	Marks []Mark `json:"marks,omitempty"`
}

// AddedPlace is a place an edit made: its anchor, a shape's name, and how a
// paragraph's text starts as it was saved.
type AddedPlace struct {
	At   string `json:"at"`
	Name string `json:"name,omitempty"`
	Text string `json:"text,omitempty"`
}

type Applied struct {
	Op      EditOp `json:"op"`
	Changes int    `json:"changes"`
}

// Kind is what went wrong, for a caller to act on.
type Kind string

const (
	// Refused: the document breaks a hostile-file rule. Nothing parsed it.
	Refused Kind = "refused"
	// Unreadable: it isn't a document the worker can open.
	Unreadable Kind = "unreadable"
	// Invalid: the request can't be done to this document.
	Invalid Kind = "invalid"
	// Limit: the call ran out of time or memory and was stopped.
	Limit Kind = "limit"
	// Failed: the engine or the worker failed.
	Failed Kind = "failed"
	// Unavailable: no worker could run here.
	Unavailable Kind = "unavailable"
	// Stale: an edit named a hash the file no longer has. Nothing was changed.
	Stale Kind = "stale"
)

// Error is a call that didn't work. Its message is omni's own sentence.
type Error struct {
	Kind Kind `json:"kind"`
	// Sentence is said to a person or a model as it is.
	Sentence string `json:"sentence"`
	// Code is the engine's error code, if it gave one: letters, digits and
	// underscores, for logs.
	Code string `json:"code,omitempty"`
	// Hash is the file's SHA-256, as "sha256:<hex>", on a PDF that needs a
	// password: what a person's answer names.
	Hash string `json:"hash,omitempty"`
}

func (e *Error) Error() string { return e.Sentence }

// CannotApply says the request was refused as omni doc reads it, before the
// document's content was looked at: its words, not the document's, are wrong. A
// preview that fails this way can end the call without asking anyone, and its
// sentence tells the model nothing of the document.
func (e *Error) CannotApply() bool { return e.Code == "usage" }

func errorf(kind Kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Sentence: fmt.Sprintf(format, args...)}
}

// IsKind reports whether err is an *Error of that kind.
func IsKind(err error, kind Kind) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == kind
}

// engineSentence turns an engine's error code into what omni says about it.
func engineSentence(op Op, code string) *Error {
	e := &Error{Kind: Invalid, Code: code}
	switch {
	case code == "INVALID_XML" || code == "MALFORMED" || code == "PARSE_ERROR" || code == "INVALID_PACKAGE":
		e.Kind = Unreadable
		e.Sentence = "The document engine couldn't read this document."
	case code == "ANCHOR_MISMATCH":
		e.Sentence = "The document engine reads that anchor's place differently from the view, so nothing was changed. Read the document again; if it happens again, that place can't be edited this way."
	case code == "OVERLAPPING_EDITS":
		// The view and the engine agree, and the call's own edits collide: an
		// earlier one changed or removed the place a later one names.
		e.Sentence = "An earlier edit in this call changed or removed the place a later edit names, so nothing was changed. Make those edits in separate calls, reading the document again between them."
	case code == "STALE_VERSION" || code == "STALE_TARGET" || code == "STALE_CURSOR":
		// The engine's own version or revision no longer matches what the edit
		// read: the document changed between the read and the edit.
		e.Kind = Stale
		e.Sentence = "The document engine finds the document different from the view this edit was made against, so nothing was changed. Read the document again; if it happens again, that place can't be edited this way."
	case code == "AMBIGUOUS_MATCH" || code == "AMBIGUOUS_TEXT":
		e.Sentence = "The text to change is there more than once, so nothing was changed. Give more of it, so that it is there once."
	case code == "NOT_FOUND" || code == "UNKNOWN_MATCH":
		e.Sentence = "The text to change isn't in the document."
	case code == "UNKNOWN_LAYOUT":
		e.Sentence = "The deck has no layout of that name. A layout's name is as PowerPoint shows it, such as Title and Content."
	case code == "CHART_SERIES":
		e.Sentence = "The chart has a different number of series from the edit, so nothing was changed. Give values for each of its series, in its order."
	case code == "UNSUPPORTED_CHART":
		e.Sentence = "That chart's data isn't a single column of its embedded workbook for each series and its labels, so omni can't change it."
	case strings.HasSuffix(code, "_OUT_OF_RANGE") || strings.HasPrefix(code, "UNKNOWN_"):
		e.Sentence = "That page, slide, sheet or cell isn't in the document."
	case code == "UNSUPPORTED_FORMAT":
		e.Sentence = "That can't be done to this kind of document. " + StopSentence
	case strings.HasPrefix(code, "UNSUPPORTED"):
		e.Sentence = "The document engine doesn't support that change. " + StopSentence
	case code == "LAST_SLIDE" || code == "LAST_SHEET" || code == "LAST_PARAGRAPH":
		e.Sentence = "That would leave the document empty, so nothing was changed."
	case code == "PROTECTED_CONTENT" || code == "LOCKED_SHEET" || code == "LOCKED_TARGET":
		e.Sentence = "That part of the document is protected, so nothing was changed."
	case code == "SHEET_EXISTS":
		e.Sentence = "The workbook has a sheet with that name already (names are compared ignoring case), so nothing was changed."
	case code == "SHEET_FULL":
		e.Sentence = "That would push cells past the last row or column a sheet can have, so nothing was changed."
	case code == "CELL_LIMIT":
		// A sheet's used range is more cells than the engine will look through.
		e.Kind = Limit
		e.Sentence = "A sheet's used range has more cells than the document engine will look through, so omni stopped there and changed nothing."
	case code == "FILE_TOO_LARGE" || code == "PAGE_TOO_LARGE" || strings.HasSuffix(code, "_LIMIT"):
		e.Kind = Limit
		e.Sentence = "The document or the change is larger than the document engine allows."
	case code == "TEXT_TRUNCATED":
		// The engine could not hand over all of a text, and omni won't compare
		// or edit against part of one.
		e.Kind = Limit
		e.Sentence = "The document engine can't hand over all of that text, so omni won't read or change it from a part of it."
	case code == "LIKE_GONE":
		e.Sentence = "The paragraph \"like\" names can't be copied from: an earlier edit in this call changed or removed it, or it holds a text box. Nothing was changed. Name another paragraph that looks the same, or make the edits in separate calls."
	case code == "NO_CHANGE":
		e.Sentence = "The document already reads as that edit would leave it, so nothing was changed. Go on to the next edit."
	case code == "TEXT_MISMATCH":
		e.Sentence = "The text at that place isn't what the edit expected, so nothing was changed. Read the document again and copy the text from the view."
	case code == "OVERLAPPING_STEPS":
		e.Sentence = "Two edits in this call change the same text, so nothing was changed. Make them one edit, or make them in separate calls."
	case code == "INVALID_ARGUMENT" || code == "INVALID_EDIT":
		// What is wrong with an edit's own words is caught before the engine
		// (lineProblem), so this is something omni doesn't know about it.
		e.Sentence = "The document engine wouldn't take one of the edits as it is written, so nothing was changed. Trying small variations won't help: check its keys against omni doc help for this kind of file, or make the edits one at a time to find which it is."
	case strings.HasPrefix(code, "INVALID_"):
		e.Sentence = "The change isn't valid for this document, so nothing was changed."
	default:
		e.Kind = Failed
		e.Sentence = fmt.Sprintf("The document engine couldn't %s this document.", verb(op))
	}
	return e
}

// StopSentence ends a refusal of something omni doc can't do. A model told only
// "not supported" goes looking for another way: python libraries, pip, brew,
// a file built by hand. Each damages documents or the Mac, so the refusal says
// the search is over and what to do instead.
const StopSentence = "omni can't do this, and no other tool on this Mac will be used for it. Don't install anything, look for other programs, or write the file by hand. Finish what you can, then tell the person plainly that this part wasn't done."

func verb(op Op) string {
	switch op {
	case OpEdit:
		return "edit"
	case OpRender:
		return "render"
	case OpRecalculate:
		return "recalculate"
	case OpSave:
		return "save"
	}
	return "read"
}
