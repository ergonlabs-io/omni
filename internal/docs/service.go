package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Service answers `omni doc` for one session's commands: it is the session's
// tools.Documents. Every path is the session's to reach, by its sandbox's own
// checks, every document is opened by the sandboxed worker, and what a document
// shows the model taints the session by where the file came from, marked
// before the reply leaves.
type Service struct {
	Client *Client
	// TurnDiff is the session's checkpoint store, never a caller-selected store.
	TurnDiff func(context.Context, event.TurnID) (TurnChanges, error)
	// Fetched says whether the session had brought in content from the network,
	// by a command or an MCP server, at or before t. A file it changed since then
	// may be something it fetched. A page its browser showed isn't that: the
	// browser's downloads carry a download mark. Nil means it never has.
	Fetched func(ctx context.Context, t time.Time) (bool, error)
	// Renders is where `omni doc render` draws when it isn't told where: a
	// directory the session's commands can read. Empty means it must be told.
	Renders string
	// Xattr reads a file's extended attribute, for the marks a browser or a mail
	// client leaves on what it saved. Nil is the system's.
	Xattr func(path, name string) (bool, error)
	// OCR is the OCR model installed on this machine that `omni doc look` reads
	// pages with. Nil means none, and pages go to the session's model instead.
	OCR LocalOCR
	// OCRProblem says why there is no OCR model when the person turned local OCR
	// on (native.local_ocr), in a phrase. Empty when it is off or there is one.
	OCRProblem string
	// Sending says where pictures of pages would go, and whether they may. Nil
	// means nowhere: they are never sent.
	Sending func() Sending
	// PagesPerTurn is how many pictures of pages one turn may show the model. 0
	// means DefaultPagesPerTurn.
	PagesPerTurn int

	budget pageBudget
	drawn  drawnState
}

// Close stops the drawn checks still queued and removes the staged engine.
func (s *Service) Close() error {
	s.drawn.mu.Lock()
	s.drawn.init()
	s.drawn.cancel()
	s.drawn.mu.Unlock()
	return s.Client.Close()
}

var _ tools.Documents = (*Service)(nil)

// Serve answers one call.
func (s *Service) Serve(ctx context.Context, conn io.ReadWriter, env tools.Env) {
	var req docwire.CLIRequest
	if err := docwire.ReadFrame(conn, &req); err != nil {
		return
	}
	reply := s.Handle(ctx, req, env)
	_ = docwire.WriteFrame(conn, reply)
}

// Handle answers a request.
func (s *Service) Handle(ctx context.Context, req docwire.CLIRequest, env tools.Env) docwire.CLIReply {
	var (
		out string
		err error
	)
	switch req.Verb {
	case "new":
		out, err = s.create(ctx, req, env)
	case "read":
		out, err = s.read(ctx, req, env)
	case "edit":
		out, err = s.edit(ctx, req, env)
	case "render":
		out, err = s.render(ctx, req, env)
	case "look":
		out, err = s.look(ctx, req, env)
	case "diff":
		var differ bool
		out, differ, err = s.diff(ctx, req, env)
		if err == nil && differ {
			return docwire.CLIReply{Exit: docwire.ExitFound, Stdout: out}
		}
	case "check":
		var found bool
		out, found, err = s.check(ctx, req, env)
		if err == nil && found {
			return docwire.CLIReply{Exit: docwire.ExitFound, Stdout: out}
		}
	default:
		err = usage("there is no omni doc %s", quote(req.Verb, 40))
	}
	if err != nil && IsPasswordAsk(err) {
		err = s.askPassword(env, err)
	}
	if err != nil {
		exit, kind := failure(err)
		reply := docwire.CLIReply{Exit: exit, Error: sentence(err)}
		if req.JSON {
			reply.Stdout = docwire.ErrorJSON(req.Verb, kind, reply.Error)
		}
		return reply
	}
	return docwire.CLIReply{Exit: docwire.ExitOK, Stdout: out}
}

// failure is how a failed call exits and the kind --json names it by: one of
// docwire's kinds, which are the command's contract. Kind is the worker's own, and
// its values happen to be spelt the same.
func failure(err error) (exit int, kind string) {
	var e *Error
	if !errors.As(err, &e) {
		return docwire.ExitFailed, docwire.KindFailed
	}
	switch {
	case e.Kind == Unavailable:
		return docwire.ExitUnavailable, docwire.KindUnavailable
	case e.Kind == Invalid && strings.HasPrefix(e.Code, "usage"):
		return docwire.ExitUsage, docwire.KindUsage
	}
	switch e.Kind {
	case Refused:
		kind = docwire.KindRefused
	case Unreadable:
		kind = docwire.KindUnreadable
	case Invalid:
		kind = docwire.KindInvalid
	case Limit:
		kind = docwire.KindLimit
	case Stale:
		kind = docwire.KindStale
	default:
		kind = docwire.KindFailed
	}
	return docwire.ExitFailed, kind
}

// askPassword puts a PDF's need for a password to the session's person, in a notice
// their app answers through the daemon, and tells the model only that it was asked.
// The model never gets a way to give one: `omni doc` has no field for it.
func (s *Service) askPassword(env tools.Env, err error) error {
	var e *Error
	errors.As(err, &e)
	a, ok := s.Client.opts.Passwords.Asked(e.Hash)
	if !ok || env.Sink == nil {
		return errorf(e.Kind, "%s Only a person can give omni a PDF's password, in omni's app, and none can be asked here.", e.Sentence)
	}
	text := fmt.Sprintf("%s needs a password to open. Give it in omni's app, or with omni unlock and this session at your terminal: it goes to omni's document worker and nowhere else.", a.Name())
	if a.Wrong {
		text = fmt.Sprintf("The password given for %s didn't open it. Give it again in omni's app, or with omni unlock.", a.Name())
	}
	item := event.Item{ID: event.ItemID("note:doc-password:" + strconv.FormatInt(time.Now().UnixNano(), 36)), Version: event.Version,
		Body: event.Notice{Level: "warn", Code: event.NoticeDocumentPassword, Text: text, DocumentAsk: &event.DocumentAsk{Path: a.Path, Hash: a.Hash, Wrong: a.Wrong}}}
	if emitErr := env.Sink.Emit(item); emitErr != nil {
		return errorf(e.Kind, "%s omni couldn't ask the person for its password.", e.Sentence)
	}
	return errorf(e.Kind, "%s omni has asked the person for its password, in omni's app, outside this conversation. Once they have given it, run the same command again. Never ask them for it here and never write it anywhere: only omni's app can take it.", e.Sentence)
}

// sentence is what a failure says. A context's end is said plainly.
func sentence(err error) string {
	var e *Error
	switch {
	case errors.As(err, &e):
		return e.Sentence
	case errors.Is(err, context.Canceled):
		return "the session's call ended, so the document call was stopped"
	case errors.Is(err, context.DeadlineExceeded):
		return "the document call ran out of time"
	}
	return "the document call failed"
}

func usage(format string, args ...any) *Error {
	e := errorf(Invalid, format, args...)
	e.Code = "usage"
	return e
}

// files are a request's paths, each made absolute against where the command
// ran and held to what the session can read.
func (s *Service) files(req docwire.CLIRequest, env tools.Env, want int) ([]string, error) {
	if len(req.Files) != want {
		if want == 1 {
			return nil, usage("omni doc %s takes one document", req.Verb)
		}
		return nil, usage("omni doc %s takes two documents", req.Verb)
	}
	var out []string
	for _, f := range req.Files {
		p, err := s.place(req.Cwd, f, env)
		if err != nil {
			return nil, err
		}
		if err := env.Sandbox.CheckRead(p); err != nil {
			return nil, errorf(Invalid, "%s isn't a file this session can read.", f)
		}
		if _, ok := FormatOf(p); !ok {
			switch {
			case isPDF(p) && (req.Verb == "read" || req.Verb == "render" || req.Verb == "look" || req.Verb == "check"):
			case isPDF(p) && req.Verb == "edit":
			case isPDF(p):
				return nil, errorf(Invalid, "omni doc %s doesn't take a PDF: a PDF can be read, rendered, looked at and checked, and its form filled with omni doc edit, but not diffed.", req.Verb)
			default:
				return nil, errorf(Invalid, "%s isn't a Word, Excel or PowerPoint document (.docx, .xlsx, .pptx, or their macro-enabled forms) or a PDF.", filepath.Base(p))
			}
		}
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			return nil, errorf(Invalid, "%s isn't a file.", f)
		}
		out = append(out, p)
	}
	return out, nil
}

