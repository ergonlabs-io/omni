package api

import (
	"context"
	"encoding/base64"
	"errors"
	"path"
	"strings"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
)

// The desktop app shows the Office document a turn changed in a pane beside the chat,
// as it shows the browser (DOC-09, BR-31). It draws pages of the file as the turn left
// it and as it was before, beside the guard's findings and the turn's diff, which
// clients already read from the log.
//
// Pages are captures, as the browser's frames are (report, 5.8): they go to the
// connection that asked, in its reply, and nowhere else. They are never written to a
// session's log, the checkpoint store, a recording, the bridge or another client.
// They're drawn by the sandboxed document worker, from the checkpoint store's copy of
// the file: nothing here, and nothing in the app, parses a document.

// grantDocument is a person's own view of a document's pages. A paired phone doesn't
// get it: a page is a capture, and the phone gets the diff and the findings, which are
// words.
const grantDocument = "document.view"

const (
	// CodeNoPreview is a document omni can't draw. The message is omni's own sentence,
	// written to be shown.
	CodeNoPreview = "no_preview"
	// CodeNotInTurn is a file the turn didn't change.
	CodeNotInTurn = "not_in_turn"
)

// documentPagesBytes bounds the PNG in one reply, under the protocol's frame. Pages
// past it are left for another call, and the reply says how many were drawn.
const documentPagesBytes = 10 << 20

// Approximate is what a pane says about its pages. The figures are DOC-01's, measured
// against Word's and PowerPoint's own drawing.
const Approximate = "This preview is approximate: it isn't Word's or PowerPoint's own drawing. In omni's tests it scored 0.82 for likeness to Word's and 0.91 to PowerPoint's, and it leaves out watermarks. Open the file to see it exactly."

// ApproximatePDF is what a pane says about a PDF's pages: they are omni's own
// drawing, in its sandbox, never a viewer's, and the boxes are what omni's rules found.
const ApproximatePDF = "These pages are drawn by omni’s PDF engine in a sandbox, not by a PDF viewer. The boxes mark text omni told the model about because a person reading the page wouldn’t see it. omni’s rules can miss some hidden text."

var (
	// ErrNoDocumentPreview is a daemon with no document worker to draw with.
	ErrNoDocumentPreview = errors.New("this daemon can't draw document pages")
	// ErrNotInTurn is a file the turn named didn't change.
	ErrNotInTurn = errors.New("that turn didn't change that file")
)

// DocumentError is the worker's no, with its own sentence.
type DocumentError struct{ Sentence string }

func (e *DocumentError) Error() string { return e.Sentence }

// DocumentPages draws a native session's Office files from its checkpoints. It is an
// interface because the daemon owns the store and the worker, and imports this package.
type DocumentPages interface {
	// DocumentPages draws pages of path, relative to the session's working tree, as
	// turn left it, or with before, as it was before the turn. No pages is the first
	// ones. A side the file wasn't there on is Absent.
	DocumentPages(ctx context.Context, meta event.SessionMeta, turn event.TurnID, path string, before bool, pages []int) (DocumentPagesResult, error)
}

type DocumentPagesParams struct {
	SessionID event.SessionID `json:"sessionId"`
	// TurnID is the turn whose change the pane shows: the document_check's turn, or a
	// turn diff's.
	TurnID event.TurnID `json:"turnId"`
	// Path is the file, relative to the session's working tree, as the diff and the
	// check name it.
	Path string `json:"path"`
	// Side is "after", the file as the turn left it, or "before", as it was before.
	Side string `json:"side"`
	// Pages to draw, from 1, at most 8. None is the first ones.
	Pages []int `json:"pages,omitempty"`
}

type DocumentPagesResult struct {
	// Absent says the file wasn't there on that side: the turn made it, or deleted it.
	Absent bool `json:"absent,omitempty"`
	// Hash is the SHA-256 of the side drawn, as "sha256:<hex>".
	Hash      string         `json:"hash,omitempty"`
	PageCount int            `json:"pageCount,omitempty"`
	Pages     []DocumentPage `json:"pages,omitempty"`
	// Left is how many pages asked for weren't drawn, to keep the reply small. Ask
	// for them again.
	Left int `json:"left,omitempty"`
	// Approximate is the sentence a pane shows beside its pages.
	Approximate string `json:"approximate"`
}