// place is a path as typed, made absolute against the command's directory.
func (s *Service) place(cwd, p string, env tools.Env) (string, error) {
	if p == "" {
		return "", usage("a document's path is empty")
	}
	if !filepath.IsAbs(p) {
		if cwd == "" || !filepath.IsAbs(cwd) {
			cwd = env.Workspace
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p), nil
}

// Taint marks for documents, one per way a document comes in from outside.
var (
	TaintDownloaded = event.Taint{Reason: "a document that was downloaded or came by email", Source: "doc:downloaded", By: event.TaintPeer, Via: event.TaintViaDocument}
	TaintFetched    = event.Taint{Reason: "a document the session fetched itself", Source: "doc:fetched", By: event.TaintPeer, Via: event.TaintViaDocument}
)

// downloaded says whether the file at path carries one of the marks a browser or a
// mail client leaves on what it saved (see downloadmark).
func (s *Service) downloaded(path string) (bool, error) {
	xattr := s.Xattr
	if xattr == nil {
		xattr = hasXattr
	}
	for _, name := range downloadmark.Names {
		has, err := xattr(path, name)
		if err != nil || has {
			return has, err
		}
	}
	return false, nil
}

// DownloadedFile is the same question of a file already open. The checkpoint store
// asks it of each file it keeps, as its copies don't keep the marks, and asks it of
// the file it read, not of whatever the name leads to by then.
func DownloadedFile(f *os.File) (bool, error) { return downloadmark.File(f) }

// TurnChanges is a turn's diff, with what the checkpoint walks saw at its two ends
// that the store's copies don't keep. Before and After are the documents (Office
// files and PDFs), with when each last changed, and Known says both ends list every
// document: without it a document in the diff can't be vouched for. BeforeMarked and
// AfterMarked are the other files that carried a download mark, and MarkedKnown says
// both lists are whole.
type TurnChanges struct {
	Changes                   []event.FileChange
	Before, After             []DocEnd
	Known                     bool
	BeforeMarked, AfterMarked []string
	MarkedKnown               bool
}

// DocEnd is a document at one end of a turn: its project-relative path with
// forward slashes, when it was last changed, and whether it carried a download mark.
type DocEnd struct {
	Path       string
	Changed    time.Time
	Downloaded bool
}

// markTurnOrigins taints the session for a turn's diff as markOrigin would for
// reading each document in it, at each end it has: all of them are in the project,
// so a download's mark or a change after the session fetched something is what
// taints. A document the walks didn't vouch for taints as a download. A document is
// an Office file or a PDF, as omni doc reads them.
//
// Any other file taints as read would for it when it carried a download mark at an
// end the diff shows, or when the walks don't say. The diff shows each end from the
// store, so what the file is now doesn't matter: a download moved, replaced or
// deleted during the turn is shown as it was, and still taints.
func (s *Service) markTurnOrigins(ctx context.Context, env tools.Env, tc TurnChanges) error {
	index := func(ends []DocEnd) map[string]DocEnd {
		m := make(map[string]DocEnd, len(ends))
		for _, e := range ends {
			m[e.Path] = e
		}
		return m
	}
	before, after := index(tc.Before), index(tc.After)
	markedBefore, markedAfter := make(map[string]bool), make(map[string]bool)
	for _, p := range tc.BeforeMarked {
		markedBefore[p] = true
	}
	for _, p := range tc.AfterMarked {
		markedAfter[p] = true
	}
	downloaded, fetched, fileDownloaded := false, false, false
	for _, c := range tc.Changes {
		if _, office := FormatOf(c.Path); !office && !isPDF(c.Path) {
			fileDownloaded = fileDownloaded || !tc.MarkedKnown ||
				(c.Change != event.ChangeAdd && markedBefore[c.Path]) ||
				(c.Change != event.ChangeDelete && markedAfter[c.Path])
			continue
		}
		var ends []DocEnd
		for _, side := range []struct {
			has  bool
			ends map[string]DocEnd
		}{{c.Change != event.ChangeAdd, before}, {c.Change != event.ChangeDelete, after}} {
			if !side.has {
				continue
			}
			e, ok := side.ends[c.Path]
			if !tc.Known || !ok {
				downloaded = true
				continue
			}
			ends = append(ends, e)
		}
		for _, e := range ends {
			downloaded = downloaded || e.Downloaded
			if s.Fetched != nil && !fetched {
				f, err := s.Fetched(ctx, e.Changed)
				if err != nil {
					return err
				}
				fetched = f
			}
		}
	}
	if downloaded {
		if err := tools.MarkTaint(env, TaintDownloaded); err != nil {
			return err
		}
	}
	if fileDownloaded {
		if err := tools.MarkTaint(env, tools.TaintDownloaded("diff")); err != nil {
			return err
		}
	}
	if fetched {
		return tools.MarkTaint(env, TaintFetched)
	}
	return nil
}

// markOrigin taints the session for a document from outside, before
// anything of it is shown: a file outside the project, one a browser or a mail
// client saved, and one the session changed after it had fetched something. A
// file the person keeps in the project, and one the session made, are clean. A
// file counts as changed at the later of its modification and change times, so
// a download that kept the server's date still counts from when it came. It
// says whether the file is from outside.
//
// A file in the project with none of those marks is clean, whatever its history:
// one a command brought in with git clone, curl or unzip in an earlier session, or
// one an earlier session wrote after it had fetched something. That is a decision,
// not an oversight: a project's Office files are read as its source files are,
// which reading doesn't taint, and tainting every one would make each edit wait
// for a person. What a session fetches itself is caught by Fetched, and what its
// browser downloads by the download mark omni writes on it.
//
// An edit doesn't lose a download's mark. Saved over the document, the new file
// keeps the old one's attributes; saved to --out, it takes the marks of the
// document it was made from (installFrom).
func (s *Service) markOrigin(ctx context.Context, env tools.Env, path string) (bool, error) {
	fail := func(err error) (bool, error) {
		return false, errorf(Failed, "This session's taint couldn't be recorded, so nothing of %s is shown: %v", filepath.Base(path), err)
	}
	outside, err := tools.Outside(env, path)
	if err != nil {
		return fail(err)
	}
	from := outside
	if outside {
		if err := tools.MarkTaint(env, tools.TaintOutside("doc", path)); err != nil {
			return fail(err)
		}
	}
	has, err := s.downloaded(path)
	if err != nil {
		return fail(err)
	}
	if has {
		if err := tools.MarkTaint(env, TaintDownloaded); err != nil {
			return fail(err)
		}
		from = true
	}
	if s.Fetched != nil {
		info, err := os.Stat(path)
		if err != nil {
			return fail(err)
		}
		fetched, err := s.Fetched(ctx, changed(info))
		if err != nil {
			return fail(err)
		}
		if fetched {
			if err := tools.MarkTaint(env, TaintFetched); err != nil {
				return fail(err)
			}
			from = true
		}
	}
	return from, nil
}

func (s *Service) read(ctx context.Context, req docwire.CLIRequest, env tools.Env) (string, error) {
	files, err := s.files(req, env, 1)
	if err != nil {
		return "", err
	}
	if req.Offset < 0 {
		return "", usage("--offset is 0 or more")
	}
	if len(req.Pages) > 0 && !isPDF(files[0]) {
		return "", usage("--pages is for a PDF: an Office document's view goes on with --offset")
	}
	outside, err := s.markOrigin(ctx, env, files[0])
	if err != nil {
		return "", err
	}
	drawn, hash := s.drawnFor(files[0], outside)
	res, err := s.Client.Do(ctx, Request{Op: OpView, Input: files[0], Offset: req.Offset, Pages: req.Pages, Drawn: drawn})
	if err != nil {
		return "", err
	}
	defer res.RemoveOutput()
	if err := s.afterView(env, files[0], outside, res.View, hash); err != nil {
		return "", err
	}
	if req.JSON {
		return jsonText(req.Verb, res.View)
	}
	return res.View.Text, nil
}

// jsonText is a verb's answer in --json's envelope: see docwire.JSONVersion.
func jsonText(verb string, v any) (string, error) {
	result, err := json.Marshal(v)
	if err != nil {
		return "", errorf(Failed, "the answer couldn't be written as JSON")
	}
	b, err := json.MarshalIndent(docwire.JSONAnswer{Version: docwire.JSONVersion, Verb: verb, Result: result}, "", "  ")
	if err != nil {
		return "", errorf(Failed, "the answer couldn't be written as JSON")
	}
	return string(b) + "\n", nil
}

// What --json prints as each verb's result. These fields are the command's
// contract: within a version one is only ever added, and json_fields_internal_test.go fails
// when one is gone or renamed. read prints a View, and diff of two documents a
// SemanticDiff.
type (
	// editAnswer is `omni doc edit --json`.
	editAnswer struct {
		Saved   string        `json:"saved"`
		Hash    string        `json:"hash"`
		Applied []appliedEdit `json:"applied"`
		// Added is the places the edits made, by anchor (Result.Added).
		Added []AddedPlace `json:"added,omitempty"`
	}
	// appliedEdit is one edit as it was made, named as the command names it.
	appliedEdit struct {
		Op      string `json:"op"`
		Changes int    `json:"changes"`
	}
	// renderAnswer is `omni doc render --json`.
	renderAnswer struct {
		Hash      string `json:"hash"`
		PageCount int    `json:"pageCount"`
		Dir       string `json:"dir"`
		Pages     []Page `json:"pages"`
	}
	// turnDiffAnswer is `omni doc diff --turn --json`.
	turnDiffAnswer struct {
		Changes []event.FileChange `json:"changes"`
	}
	// checkAnswer is `omni doc check --json` on an Office document.
	checkAnswer struct {
		Hash     string      `json:"hash"`
		Check    *Inspection `json:"check"`
		Macros   []Macro     `json:"macros"`
		External []External  `json:"external"`
	}
	// pdfCheckAnswer is `omni doc check --json` on a PDF.
	pdfCheckAnswer struct {
		Hash   string       `json:"hash"`
		Checks []DrawnCheck `json:"checks"`
		View   *View        `json:"view"`
	}
)

// editNames are the worker's edits by the names `omni doc edit` takes them under.
var editNames = map[EditOp]string{
	ReplaceText: "replace", InsertParagraph: "insert", DeleteParagraph: "delete", AddComment: "comment", SetCells: "set",
	SetNumberFormat: "format", AddSheet: "add-sheet", Recalculate: "recalculate", AddSlide: "add-slide", DeleteSlide: "delete-slide", MoveSlide: "move-slide",
	SetText: "set-text", SetChart: "chart", AddChart: "add-chart",
	InsertRows: "insert-rows", DeleteRows: "delete-rows", InsertColumns: "insert-columns", DeleteColumns: "delete-columns",
}

// editName is an edit the worker made, as the command names it.
func editName(op EditOp) string {
	if name, ok := editNames[op]; ok {
		return name
	}
	return string(op)
}

// editKeys are the edits `omni doc edit` takes and the keys each one takes, besides
// "op". These names are the command's contract, frozen with it; the worker's own
// names (EditOp) are omni's to change. A key an edit doesn't use is refused rather
// than passed over, so a misspelt or misplaced one can't look as if it did something.
var editKeys = map[string][]string{
	"replace":        {"at", "find", "with", "tracked", "author"},
	"insert":         {"after", "text", "style", "like", "tracked", "author"},
	"delete":         {"at"},
	"comment":        {"at", "find", "text", "author"},
	"set":            {"at", "value", "values", "formula", "formulas"},
	"format":         {"at", "number"},
	"add-sheet":      {"name", "after"},
	"recalculate":    {},
	"add-slide":      {"after", "layout"},
	"delete-slide":   {"at"},
	"move-slide":     {"at", "after"},
	"set-text":       {"at", "text"},
	"chart":          {"at", "categories", "series"},
	"add-chart":      {"at", "type", "title"},
	"insert-rows":    {"at"},
	"delete-rows":    {"at"},
	"insert-columns": {"at"},
	"delete-columns": {"at"},
}

// EditKeys is the edits `omni doc edit` takes and the keys of each, for what
// documents them to be checked against.
func EditKeys() map[string][]string {
	out := map[string][]string{}
	for op, keys := range editKeys {
		out[op] = slices.Clone(keys)
	}
	return out
}

// KindEdits is the edits each kind of file takes, by the name omni doc help
// gives the kind: word, deck and workbook.
func KindEdits() map[string][]string {
	out := map[string][]string{}
	for f, ops := range formatEdits {
		out[formatHelp[f]] = slices.Clone(ops)
	}
	return out
}

// cliEdit is an edit as `omni doc edit` takes it, in the words the help uses.
type cliEdit struct {
	Op       string          `json:"op"`
	At       string          `json:"at"`
	After    string          `json:"after"`
	Find     string          `json:"find"`
	With     *string         `json:"with"`
	Text     *string         `json:"text"`
	Style    string          `json:"style"`
	Like     string          `json:"like"`
	Tracked  bool            `json:"tracked"`
	Author   string          `json:"author"`
	Layout   string          `json:"layout"`
	Type     string          `json:"type"`
	Title    *string         `json:"title"`
	Value    json.RawMessage `json:"value"`
	Values   [][]any         `json:"values"`
	Formula  string          `json:"formula"`
	Formulas [][]string      `json:"formulas"`
	Number   *string         `json:"number"`
	Name     *string         `json:"name"`
	// Categories and Series are a chart's new data.
	Categories []string      `json:"categories"`
	Series     []ChartSeries `json:"series"`
}

// formatEdits are the edits each kind of document takes, in the order its
// help lists them.
var formatEdits = map[Format][]string{
	Word:       {"replace", "insert", "delete", "comment"},
	Excel:      {"set", "format", "add-sheet", "insert-rows", "delete-rows", "insert-columns", "delete-columns", "add-chart", "recalculate"},
	PowerPoint: {"set-text", "replace", "add-slide", "delete-slide", "move-slide", "chart"},
}

var formatNames = map[Format]string{Word: "a Word document", Excel: "a workbook", PowerPoint: "a deck"}

var formatHelp = map[Format]string{Word: "word", Excel: "workbook", PowerPoint: "deck"}

// editsOf lists a kind of document's edits, so a refused edit is followed by
// the ones that would do instead of a pointer to read the help.
func editsOf(f Format) string {
	return fmt.Sprintf("%s takes %s: omni doc help %s shows each one's keys.", upperFirst(formatNames[f]), strings.Join(formatEdits[f], ", "), formatHelp[f])
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// opSynonym is the edit a model meant by an op omni doc spells another way.
func opSynonym(f Format, op string) string {
	op = strings.NewReplacer("_", "-", " ", "-").Replace(strings.ToLower(op))
	if _, ok := editKeys[op]; ok && slices.Contains(formatEdits[f], op) {
		return op
	}
	common := map[string]string{"remove": "delete", "append": "insert", "add": "insert", "add-paragraph": "insert", "insert-paragraph": "insert",
		"append-paragraph": "insert", "delete-paragraph": "delete", "remove-paragraph": "delete", "add-comment": "comment",
		"update": "set", "write": "set", "set-cell": "set", "set-value": "set", "set-values": "set", "set-formula": "set", "number-format": "format",
		"add-row": "insert-rows", "insert-row": "insert-rows", "append-row": "insert-rows", "add-rows": "insert-rows",
		"add-column": "insert-columns", "insert-column": "insert-columns", "add-columns": "insert-columns",
		"delete-row": "delete-rows", "remove-row": "delete-rows", "delete-column": "delete-columns", "remove-column": "delete-columns",
		"new-sheet": "add-sheet", "insert-sheet": "add-sheet", "create-chart": "add-chart", "insert-chart": "add-chart", "new-chart": "add-chart",
		"insert-slide": "add-slide", "new-slide": "add-slide", "remove-slide": "delete-slide", "text": "set-text", "settext": "set-text"}
	want := common[op]
	if f == PowerPoint && (want == "set" || want == "insert") {
		want = "set-text"
	}
	if f == Excel && want == "insert" {
		want = "set"
	}
	if f == Excel && op == "chart" {
		want = "add-chart"
	}
	if want == "" || !slices.Contains(formatEdits[f], want) {
		return ""
	}
	return want
}

// The engine's bounds on a paragraph's text, in UTF-16 units, on the paragraphs of
// one insert, and on an author's name.
const (
	maxLineText    = 16000
	maxInsertLines = 100
	maxAuthor      = 200
)

// lineProblem says what in an edit's words no Word document could take, whatever it
// holds, and what to write instead; and a replace that changes nothing, in a Word
// document or a deck. It quotes nothing.
func lineProblem(format Format, c *cliEdit) error {
	if c.Op == "replace" && c.With != nil && c.Find != "" && (format == Word || format == PowerPoint) {
		if *c.With == c.Find {
			return errors.New(`"with" is the same text as "find", so there is nothing to change`)
		}
		if strings.ContainsAny(*c.With, "\r\n") {
			if format == PowerPoint {
				return errors.New(`a replace stays in one paragraph, so "with" can't hold a line break. Give the shape's whole text with set-text, a line a paragraph`)
			}
			return errors.New(`a replace stays in one paragraph, so "with" can't hold a line break. Add paragraphs with insert, one for each line of its "text"`)
		}
	}
	if format != Word {
		return nil
	}
	name, text := "text", c.Text
	switch c.Op {
	case "replace":
		name, text = "with", c.With
	case "insert", "comment":
	default:
		return nil
	}
	if text == nil {
		return nil
	}
	if strings.ContainsFunc(*text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' && r < 0x7f || r == '\uFFFC' || r == '\uFFFE' || r == '\uFFFF'
	}) {
		return fmt.Errorf("%q holds a control character, which a Word document can't keep. Leave it out", name)
	}
	lines := strings.Split(strings.ReplaceAll(*text, "\r\n", "\n"), "\n")
	if strings.Contains(strings.Join(lines, ""), "\r") {
		return fmt.Errorf(`%q holds a carriage return (\r). Write a line break as \n`, name)
	}
	switch c.Op {
	case "comment":
		if strings.Contains(*text, "\t") {
			return errors.New("a comment's text can't hold a tab. Use a space")
		}
	case "insert":
		if len(lines) > maxInsertLines {
			return fmt.Errorf("an insert adds at most %d paragraphs, and this has %d. Split it into several inserts after the same paragraph, in order", maxInsertLines, len(lines))
		}
	}
	for _, l := range lines {
		if len(utf16.Encode([]rune(l))) > maxLineText {
			return fmt.Errorf("a line of %q is over %d characters, the most omni writes in one paragraph. Split it", name, maxLineText)
		}
	}
	if len(utf16.Encode([]rune(c.Author))) > maxAuthor {
		return fmt.Errorf(`"author" is over %d characters`, maxAuthor)
	}
	return nil
}

// toEdits turns what the command gave into the worker's edits.
func toEdits(format Format, raw []json.RawMessage) ([]Edit, bool, error) {
	if len(raw) == 0 {
		return nil, false, usage("omni doc edit needs at least one edit: --edit '<json>' or --edits <file>")
	}
	var out []Edit
	recalc := false
	for i, r := range raw {
		bad := func(format string, args ...any) error {
			return usage("edit %d: "+format, append([]any{i + 1}, args...)...)
		}
		// The keys are checked against the edit's own first, so a key it doesn't take
		// is named as that, whether or not another edit takes it.
		// The keys are matched as they are spelt. The decoder below would take "Op"
		// or "FIND" for "op" or "find", so nothing gets to it that isn't in the table.
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(r, &keys); err != nil || keys == nil {
			return nil, false, usage(`edit %d isn't a JSON object such as {"op":"replace",...}`, i+1)
		}
		var op string
		if raw, ok := keys["op"]; !ok || json.Unmarshal(raw, &op) != nil || op == "" {
			return nil, false, bad(`an edit says what it does with "op", in lower case, such as {"op":"%s",...}. %s`, formatEdits[format][0], editsOf(format))
		}
		takes, ok := editKeys[op]
		if !ok {
			if want := opSynonym(format, op); want != "" {
				return nil, false, bad("there is no %s edit: use %s. %s", quote(op, 40), want, editsOf(format))
			}
			return nil, false, bad("there is no %s edit. %s", quote(op, 40), editsOf(format))
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			if k != "op" && !slices.Contains(takes, k) {
				return nil, false, bad("%s doesn't take %q", op, k)
			}
		}
		if !slices.Contains(formatEdits[format], op) {
			if op == "chart" && format == Excel {
				return nil, false, bad(`chart changes the data of a chart already on a slide. To draw a workbook's cells as a new chart, use add-chart: {"op":"add-chart","at":"Sheet1!A1:C7","type":"column","title":"..."}`)
			}
			// The edit's own refusal says what it is for, and the kind's edits
			// follow it, so the one that would do is in the same answer.
			bad = func(f string, args ...any) error {
				return usage("edit %d: %s isn't an edit for %s: %s. %s", i+1, op, formatNames[format],
					strings.TrimSuffix(fmt.Sprintf(f, args...), "."), editsOf(format))
			}
		}
		var c cliEdit
		dec := json.NewDecoder(strings.NewReader(string(r)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return nil, false, usage("edit %d isn't an edit omni doc knows: %v", i+1, err)
		}
		e := Edit{Op: "", At: c.At, Find: c.Find, Tracked: c.Tracked, Author: c.Author, Style: c.Style, Like: c.Like, Layout: c.Layout}
		// The engine marks a paragraph it inserts as a tracked change with these
		// two private-use characters, so no edit's text holds them.
		for _, t := range []*string{c.With, c.Text, &c.Find} {
			if t != nil && strings.ContainsAny(*t, "\uE000\uE001") {
				return nil, false, bad("edit %d's text holds U+E000 or U+E001, which omni doc keeps for itself", i+1)
			}
		}
		// What no document could take is refused here, before a person is asked
		// about it, with what to write instead: the engine's own answer is a code.
		if err := lineProblem(format, &c); err != nil {
			return nil, false, bad("%v", err)
		}
		switch c.Op {
		case "replace":
			if c.At == "" || c.Find == "" || c.With == nil {
				return nil, false, bad(`replace takes "at", "find" and "with"`)
			}
			if format == Excel {
				return nil, false, bad(`a workbook's cells are written with set, not replace`)
			}
			e.Op, e.Replace = ReplaceText, *c.With
			if c.Tracked && format != Word {
				return nil, false, bad("only a Word document keeps tracked changes")
			}
		case "insert":
			if format != Word || c.After == "" || c.Text == nil {
				return nil, false, bad(`insert adds a paragraph to a Word document, and takes "after" and "text"`)
			}
			e.Op, e.At, e.Text = InsertParagraph, c.After, *c.Text
			if c.Author != "" && !c.Tracked {
				return nil, false, bad(`insert takes "author" only with "tracked":true`)
			}
			if c.Like != "" && c.Style != "" {
				return nil, false, bad(`insert takes "style" or "like", not both: "like" gives it a paragraph's style and look`)
			}
		case "delete":
			if format != Word || c.At == "" {
				return nil, false, bad(`delete removes a paragraph of a Word document, and takes "at": a paragraph such as p12`)
			}
			// Deleting p6 doesn't make p7 the new p6: a model that names p6
			// again for the next line would otherwise make a call for each.
			if slices.ContainsFunc(out, func(o Edit) bool { return o.Op == DeleteParagraph && o.At == c.At }) {
				return nil, false, bad("%s is deleted twice. A call's anchors are the view's places before any of its edits, so after deleting p6 the next paragraph is still p7: to delete p6 to p9, give delete at p6, p7, p8 and p9 in one call", quote(c.At, 20))
			}
			e.Op = DeleteParagraph
		case "comment":
			if format != Word || c.At == "" || c.Find == "" || c.Text == nil {
				return nil, false, bad(`comment is for a Word document, and takes "at", "find" and "text"`)
			}
			e.Op, e.Text = AddComment, *c.Text
		case "set":
			if moved(out) {
				return nil, false, bad("%s", afterLines)
			}
			if format != Excel || c.At == "" {
				return nil, false, bad(`set writes a workbook's cells, and takes "at"`)
			}
			sheet, rng, err := splitCells(c.At)
			if err != nil {
				return nil, false, bad("%v", err)
			}
			e.Op, e.Sheet, e.Range, e.At = SetCells, sheet, rng, ""
			given := 0
			if c.Value != nil {
				var v any
				if err := json.Unmarshal(c.Value, &v); err != nil {
					return nil, false, bad("value isn't JSON")
				}
				e.Values = [][]any{{v}}
				given++
			}
			if c.Values != nil {
				e.Values = c.Values
				given++
			}
			if c.Formula != "" {
				e.Formulas = [][]string{{c.Formula}}
				given++
			}
			if c.Formulas != nil {
				e.Formulas = c.Formulas
				given++
			}
			if given != 1 {
				return nil, false, bad(`set takes one of "value", "values", "formula" or "formulas"`)
			}
			rows, cols := rangeSize(rng)
			got := len(e.Values)
			width := 0
			if e.Formulas != nil {
				got = len(e.Formulas)
				for _, r := range e.Formulas {
					width = max(width, len(r))
					for _, f := range r {
						if !strings.HasPrefix(f, "=") {
							return nil, false, bad("a formula starts with =, and %s doesn't", quote(f, 40))
						}
					}
				}
			} else {
				for _, r := range e.Values {
					width = max(width, len(r))
				}
			}
			if got != rows || width != cols {
				return nil, false, bad("%s is %d by %d cells, and the edit gives %d by %d", c.At, rows, cols, got, width)
			}
			// The engine takes neither of these, and says so only once it has the
			// document: the edit then has no preview, and the person would be asked
			// about a command that can only fail.
			for i := range rows {
				n := 0
				if e.Formulas != nil {
					n = len(e.Formulas[i])
				} else {
					n = len(e.Values[i])
				}
				if n != cols {
					return nil, false, bad("row %d of the %d given for %s has %d cells, and each row needs %d: give null for a cell to leave empty, or leave a blank row out of the range", i+1, rows, c.At, n, cols)
				}
			}
			if rows*cols > maxSetCells {
				return nil, false, bad("%s is %d cells, and set takes at most %d at a time: set it in blocks of whole rows", c.At, rows*cols, maxSetCells)
			}
		case "format":
			if moved(out) {
				return nil, false, bad("%s", afterLines)
			}
			if format != Excel || c.At == "" || c.Number == nil {
				return nil, false, bad(`format sets a workbook's number format, and takes "at" and "number": a pattern such as "#,##0.00", "0%%" or "yyyy-mm-dd"`)
			}
			sheet, rng, err := splitCells(c.At)
			if err != nil {
				return nil, false, bad("%v", err)
			}
			if err := numberPattern(*c.Number); err != nil {
				return nil, false, bad("%v", err)
			}
			if rows, cols := rangeSize(rng); rows*cols > maxFormatCells {
				return nil, false, bad("%s is %d cells, and format takes at most %d at a time", c.At, rows*cols, maxFormatCells)
			}
			e.Op, e.Sheet, e.Range, e.At, e.NumberFormat = SetNumberFormat, sheet, rng, "", *c.Number
		case "add-sheet":
			if format != Excel || c.Name == nil {
				return nil, false, bad(`add-sheet adds a sheet to a workbook, and takes "name", and "after": a sheet, or "start"; with no "after" it goes last`)
			}
			if err := sheetName(*c.Name); err != nil {
				return nil, false, bad("%v", err)
			}
			e.Op, e.At, e.Sheet, e.First = AddSheet, "", *c.Name, c.After == "start"
			if c.After != "start" {
				e.After = c.After
			}
		case "add-slide":
			if format != PowerPoint || c.After == "" {
				return nil, false, bad(`add-slide is for a deck, and takes "after": a slide such as s3, or "start"`)
			}
			n, err := slideNumber(c.After, true)
			if err != nil {
				return nil, false, bad("%v", err)
			}
			e.Op, e.At, e.To = AddSlide, "", n
		case "delete-slide", "move-slide":
			if format != PowerPoint || c.At == "" {
				return nil, false, bad(`%s is for a deck, and takes "at": a slide such as s3`, c.Op)
			}
			n, err := slideNumber(c.At, false)
			if err != nil {
				return nil, false, bad("%v", err)
			}
			e.Op, e.At, e.Slide = DeleteSlide, "", n
			if c.Op == "move-slide" {
				if c.After == "" {
					return nil, false, bad(`move-slide takes "after": a slide such as s5, or "start"`)
				}
				to, err := slideNumber(c.After, true)
				if err != nil {
					return nil, false, bad("%v", err)
				}
				e.Op, e.To = MoveSlide, to
			}
		case "set-text":
			if format != PowerPoint || c.At == "" || c.Text == nil {
				return nil, false, bad(`set-text replaces the text of a shape on a slide, and takes "at": a shape such as s3.sp5, and "text", a line a paragraph`)
			}
			if !shapeAnchor.MatchString(c.At) {
				return nil, false, bad("set-text names a shape such as s3.sp5, and %s isn't one", quote(c.At, 40))
			}
			if strings.ContainsFunc(*c.Text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
				return nil, false, bad("set-text's text can't hold control characters other than a line break between paragraphs and a tab")
			}
			e.Op, e.Text = SetText, *c.Text
		case "add-chart":
			if moved(out) {
				return nil, false, bad("%s", afterLines)
			}
			if format != Excel || c.At == "" {
				return nil, false, bad(`add-chart draws a workbook's cells as a chart, and takes "at": cells such as Sheet1!A1:C7, the first column the labels and the first row the series' names; "type": column, bar, line or pie; and "title"`)
			}
			sheet, rng, err := splitCells(c.At)
			if err != nil {
				return nil, false, bad("%v", err)
			}
			if rows, cols := rangeSize(rng); rows < 2 || cols < 2 || rows > 1001 || cols > 51 {
				return nil, false, bad("add-chart takes at least 2 rows and 2 columns: a row of names over the values, and a column of labels beside them; at most 1001 rows and 51 columns")
			}
			switch c.Type {
			case "", "column", "bar", "line", "pie":
			default:
				return nil, false, bad("there is no %s chart: the types are column, bar, line and pie", quote(c.Type, 40))
			}
			if c.Title != nil && (!utf8.ValidString(*c.Title) || strings.ContainsFunc(*c.Title, unicode.IsControl) || utf8.RuneCountInString(*c.Title) > 255) {
				return nil, false, bad("a chart's title is at most 255 characters, with no control characters")
			}
			e.Op, e.Sheet, e.Range, e.At, e.Chart = AddChart, sheet, rng, "", c.Type
			if c.Title != nil {
				e.Text = *c.Title
			}
		case "chart":
			if format != PowerPoint || c.At == "" || c.Categories == nil || c.Series == nil {
				return nil, false, bad(`chart gives a chart on a slide new data, and takes "at": the chart such as s3.sp5, "categories": its labels, and "series": [{"name":"...","values":[...]}], one for each of its series in order`)
			}
			if !shapeAnchor.MatchString(c.At) {
				return nil, false, bad("chart names a chart such as s3.sp5, and %s isn't one", quote(c.At, 40))
			}
			if err := chartData(c.Categories, c.Series); err != nil {
				return nil, false, bad("%v", err)
			}
			e.Op, e.Categories, e.Series = SetChart, c.Categories, c.Series
		case "insert-rows", "delete-rows", "insert-columns", "delete-columns":
			if format != Excel || c.At == "" {
				return nil, false, bad(`%s is for a workbook, and takes "at": rows such as Sheet1!5 or Sheet1!5:7, or columns such as Sheet1!C or Sheet1!C:E`, c.Op)
			}
			line, err := lineEdit(c.Op, c.At, out)
			if err != nil {
				return nil, false, bad("%v", err)
			}
			e = line
		case "recalculate":
			if format != Excel || len(raw) != 1 {
				return nil, false, bad("recalculate is for a workbook, on its own")
			}
			e.Op, recalc = Recalculate, true
		default:
			return nil, false, bad("there is no %s edit. %s", quote(c.Op, 40), editsOf(format))
		}
		if !slices.Contains(formatEdits[format], op) {
			return nil, false, usage("edit %d: %s isn't an edit for %s. %s", i+1, op, formatNames[format], editsOf(format))
		}
		out = append(out, e)
	}
	return out, recalc, nil
}

// maxChartPoints is the most categories a chart edit gives.
const maxChartPoints = 1000

// chartData checks a chart edit's data: at least one category and one series,
// a value for each category in every series, and labels and names that fit a
// cell.
func chartData(cats []string, series []ChartSeries) error {
	switch {
	case len(cats) == 0:
		return errors.New(`"categories" are the chart's labels, at least one`)
	case len(cats) > maxChartPoints:
		return fmt.Errorf("a chart edit takes at most %d categories", maxChartPoints)
	case len(series) == 0:
		return errors.New(`"series" are the chart's series, each {"name":"...","values":[...]}`)
	}
	for _, c := range cats {
		if !utf8.ValidString(c) || strings.ContainsFunc(c, unicode.IsControl) || utf8.RuneCountInString(c) > 255 {
			return fmt.Errorf("%s isn't a label a chart can take: at most 255 characters and no control characters", quote(c, 40))
		}
	}
	for i, s := range series {
		if len(s.Values) != len(cats) {
			return fmt.Errorf("series %d has %d values for %d categories", i+1, len(s.Values), len(cats))
		}
		if !utf8.ValidString(s.Name) || strings.ContainsFunc(s.Name, unicode.IsControl) || utf8.RuneCountInString(s.Name) > 255 {
			return fmt.Errorf("series %d's name isn't one a chart can take: at most 255 characters and no control characters", i+1)
		}
	}
	return nil
}

// sheetName checks a new sheet's name as Excel does: 1 to 31 characters, none of
// : \ / ? * [ ] or a control character, not starting or ending with an apostrophe,
// and not History, which Excel keeps for itself. Whether a sheet already has it is
// for the engine, which sees the workbook.
func sheetName(n string) error {
	switch {
	case n == "":
		return errors.New(`"name" is the new sheet's name`)
	case !utf8.ValidString(n) || strings.ContainsFunc(n, unicode.IsControl):
		return errors.New("a sheet's name can't hold control characters")
	case utf8.RuneCountInString(n) > 31:
		return fmt.Errorf("%s is longer than a sheet's name can be: 31 characters", quote(n, 40))
	case strings.ContainsAny(n, `:\/?*[]`):
		return fmt.Errorf(`%s has a character a sheet's name can't: : \ / ? * [ or ]`, quote(n, 40))
	case strings.HasPrefix(n, "'") || strings.HasSuffix(n, "'"):
		return fmt.Errorf("%s starts or ends with an apostrophe, which a sheet's name can't", quote(n, 40))
	case strings.EqualFold(n, "History"):
		return errors.New("Excel keeps the sheet name History for itself")
	}
	return nil
}

// maxFormatCells is the most cells one format edit takes: the engine's own limit.
const maxFormatCells = 100000

// maxSetCells is the most cells one set edit takes: the engine's own limit.
const maxSetCells = 1024

// numberPattern checks a number format's pattern as far as a workbook would be
// damaged by it: Excel takes at most 255 characters, and a quoted literal or a
// [colour], [condition] or [$-locale] part left open makes it repair the file.
// Whether the pattern formats as the model meant is for it to read back.
func numberPattern(p string) error {
	switch {
	case p == "":
		return errors.New(`"number" is a pattern such as "#,##0.00" or "yyyy-mm-dd", or "General"`)
	case !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl):
		return errors.New("a number format can't hold control characters")
	case utf8.RuneCountInString(p) > 255:
		return errors.New("a number format is at most 255 characters")
	}
	quoted, bracket, escaped := false, false, false
	for _, ch := range p {
		switch {
		case escaped:
			escaped = false
		case quoted:
			quoted = ch != '"'
		case ch == '\\':
			escaped = true
		case ch == '"':
			quoted = true
		case ch == '[' && bracket, ch == ']' && !bracket:
			return fmt.Errorf("%s has a [ or ] out of place", quote(p, 60))
		case ch == '[' || ch == ']':
			bracket = ch == '['
		}
	}
	if quoted || bracket || escaped {
		return fmt.Errorf("%s leaves a quote, a [ or a \\ open", quote(p, 60))
	}
	return nil
}

// slideNumber is a slide's number from its anchor, or 0 for "start".
func slideNumber(at string, start bool) (int, error) {
	if start && at == "start" {
		return 0, nil
	}
	m := slideAnchor.FindStringSubmatch(at)
	if m == nil {
		return 0, fmt.Errorf("%s isn't a slide: name one as s3", quote(at, 40))
	}
	var n int
	fmt.Sscan(m[1], &n)
	return n, nil
}

// edit applies a request's edits to a document. The result is saved over the
// file only if it still has the hash the edits name, or to --out only if that is
// still as it was when the edit was asked for: no file, or with --replace the file
// that was there. Both are checked again at the moment the result goes in its place.
func (s *Service) edit(ctx context.Context, req docwire.CLIRequest, env tools.Env) (string, error) {
	j, err := s.applyEdit(ctx, req, env)
	if err != nil {
		return "", err
	}
	defer j.res.RemoveOutput()
	want := j.hash
	if j.target != j.file {
		want = j.outWant
	}
	if err := installFrom(j.res.Saved, j.target, want, "", j.source(), j.check); err != nil {
		return "", err
	}
	return j.reply()
}

// source is the document an edit saved to --out was made from, whose origin marks
// the saved file takes. An edit saved over its own document has none to take.
func (j *editJob) source() string {
	if j.target == j.file {
		return ""
	}
	return j.file
}

// editJob is an edit the worker has made, its result still in the worker's own
// output, outside the session's files, until it is installed or removed.
type editJob struct {
	file, target string
	hash         string
	// outWant is what --out must still be when the result goes in: absent, or with
	// --replace the hash of the file that was there when the edit was asked for.
	outWant      string
	edits        []Edit
	recalc, json bool
	res          *Result
	// check is the session's write check, asked again as the result goes in.
	check func(string) error
	// pdf is a PDF's form filled in: fill is what was put in its fields.
	pdf  bool
	fill []FormFill
}

// applyEdit checks an edit request and has the worker make it. Nothing in the
// session's files changes: the result is the caller's to install or remove.
func (s *Service) applyEdit(ctx context.Context, req docwire.CLIRequest, env tools.Env) (*editJob, error) {
	files, err := s.files(req, env, 1)
	if err != nil {
		return nil, err
	}
	file := files[0]
	if req.Hash == "" {
		return nil, usage("omni doc edit needs --hash: the hash of the view the edits were made from. Read the document first")
	}
	if isPDF(file) {
		return s.applyFill(ctx, req, env, file)
	}
	format, _ := FormatOf(file)
	edits, recalc, err := toEdits(format, req.Edits)
	if err != nil {
		return nil, err
	}
	target, outWant, err := s.editTarget(req, env, file, func(t string) bool {
		f, ok := FormatOf(t)
		return ok && f == format
	}, string(format))
	if err != nil {
		return nil, err
	}
	res, err := s.Client.Do(ctx, Request{Op: OpEdit, Input: file, Hash: req.Hash, Edits: edits})
	if err != nil {
		return nil, err
	}
	if res.Saved == "" {
		res.RemoveOutput()
		return nil, errorf(Failed, "The document engine saved nothing, so nothing was changed.")
	}
	return &editJob{file: file, target: target, hash: req.Hash, edits: edits, recalc: recalc, json: req.JSON, res: res, outWant: outWant, check: env.Sandbox.CheckWrite}, nil
}

// editTarget is where an edit of file is saved, and what must still be there as
// it goes in: the file itself, which must still have the edit's hash, or --out,
// which must still be absent (or, with --replace, as it was). kind names what
// --out must be and same says whether it is.
func (s *Service) editTarget(req docwire.CLIRequest, env tools.Env, file string, same func(string) bool, kind string) (target, outWant string, err error) {
	target = file
	if req.Replace && req.Out == "" {
		return "", "", usage("--replace goes with --out: an edit is saved over its own document only if it still has --hash")
	}
	if req.Out != "" {
		if target, err = s.place(req.Cwd, req.Out, env); err != nil {
			return "", "", err
		}
		if !same(target) {
			return "", "", usage("--out must be a %s file, as %s is", kind, filepath.Base(file))
		}
	}
	if target != file {
		_, err := os.Lstat(target)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			outWant = absent
		case err != nil:
			return "", "", errorf(Failed, "%s couldn't be read, so nothing was changed.", req.Out)
		case !req.Replace:
			return "", "", usage("%s is already there. Name a new file with --out, or add --replace to save over it", req.Out)
		default:
			if outWant, err = hashFile(target); err != nil {
				return "", "", errorf(Failed, "%s couldn't be read, so nothing was changed.", req.Out)
			}
		}
	}
	if err := env.Sandbox.CheckWrite(target); err != nil {
		name := req.Out
		if name == "" {
			name = filepath.Base(file)
		}
		return "", "", errorf(Invalid, "%s isn't somewhere this session can write.", name)
	}
	return target, outWant, nil
}

// reply is what an installed edit says.
func (j *editJob) reply() (string, error) {
	if j.pdf {
		return j.fillReply()
	}
	res, edits, target := j.res, j.edits, j.target
	if j.json {
		a := editAnswer{Saved: target, Hash: res.SavedHash, Applied: []appliedEdit{}, Added: res.Added}
		for _, e := range res.Applied {
			a.Applied = append(a.Applied, appliedEdit{Op: editName(e.Op), Changes: e.Changes})
		}
		return jsonText("edit", a)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Saved %s, which now has the hash %s. Edit it again with that hash: there is no need to read it again, unless an edit added or removed paragraphs, rows or slides and the next names places after them.\n", filepath.Base(target), res.SavedHash)
	if j.recalc {
		b.WriteString("Every formula was calculated again.\n")
	}
	for i, a := range res.Applied {
		place := edits[i].At
		if place == "" {
			switch {
			case edits[i].Op == AddSheet:
				place = sheetRef(edits[i].Sheet)
			case edits[i].Sheet != "":
				place = sheetRef(edits[i].Sheet) + "!" + edits[i].Range
			case edits[i].Slide > 0:
				place = fmt.Sprintf("s%d", edits[i].Slide)
			}
		}
		if place != "" {
			place = " at " + place
		}
		fmt.Fprintf(&b, "  %s%s: %d %s\n", editName(a.Op), place, a.Changes, map[bool]string{true: "change", false: "changes"}[a.Changes == 1])
	}
	// The new places by their anchors, so the next edit can name them without
	// reading the document again.
	if len(res.Added) > 0 {
		names := make([]string, len(res.Added))
		for i, a := range res.Added {
			names[i] = a.At
			if a.Name != "" {
				names[i] += " " + quote(a.Name, 40)
			}
			if a.Text != "" {
				names[i] += " " + quote(a.Text, 60)
			}
		}
		fmt.Fprintf(&b, "New: %s.\n", strings.Join(names, ", "))
	}
	return b.String(), nil
}

// absent is the hash install wants of a target that must not exist yet.
const absent = "absent"

func hashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return HashOf(data), nil
}