// DocumentPage is one drawn page. PNG is base64, in JSON.
type DocumentPage struct {
	Page   int `json:"page"`
	Width  int `json:"width"`
	Height int `json:"height"`
	// Warnings say what the engine couldn't draw on it.
	Warnings []string `json:"warnings,omitempty"`
	// Marks are the places on a PDF's page the model was told about, to draw over
	// the image where they sit: text labelled hidden now, and DOC-18's mismatches.
	// An Office page has none.
	Marks []DocumentMark `json:"marks,omitempty"`
	PNG   []byte         `json:"png"`
}

// DocumentMark is one place on a drawn page. Kind is "hidden" or "mismatch", and
// a client shows a kind it doesn't know as a plain mark with its label. Boxes are
// fractions of the image from its top left, four numbers each (left, top, right, bottom), so a client
// only scales them. Text is the document's, to be shown as text and nothing else.
type DocumentMark struct {
	Kind    string      `json:"kind"`
	Codes   []string    `json:"codes,omitempty"`
	Label   string      `json:"label"`
	Text    string      `json:"text,omitempty"`
	Boxes   [][]float64 `json:"boxes,omitempty"`
	OffPage bool        `json:"offPage,omitempty"`
}

func documentMethods() []method {
	return []method{
		def("document.pages", grantDocument, (*call).documentPages),
		def("document.passwordAsks", grantDocumentPassword, (*call).documentPasswordAsks),
		def("document.password", grantDocumentPassword, (*call).documentPassword),
	}
}

// grantDocumentPassword is a person giving a PDF's password. A paired phone doesn't
// get it: a password travels only from the person's own machine to the daemon, as a
// gateway's key does, and never through the relay.
const grantDocumentPassword = "document.password"

// CodeWrongPassword is a password that didn't open the PDF. The message is omni's
// sentence, to show beside the field, and the person can try again.
const CodeWrongPassword = "wrong_password"

var (
	// ErrNoPasswordAsked is a hash no PDF of the session is waiting on.
	ErrNoPasswordAsked = errors.New("no document in this session is waiting for that password")
)

// DocumentPasswordError is a password the worker couldn't open the PDF with, or a
// PDF that changed since it asked, in omni's words. It never holds the password.
type DocumentPasswordError struct {
	Sentence string
	Wrong    bool
}

func (e *DocumentPasswordError) Error() string { return e.Sentence }

// DocumentPasswords takes a person's password for a PDF a native session asked one
// for: the daemon tries it in the worker and keeps it in memory for that session.
type DocumentPasswords interface {
	DocumentPassword(ctx context.Context, meta event.SessionMeta, hash, password string) error
	// DocumentAsks are the PDFs the session is waiting on a password for.
	DocumentAsks(meta event.SessionMeta) []event.DocumentAsk
}

type DocumentAsksResult struct {
	// Asks are the PDFs waiting, by path. A document_password notice says when one
	// starts; this says which still are, as the daemon remembers them while it runs.
	Asks []event.DocumentAsk `json:"asks"`
}

// documentPasswordAsks lists what a session waits on a person's password for.
func (c *call) documentPasswordAsks(p SessionRef) (DocumentAsksResult, error) {
	keys, meta, err := c.passwordSession(p.SessionID)
	if err != nil {
		return DocumentAsksResult{}, err
	}
	asks := keys.DocumentAsks(meta)
	if asks == nil {
		asks = []event.DocumentAsk{}
	}
	return DocumentAsksResult{Asks: asks}, nil
}

// passwordSession is the native session a password call is about.
func (c *call) passwordSession(id event.SessionID) (DocumentPasswords, event.SessionMeta, error) {
	keys, ok := c.s.cfg.Native.(DocumentPasswords)
	if !ok {
		return nil, event.SessionMeta{}, fail(rpcServerError, CodeNoPreview, "This daemon can't open documents.")
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, id)
	if err != nil {
		return nil, event.SessionMeta{}, err
	}
	if meta.Kind != nativeKind {
		return nil, event.SessionMeta{}, fail(rpcServerError, CodeNotNative, "session %s is a wrapped session, and omni opens no documents for it", id)
	}
	return keys, meta, nil
}

// DocumentPasswordParams carries a password in, and is the only call that does. No
// answer or error holds it, nothing logs it, and it has no clientMsgId, so no request
// is kept: a retry is just another try.
type DocumentPasswordParams struct {
	SessionID event.SessionID `json:"sessionId"`
	// Hash is the documentAsk's: the file as it was when it asked.
	Hash     string `json:"hash"`
	Password string `json:"password"`
}