func (s *Service) render(ctx context.Context, req docwire.CLIRequest, env tools.Env) (string, error) {
	files, err := s.files(req, env, 1)
	if err != nil {
		return "", err
	}
	file := files[0]
	// The engine draws pages and slides, not sheets. Said before the engine is
	// asked, so a model looking for a picture is sent to the view, not away.
	if f, _ := FormatOf(file); f == Excel {
		return "", errorf(Invalid, "A workbook can't be drawn. omni doc read shows its cells, their values and what each formula gives, and that is how to check it.")
	}
	dir := req.Out
	if dir != "" {
		if dir, err = s.place(req.Cwd, dir, env); err != nil {
			return "", err
		}
	} else if s.Renders == "" {
		return "", usage("omni doc render needs --out <dir> here")
	}
	outside, err := s.markOrigin(ctx, env, file)
	if err != nil {
		return "", err
	}
	// A PDF's pages are drawn with the marks of what the drawn check found.
	drawn, _ := s.drawnFor(file, outside)
	res, err := s.Client.Do(ctx, Request{Op: OpRender, Input: file, Pages: req.Pages, MaxPages: maxPages, Drawn: drawn})
	if err != nil {
		return "", err
	}
	defer res.RemoveOutput()
	if drawnMarked(res.Pages) {
		if err := tools.MarkTaint(env, TaintDrawnText); err != nil {
			return "", errorf(Failed, "This session's taint couldn't be recorded, so nothing of %s is shown: %v", filepath.Base(file), err)
		}
	}
	if dir == "" {
		dir = filepath.Join(s.Renders, strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))+"-"+strings.TrimPrefix(res.Hash, "sha256:")[:12])
	}
	if err := env.Sandbox.CheckWrite(filepath.Join(dir, "page.png")); err != nil {
		return "", errorf(Invalid, "%s isn't somewhere this session can write.", dir)
	}
	// Made by the daemon, outside the sandbox, so each new folder is checked where it
	// really goes and made there, never through a link a command left on the way.
	if err := makeFolder(dir, env.Sandbox.CheckWrite); errors.Is(err, errRefused) {
		return "", errorf(Invalid, "%s isn't somewhere this session can write.", dir)
	} else if err != nil {
		return "", errorf(Failed, "%s couldn't be made.", dir)
	}
	var b strings.Builder
	if isPDF(file) {
		fmt.Fprintf(&b, "%s (%s): %d of %d pages, drawn as PNG by omni's PDF engine.\n", filepath.Base(file), res.Hash, len(res.Pages), res.PageCount)
	} else {
		fmt.Fprintf(&b, "%s (%s): %d of %d pages, drawn as PNG. A preview is approximate: it isn't Office's own drawing.\n", filepath.Base(file), res.Hash, len(res.Pages), res.PageCount)
	}
	written, err := writePages(dir, filepath.Join(res.Dir, outDir), res.Pages, env.Sandbox.CheckWrite)
	if err != nil {
		return "", err
	}
	for i, p := range res.Pages {
		fmt.Fprintf(&b, "  page %d: %s (%dx%d)", p.Page, written[i], p.Width, p.Height)
		if len(p.Warnings) > 0 {
			fmt.Fprintf(&b, ", not drawn: %s", oneLine(strings.Join(p.Warnings, "; "), 200))
		}
		b.WriteByte('\n')
	}
	if req.JSON {
		return jsonText(req.Verb, renderAnswer{Hash: res.Hash, PageCount: res.PageCount, Dir: dir, Pages: res.Pages})
	}
	return b.String(), nil
}

// maxDiffPages bounds how much of each document a diff reads.
const maxDiffPages = 50

// wholeView reads every page of a document's view.
func (s *Service) wholeView(ctx context.Context, file string) (*View, error) {
	var all *View
	offset := 0
	for page := 0; ; page++ {
		if page == maxDiffPages {
			return nil, errorf(Limit, "%s is too long to compare: its view runs past %d pages.", filepath.Base(file), maxDiffPages)
		}
		res, err := s.Client.Do(ctx, Request{Op: OpView, Input: file, Offset: offset})
		if err != nil {
			return nil, err
		}
		res.RemoveOutput()
		v := res.View
		if all == nil {
			all = &View{Hash: v.Hash, Total: v.Total, Labelled: v.Labelled}
		} else if v.Hash != all.Hash {
			return nil, errorf(Stale, "%s changed while it was being compared. Compare it again.", filepath.Base(file))
		}
		all.Items = append(all.Items, v.Items...)
		if v.Next == 0 {
			return all, nil
		}
		offset = v.Next
	}
}

func (s *Service) diff(ctx context.Context, req docwire.CLIRequest, env tools.Env) (string, bool, error) {
	if req.Turn != "" {
		return s.turnDiff(ctx, req, env)
	}
	files, err := s.files(req, env, 2)
	if err != nil {
		return "", false, err
	}
	for _, f := range files {
		if _, err := s.markOrigin(ctx, env, f); err != nil {
			return "", false, err
		}
	}
	res, err := s.Client.Do(ctx, Request{Op: OpDiff, Input: files[1], Before: files[0]})
	if err != nil {
		return "", false, err
	}
	defer res.RemoveOutput()
	if res.Diff == nil {
		return "", false, errorf(Failed, "The document diff gave no answer.")
	}
	d := res.Diff
	if req.JSON {
		out, err := jsonText(req.Verb, d)
		return out, d.Total > 0, err
	}
	return d.Patch, d.Total > 0, nil
}