// documentPassword is a person's answer to a document_password notice. It takes no
// lease: the session's next read of the file uses it.
func (c *call) documentPassword(p DocumentPasswordParams) (Empty, error) {
	if !strings.HasPrefix(p.Hash, "sha256:") {
		return Empty{}, invalidParams("hash is the documentAsk's, as \"sha256:<hex>\"")
	}
	keys, meta, err := c.passwordSession(p.SessionID)
	if err != nil {
		return Empty{}, err
	}
	err = keys.DocumentPassword(c.ctx, meta, p.Hash, p.Password)
	var de *DocumentPasswordError
	switch {
	case errors.Is(err, ErrNoPasswordAsked):
		return Empty{}, invalidParams("no document in this session is waiting for that password")
	case errors.As(err, &de) && de.Wrong:
		return Empty{}, fail(rpcServerError, CodeWrongPassword, "%s", de.Sentence)
	case errors.As(err, &de):
		return Empty{}, fail(rpcServerError, CodeNoPreview, "%s", de.Sentence)
	case err != nil:
		// Whatever else failed is said without the request in it.
		return Empty{}, fail(rpcServerError, CodeNoPreview, "omni couldn't try that password.")
	}
	return Empty{}, nil
}

// documentPages is a read: it takes no lease on the session, and a turn may be running.
func (c *call) documentPages(p DocumentPagesParams) (DocumentPagesResult, error) {
	pages, ok := c.s.cfg.Native.(DocumentPages)
	if !ok {
		return DocumentPagesResult{}, fail(rpcServerError, CodeNoPreview, "This daemon can't draw document pages.")
	}
	if p.TurnID == "" {
		return DocumentPagesResult{}, invalidParams("turnId is required")
	}
	if p.Side != "before" && p.Side != "after" {
		return DocumentPagesResult{}, invalidParams(`side is "before" or "after"`)
	}
	rel, err := relDocument(p.Path)
	if err != nil {
		return DocumentPagesResult{}, err
	}
	if len(p.Pages) > 8 {
		return DocumentPagesResult{}, invalidParams("at most 8 pages at a time")
	}
	for _, n := range p.Pages {
		if n < 1 {
			return DocumentPagesResult{}, invalidParams("pages are numbered from 1")
		}
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return DocumentPagesResult{}, err
	}
	if meta.Kind != nativeKind {
		return DocumentPagesResult{}, fail(rpcServerError, CodeNotNative, "session %s is a wrapped session, and only native sessions keep the checkpoints pages are drawn from", p.SessionID)
	}
	res, err := pages.DocumentPages(c.ctx, meta, p.TurnID, rel, p.Side == "before", p.Pages)
	var de *DocumentError
	switch {
	case errors.Is(err, ErrNotInTurn):
		return DocumentPagesResult{}, fail(rpcServerError, CodeNotInTurn, "That turn didn't change %s.", rel)
	case errors.Is(err, ErrNoDocumentPreview):
		return DocumentPagesResult{}, fail(rpcServerError, CodeNoPreview, "This daemon can't draw document pages.")
	case errors.As(err, &de):
		return DocumentPagesResult{}, fail(rpcServerError, CodeNoPreview, "%s", de.Sentence)
	case err != nil:
		return DocumentPagesResult{}, err
	}
	res.Approximate = Approximate
	if path.Ext(strings.ToLower(rel)) == ".pdf" {
		res.Approximate = ApproximatePDF
	}
	// Keep the reply under the frame: what's left is asked for again.
	size := 0
	for i, pg := range res.Pages {
		size += base64.StdEncoding.EncodedLen(len(pg.PNG))
		if size > documentPagesBytes && i > 0 {
			res.Left = len(res.Pages) - i
			res.Pages = res.Pages[:i]
			break
		}
	}
	return res, nil
}

// relDocument is a path a diff or a check names: relative to the working tree, inside
// it, and an Office document or PDF a worker can draw. A workbook has no pages to draw.
func relDocument(p string) (string, error) {
	if p == "" || strings.ContainsRune(p, 0) || strings.Contains(p, `\`) || path.IsAbs(p) {
		return "", invalidParams("path is a file in the session's working tree, as its diff names it")
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") || clean != p {
		return "", invalidParams("path is a file in the session's working tree, as its diff names it")
	}
	if strings.EqualFold(path.Ext(clean), ".pdf") {
		return clean, nil
	}
	format, ok := docs.FormatOf(clean)
	if !ok {
		return "", fail(rpcServerError, CodeNoPreview, "%s isn't a Word document, a deck or a PDF, so omni has no pages to draw.", path.Base(clean))
	}
	if format == docs.Excel {
		return "", fail(rpcServerError, CodeNoPreview, "omni doesn't draw a workbook's pages. Its changes are in the diff.")
	}
	return clean, nil
}