func (s *Service) turnDiff(ctx context.Context, req docwire.CLIRequest, env tools.Env) (string, bool, error) {
	if len(req.Files) != 0 {
		return "", false, usage("omni doc diff --turn takes no document paths")
	}
	turn := event.TurnID(req.Turn)
	if req.Turn == "current" {
		turn = env.Turn
	}
	if turn == "" || s.TurnDiff == nil {
		return "", false, errorf(Unavailable, "This command has no turn checkpoints to compare.")
	}
	tc, err := s.TurnDiff(ctx, turn)
	if err != nil {
		return "", false, err
	}
	// The store's copies keep no download mark and no time, so the walks that made
	// them say where each document came from. Marked before any of it is shown.
	if err := s.markTurnOrigins(ctx, env, tc); err != nil {
		return "", false, errorf(Failed, "The turn diff's taint couldn't be recorded, so nothing is shown.")
	}
	changes := tc.Changes
	var b strings.Builder
	for i, c := range changes {
		path := filepath.Join(env.Workspace, c.Path)
		if err := env.Sandbox.CheckRead(path); err != nil {
			return "", false, errorf(Invalid, "A file in this turn's diff is no longer readable by this session.")
		}
		changes[i].Patch = env.Secrets.Patch(c.Path, c.Patch)
		fmt.Fprintf(&b, "%s %s\n%s", c.Change, quote(c.Path, 240), changes[i].Patch)
		if c.Omitted > 0 && !strings.Contains(changes[i].Patch, "changes omitted") {
			fmt.Fprintf(&b, "%d changes omitted.\n", c.Omitted)
		}
	}
	if req.JSON {
		if changes == nil {
			changes = []event.FileChange{}
		}
		out, err := jsonText(req.Verb, turnDiffAnswer{Changes: changes})
		return out, len(changes) > 0, err
	}
	if len(changes) == 0 {
		b.WriteString("This turn has no file changes.\n")
	}
	return b.String(), len(changes) > 0, nil
}

func (s *Service) check(ctx context.Context, req docwire.CLIRequest, env tools.Env) (string, bool, error) {
	files, err := s.files(req, env, 1)
	if err != nil {
		return "", false, err
	}
	if isPDF(files[0]) {
		return s.checkPDF(ctx, req, env, files[0])
	}
	if len(req.Pages) > 0 {
		return "", false, usage("--pages is for a PDF: omni doc check reads all of an Office document")
	}
	if _, err := s.markOrigin(ctx, env, files[0]); err != nil {
		return "", false, err
	}
	res, err := s.Client.Do(ctx, Request{Op: OpInspect, Input: files[0]})
	if err != nil {
		return "", false, err
	}
	defer res.RemoveOutput()
	r := res.Inspect
	if r == nil {
		return "", false, errorf(Failed, "The document worker gave no answer.")
	}
	found := r.NUncached > 0 || r.NDisagree > 0 || (!r.Opens && r.Unchecked == "")
	if req.JSON {
		out, err := jsonText(req.Verb, checkAnswer{Hash: res.Hash, Check: r, Macros: res.Package.Macros, External: res.Package.External})
		return out, found, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s, %s\n", filepath.Base(files[0]), res.Hash)
	switch {
	case r.Unchecked != "":
		fmt.Fprintf(&b, "Not checked whether it opens: %s.\n", r.Unchecked)
	case r.Opens:
		b.WriteString("It opens in the document engine.\n")
	default:
		b.WriteString("Problem: the document engine couldn't open it.\n")
	}
	if n := len(res.Package.Macros); n > 0 {
		fmt.Fprintf(&b, "It has %d macro parts, which omni never runs.\n", n)
	}
	if n := len(res.Package.External); n > 0 {
		fmt.Fprintf(&b, "It links to %d things outside it, which Office may fetch when a person opens it.\n", n)
	}
	if r.Labelled > 0 {
		fmt.Fprintf(&b, "%d items hold text a person reading it wouldn't see: omni doc read labels them.\n", r.Labelled)
	}
	if format, _ := FormatOf(files[0]); format == Excel {
		fmt.Fprintf(&b, "It has %d formulas.\n", r.Formulas)
		if r.NUncached > 0 {
			fmt.Fprintf(&b, "Problem: %d formulas have no cached value, so anything that reads the file without calculating sees them empty: %s. Fix it with omni doc edit and {\"op\":\"recalculate\"}.\n", r.NUncached, strings.Join(r.Uncached, ", "))
		}
		if r.NDisagree > 0 {
			fmt.Fprintf(&b, "Problem: for %d of the %d formulas recalculated, the cached value isn't what the document engine calculates. The file or the engine may be wrong; the engine is known to miss some date and lookup functions:\n", r.NDisagree, r.Recomputed)
			for _, d := range r.Disagree {
				fmt.Fprintf(&b, "  %s %s: the file has %s, the engine calculates %s\n", d.Cell, oneLine(d.Formula, 120), oneLine(d.Cached, 60), oneLine(d.Calculated, 60))
			}
		} else if r.Recomputed > 0 {
			fmt.Fprintf(&b, "For all %d formulas recalculated, the cached value is what the document engine calculates.\n", r.Recomputed)
		}
		if r.Unsupported != "" {
			fmt.Fprintf(&b, "Note: %s.\n", r.Unsupported)
		}
	}
	if !found {
		b.WriteString("No problems found.\n")
	}
	return b.String(), found, nil
}

// splitCells reads Sheet1!B2:C3 or 'My Sheet'!B2 as a sheet and a range.
func splitCells(at string) (string, string, error) {
	i := strings.LastIndexByte(at, '!')
	if i <= 0 || i == len(at)-1 {
		return "", "", fmt.Errorf("%s isn't cells on a sheet: name them as Sheet1!B2 or 'My Sheet'!B2:C3", quote(at, 60))
	}
	sheet, rng := at[:i], strings.ToUpper(at[i+1:])
	if strings.HasPrefix(sheet, "'") {
		if len(sheet) < 3 || !strings.HasSuffix(sheet, "'") {
			return "", "", fmt.Errorf("%s has a sheet name with no closing quote", quote(at, 60))
		}
		sheet = strings.ReplaceAll(sheet[1:len(sheet)-1], "''", "'")
	}
	if !cellRange.MatchString(rng) {
		return "", "", fmt.Errorf("%s isn't a cell or a range of cells such as B2 or B2:C3", quote(rng, 40))
	}
	return sheet, rng, nil
}

// rangeSize is how many rows and columns a range spans.
func rangeSize(rng string) (rows, cols int) {
	a, b, ok := strings.Cut(rng, ":")
	if !ok {
		return 1, 1
	}
	ca, ra := splitRef(a)
	cb, rb := splitRef(b)
	return abs(rb-ra) + 1, abs(cb-ca) + 1
}

func splitRef(ref string) (col, row int) {
	i := 0
	for i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z' {
		col = col*26 + int(ref[i]-'A'+1)
		i++
	}
	for ; i < len(ref); i++ {
		row = row*10 + int(ref[i]-'0')
	}
	return col, row
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// cellRange is a cell or a range of cells, in capitals.
var cellRange = regexp.MustCompile(`^[A-Z]{1,3}[1-9][0-9]{0,6}(:[A-Z]{1,3}[1-9][0-9]{0,6})?$`)
