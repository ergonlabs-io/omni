// Package edit is the native loop's one edit tool. A model sees it in the
// format it was trained on, and every format runs through the same engine:
// parse, check the file against what the model last read, compute the result
// in memory, then write it atomically.
package edit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/gitconfig"
	"github.com/ergonlabs-io/omni/internal/trash"
)

const toolName = "edit"

// Result statuses, as the model reads them.
const (
	StatusApplied        = "applied"
	StatusAlreadyApplied = "already_applied"
	StatusRejected       = "rejected"
)

// maxPatchBytes caps the diff text one file puts in the log.
const maxPatchBytes = 256 << 10

type opKind int

const (
	opUpdate opKind = iota
	opCreate
	opDelete
)

// op is one file's part of a call, in a form every format reduces to.
type op struct {
	path    string
	moveTo  string
	kind    opKind
	content []byte                                 // opCreate
	compute func(t *textFile) ([]splice, *Failure) // opUpdate; nil for a bare move
	anchors []anchorRef                            // hash-anchored calls, for recovery
	quoted  string                                 // the text a str_replace of one place quotes
}

// request is a parsed call. fingerprint identifies it across retries, which
// have new call IDs and may be spelled differently as JSON.
type request struct {
	format      Format
	workdir     string
	ops         []op
	fingerprint string
}

// rawInput is every field any format sends. Formats don't share field names,
// so which ones are present says which format a call is in.
type rawInput struct {
	Patch      string     `json:"patch,omitempty"`
	Workdir    string     `json:"workdir,omitempty"`
	Path       string     `json:"path,omitempty"`
	OldStr     string     `json:"old_str,omitempty"`
	NewStr     string     `json:"new_str,omitempty"`
	ReplaceAll bool       `json:"replace_all,omitempty"`
	Edits      []hashEdit `json:"edits,omitempty"`
	Create     *string    `json:"create,omitempty"`

	// What the call left out, which the fields above can't say: a missing string
	// and an empty one read the same, but an empty one deletes and a missing one
	// is a slip. Not part of the call's fingerprint.
	noNewStr bool  `json:"-"`
	noTextAt []int `json:"-"`
}

// noteMissing records which required strings the call left out or sent as null.
func (in *rawInput) noteMissing(raw []byte) {
	var probe struct {
		NewStr *string `json:"new_str"`
		Edits  []struct {
			Text *string `json:"text"`
		} `json:"edits"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return
	}
	in.noNewStr = probe.NewStr == nil
	for i, e := range probe.Edits {
		if e.Text == nil {
			in.noTextAt = append(in.noTextAt, i)
		}
	}
}

// parseInput reads a call in any format. A freeform patch arrives as a JSON
// string, or as raw text from a caller that has already unwrapped it.
func parseInput(input json.RawMessage) (*request, *Failure) {
	trimmed := bytes.TrimSpace(input)
	if len(trimmed) == 0 {
		return nil, fail(CodeInvalidInput, "", "empty input")
	}
	var in rawInput
	switch trimmed[0] {
	case '{':
		if err := json.Unmarshal(trimmed, &in); err != nil {
			return nil, fail(CodeInvalidInput, "", "input is not valid JSON: %v", err)
		}
		in.noteMissing(trimmed)
	case '"':
		if err := json.Unmarshal(trimmed, &in.Patch); err != nil {
			return nil, fail(CodeInvalidInput, "", "input is not valid JSON: %v", err)
		}
	default:
		in.Patch = string(input)
	}

	req := &request{workdir: in.Workdir}
	switch {
	case in.Patch != "":
		req.format = FormatApplyPatch
		parsed, f := parsePatch(in.Patch)
		if f != nil {
			return nil, f
		}
		seen := map[string]bool{}
		for _, o := range parsed {
			paths := []string{filepath.Clean(o.path)}
			if o.moveTo != "" && filepath.Clean(o.moveTo) != paths[0] {
				paths = append(paths, filepath.Clean(o.moveTo))
			}
			for _, p := range paths {
				if seen[p] {
					return nil, fail(CodeDuplicatePath, p, "a patch may touch each path once; merge the hunks")
				}
				seen[p] = true
			}
			req.ops = append(req.ops, patchOpFor(o))
		}
		in = rawInput{Patch: cleanPatch(in.Patch), Workdir: in.Workdir}
	case len(in.Edits) > 0 || in.Create != nil:
		req.format = FormatHashline
		o, f := hashOp(&in)
		if f != nil {
			return nil, f
		}
		req.ops = []op{o}
	case in.Path != "" && (in.OldStr != "" || in.NewStr != ""):
		req.format = FormatStrReplace
		o, f := strReplaceOp(&in)
		if f != nil {
			return nil, f
		}
		req.ops = []op{o}
	default:
		return nil, fail(CodeInvalidInput, in.Path, "input matches no edit format")
	}

	canon, err := json.Marshal(in)
	if err != nil {
		return nil, fail(CodeInvalidInput, "", "cannot encode input: %v", err)
	}
	sum := sha256.Sum256(canon)
	req.fingerprint = hex.EncodeToString(sum[:])
	return req, nil
}

// Tool is the edit tool. Each session has its own, over its own Ledger.
type Tool struct {
	ledger *Ledger
	ops    fileOps
	// beforeCommit runs between verifying and writing, for tests.
	beforeCommit func()
}

var _ tools.Tool = (*Tool)(nil)

// New returns the edit tool for a session. The read tool must report to the
// same ledger, since an edit is refused until its file has been read, unless it
// quotes the file (quotesTheFile). A file it deletes goes to bin, the person's
// Trash, and a delete that can't go there doesn't happen. A nil bin removes files
// outright, which only tests choose.
func New(ledger *Ledger, bin *trash.Trash) *Tool {
	ops := fileOps{rename: (*os.Root).Rename, remove: (*os.Root).Remove}
	if bin != nil {
		ops.trash = func(dir *os.Root, name, abs string) (*trash.Item, error) {
			return withDir(dir, func(d *os.File) (*trash.Item, error) {
				it, err := bin.Move(d, name, abs)
				return &it, err
			})
		}
		ops.untrash = func(dir *os.Root, it *trash.Item, name string) error {
			_, err := withDir(dir, func(d *os.File) (*trash.Item, error) { return nil, bin.Restore(*it, d, name) })
			return err
		}
	}
	return &Tool{ledger: ledger, ops: ops}
}

// withDir runs f on the directory a root is open on.
func withDir(dir *os.Root, f func(*os.File) (*trash.Item, error)) (*trash.Item, error) {
	d, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return f(d)
}

// Name implements tools.Tool.
func (t *Tool) Name() string { return toolName }

// Render implements tools.Tool. Every family's tool has the same name and
// reaches the same engine, and Run takes a call in any format, so a session
// resumed under another build can't strand a call.
func (t *Tool) Render(family string) tools.ToolSpec {
	s := formats[FormatFor(family)]
	return tools.ToolSpec{Name: toolName, Description: s.description, InputSchema: json.RawMessage(s.schema)}
}

// Classify implements tools.Tool. An edit always mutates, malformed or not.
func (t *Tool) Classify(json.RawMessage) tools.Effect { return tools.Mutating }

// outcome is the Result a model reads.
type outcome struct {
	Status  string       `json:"status"`
	Message string       `json:"message,omitempty"`
	Files   []fileResult `json:"files,omitempty"`
	Anchors string       `json:"anchors,omitempty"`
	Error   *Failure     `json:"error,omitempty"`
}

type fileResult struct {
	Path    string `json:"path"`
	Change  string `json:"change"`
	Hash    string `json:"hash,omitempty"`
	Added   int    `json:"added,omitempty"`
	Removed int    `json:"removed,omitempty"`
	// Trash is where a deleted file went: the person's Trash, where they can take
	// it back.
	Trash string `json:"trash,omitempty"`
}

// Run implements tools.Tool. Refusals are results for the model to act on;
// the error return is for a cancelled context only.
func (t *Tool) Run(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	return tools.Report(call, env, callInfo(call.Input), func() (tools.Result, error) {
		return t.run(ctx, call, env)
	})
}

// callInfo is how a call shows up in the log. Input that doesn't parse is still a
// call, and the refusal says what is wrong with it.
func callInfo(input json.RawMessage) tools.CallInfo {
	info := tools.CallInfo{Kind: event.ToolKindEdit, Title: toolName}
	req, f := parseInput(input)
	if f != nil {
		return info
	}
	for _, o := range req.ops {
		info.Locations = append(info.Locations, event.Location{Path: o.path})
	}
	if len(req.ops) > 0 {
		info.Title = req.ops[0].path
	}
	if len(req.ops) > 1 {
		info.Title += fmt.Sprintf(" and %d more", len(req.ops)-1)
	}
	return info
}

func (t *Tool) run(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	req, f := parseInput(call.Input)
	if f != nil {
		return rejected(f), nil
	}
	if !filepath.IsAbs(env.Workspace) {
		return rejected(fail(CodeBadPath, env.Workspace, "workspace must be an absolute path")), nil
	}
	if env.Sandbox == nil {
		return tools.Result{}, errNoSandbox
	}
	root, err := realPath(env.Workspace)
	if err != nil {
		return rejected(fail(CodeBadPath, env.Workspace, "workspace is not usable: %v", err)), nil
	}

	plan, f := t.prepare(env, req, root)
	if f != nil {
		return rejected(f), nil
	}
	if plan.done != nil {
		return result(outcome{Status: StatusAlreadyApplied, Files: plan.done,
			Message: "This edit is already applied, so nothing was written. To make the same change again, send a different edit."})
	}

	if t.beforeCommit != nil {
		t.beforeCommit()
	}
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	if f := commit(env.Sandbox, plan.changes, t.ops); f != nil {
		if f.Code == CodePartialApply {
			for _, c := range plan.changes {
				t.ledger.forget(c.abs)
				t.ledger.forget(c.from)
			}
		}
		// A deleted file that couldn't be taken back out of the Trash is there still
		// (its content was put back from what was read): said, so that putting the
		// turn back takes the Trash's copy and the person hears where it is.
		r := rejected(f)
		r.Trashed = trashedBy(plan.changes)
		return r, nil
	}

	var posts []postImage
	for _, c := range plan.changes {
		if c.deleted {
			t.ledger.forget(c.abs)
		} else if !c.quoted {
			t.ledger.record(c.abs, c.newHash)
		}
		posts = append(posts, postImage{c.abs, c.newHash})
		if c.from != "" {
			t.ledger.forget(c.from)
			posts = append(posts, postImage{c.from, ""})
		}
	}
	t.ledger.remember(req.fingerprint, posts)

	files, diff := report(call.ID, plan.changes, env.Secrets)
	// The edit is done either way. A log that refuses this also refuses the call's
	// outcome, which is what reports it.
	_ = env.Sink.Emit(event.Item{ID: event.ItemID(string(call.ID) + "-diff"), Version: event.Version, Body: diff})
	out := outcome{Status: StatusApplied, Files: files}
	if req.format == FormatHashline && len(plan.changes) == 1 && !plan.changes[0].deleted {
		out.Anchors = changedAnchors(plan.changes[0].new, plan.changes[0].splices, env.Secrets.FileLines(plan.changes[0].abs, plan.changes[0].source(), plan.changes[0].old.at))
		out.Message = "Line numbers below an edit have moved; use these anchors, not older ones."
	}
	// A file the edit deleted is in the Trash: said once it is there, as the trash
	// tool says it, so the person hears they can take it back.
	trashed := 0
	for _, f := range files {
		if f.Trash != "" {
			trashed++
		}
	}
	if trashed > 0 {
		out.Message = strings.TrimSpace(out.Message + " " + fmt.Sprintf("Moved %d deleted %s to the Trash. The person can take %s back from the Trash, or by putting this turn back.",
			trashed, plural(trashed, "file", "files"), plural(trashed, "it", "them")))
	}
	r, err := result(out)
	r.Trashed = trashedBy(plan.changes)
	return r, err
}

// trashedBy is what the changes left in the Trash.
func trashedBy(changes []*change) []trash.Moved {
	var moved []trash.Moved
	for _, c := range changes {
		if c.trashed != nil {
			moved = append(moved, trash.Moved{Abs: c.abs, Item: *c.trashed})
		}
	}
	return moved
}

// plan is a verified call: either the changes to write, or done when the call
// already took effect.
type plan struct {
	changes []*change
	done    []fileResult
}

// prepare does everything short of writing, so a call that can't be finished
// is refused with every file untouched.
func (t *Tool) prepare(env tools.Env, req *request, root string) (*plan, *Failure) {
	sb := env.Sandbox
	type target struct {
		abs, rel string
		snap     snapshot
	}
	targets := make([]target, len(req.ops))
	for i, o := range req.ops {
		abs, rel, f := resolve(sb, root, req.workdir, o.path)
		if f != nil {
			return nil, f
		}
		if o.kind == opDelete {
			if f := deletesALink(root, req.workdir, o.path, abs); f != nil {
				return nil, f
			}
		}
		snap, f := readSnapshot(abs, rel)
		if f != nil {
			return nil, f
		}
		// The file in hand is held to the check its path passed: a command can flip
		// a link on the way to it between the two, and a refusal can quote it.
		held := abs
		if snap.exists {
			held = snap.at
			if err := sb.CheckWrite(held); err != nil {
				return nil, fail(CodeDenied, rel, "%v", err)
			}
		}
		// A refusal can quote the file, so one from outside the project taints first.
		if err := tools.MarkOutside(env, toolName, held); err != nil {
			return nil, fail(CodeDenied, rel, "this session's taint could not be recorded, so nothing was read or written: %v", err)
		}
		// So does a file a browser or a mail client saved, wherever it is: its lines
		// can reach the model in a refusal, in fresh anchors or in the diff.
		if snap.downloaded() {
			if err := tools.MarkTaint(env, tools.TaintDownloadedFile(toolName, held)); err != nil {
				return nil, fail(CodeDenied, rel, "this session's taint could not be recorded, so nothing was read or written: %v", err)
			}
		}
		targets[i] = target{abs, rel, snap}
	}

	if done := t.alreadyApplied(req, root); done != nil {
		return &plan{done: done}, nil
	}

	p := &plan{}
	var settled []fileResult // files that already hold what the call adds
	for i, o := range req.ops {
		tg := targets[i]
		c := &change{rel: tg.rel, abs: tg.abs, old: tg.snap}

		if o.kind == opCreate {
			if tg.snap.exists {
				if bytes.Equal(tg.snap.data, o.content) {
					t.ledger.record(tg.abs, tg.snap.hash)
					settled = append(settled, fileResult{Path: tg.rel, Change: "add", Hash: tg.snap.hash})
					continue
				}
				return nil, fail(CodeFileExists, tg.rel, "file already exists with other content; nothing was applied").
					hint("Read it and update it instead.")
			}
			c.new, c.newHash = o.content, Hash(o.content)
			if f := writesPlaceholder(c); f != nil {
				return nil, f
			}
			if f := writesGitProgram(c, nil); f != nil {
				return nil, f
			}
			p.changes = append(p.changes, c)
			continue
		}

		if !tg.snap.exists {
			return nil, fail(CodeNotFound, tg.rel, "no such file")
		}
		// The name asked for and the file in hand both decide how strictly lines are
		// hidden: a link can give a secrets file a harmless name.
		hide := env.Secrets.FileLines(tg.abs, tg.snap.at)
		if f := t.checkPrecondition(tg.abs, tg.rel, tg.snap, o, hide); f != nil {
			if f.Code != CodeNotRead || t.ledger.wasRestored() || !quotesTheFile(sb, tg.abs, tg.snap, o) {
				return nil, f
			}
			c.quoted = true
		}

		if o.kind == opDelete {
			c.deleted = true
			p.changes = append(p.changes, c)
			continue
		}

		c.new = tg.snap.data
		if o.compute != nil {
			if f := computeUpdate(c, o, hide); f != nil {
				return nil, f
			}
			if f := writesPlaceholder(c); f != nil {
				return nil, f
			}
		}
		c.newHash = Hash(c.new)
		if o.moveTo != "" {
			abs, rel, f := resolve(sb, root, req.workdir, o.moveTo)
			if f != nil {
				return nil, f
			}
			if abs != tg.abs {
				dest, f := readSnapshot(abs, rel)
				if f != nil {
					return nil, f
				}
				if dest.exists {
					return nil, fail(CodeFileExists, rel, "move destination already exists; nothing was applied")
				}
				c.from, c.abs, c.rel = tg.abs, abs, rel
			}
		}
		if c.from == "" && c.newHash == tg.snap.hash {
			return nil, fail(CodeNoChange, tg.rel, "this edit would leave the file as it is; nothing was written")
		}
		was := c.old.data
		if c.from != "" {
			was = nil // a move's destination is new
		}
		if f := writesGitProgram(c, was); f != nil {
			return nil, f
		}
		p.changes = append(p.changes, c)
	}
	if len(p.changes) == 0 {
		p.done = settled
	}
	return p, nil
}

// alreadyApplied returns the call's files if a previous identical call left
// every one of them as it is now.
func (t *Tool) alreadyApplied(req *request, root string) []fileResult {
	posts := t.ledger.posts(req.fingerprint)
	if len(posts) == 0 {
		return nil
	}
	var files []fileResult
	for _, p := range posts {
		rel, err := filepath.Rel(root, p.path)
		if err != nil {
			return nil
		}
		snap, f := readSnapshot(p.path, rel)
		if f != nil || snap.hash != p.hash {
			return nil
		}
		change := "modify"
		if p.hash == "" {
			change = "delete"
		}
		files = append(files, fileResult{Path: rel, Change: change, Hash: p.hash})
	}
	return files
}

// checkPrecondition refuses an edit to a file that isn't as the model last
// read it. For a hash-anchored edit the refusal carries fresh anchors, and a
// hash-anchored retry may go ahead on them: the model has been shown the lines
// it was editing, and has to match them line by line. That is no read of the
// file, so it does nothing for an edit in any other form, which has no such check.
func (t *Tool) checkPrecondition(abs, rel string, snap snapshot, o op, hide func(string) string) *Failure {
	seen, ok := t.ledger.last(abs)
	if ok && seen == snap.hash {
		return nil
	}
	if len(o.anchors) > 0 && t.ledger.anchorsFor(abs, snap.hash) {
		return nil
	}
	var f *Failure
	if ok {
		f = fail(CodeStale, rel, "file changed since it was last read; nothing was applied").
			hint("Read the file again and redo the edit against what's there now.")
	} else {
		f = fail(CodeNotRead, rel, "file hasn't been read in this session; nothing was applied").
			hint("Open it with the read tool first: seeing it through bash or search doesn't count.")
		if t.ledger.wasRestored() {
			// A read logged before reads were recorded can't be told from none.
			f = fail(CodeNotRead, rel, "the session was restarted, and a file read before that has to be read again; nothing was applied").
				hint("Read it again, then redo the edit.")
		}
	}
	if len(o.anchors) > 0 && !looksBinary(snap.data) {
		t.ledger.show(abs, snap.hash)
		text := newTextFile(snap.data)
		text.hide = hide
		recoverAnchors(f, text, o.anchors)
	}
	return f
}

// quotesTheFile reports whether an edit of a file nobody has read shows it was seen
// anyway, through bash or search: it quotes text that is there exactly once. Anything
// else keeps the refusal, which says nothing about what the file holds. It lets
// through only that one edit and is no read of the file. After a restart it is off:
// an edit whose diff never reached the log would quote what it left, and apply twice.
//
// A file the model may not read stays one it can't probe or copy out. As for a read,
// the sandbox is asked once the file is open, about where the file in hand is, which
// also has to be what is at the path itself and not behind a link put there since.
func quotesTheFile(sb tools.Sandbox, abs string, snap snapshot, o op) bool {
	if o.quoted == "" || looksBinary(snap.data) || len(findOld(snap.data, o.quoted)) != 1 || sb.CheckRead(snap.at) != nil {
		return false
	}
	current, err := os.Lstat(abs)
	return err == nil && os.SameFile(snap.info, current)
}

// hiddenText is what a model is told about text it was shown as a placeholder.
const hiddenText = tools.RedactedText + " stands in for text kept from you, and isn't in the file. Match the text around it."

// writesPlaceholder refuses an edit that would leave more of the placeholder in a file
// than there is now. The model has no other source for those characters than something
// taken out of what it was shown, and a file holding them has lost what they stood for,
// in a way nothing would notice until the file was used. It goes by the text and not by
// what this session saw, so it holds for a copy made in a child, or after a restart or a
// compaction. A person's literal use of it is rare, and bash can still write it.
func writesPlaceholder(c *change) *Failure {
	placeholder := []byte(tools.RedactedText)
	if bytes.Count(c.new, placeholder) <= bytes.Count(c.old.data, placeholder) {
		return nil
	}
	return fail(CodeRedactedText, c.rel, "this edit adds %s, which stands in for text kept from you; nothing was applied", tools.RedactedText).
		hint("Leave what was hidden out of the edit and change only the text around it. If you do mean those characters, write them with bash.")
}

// gitConfigPath matches what git reads as a repository's config: config and
// config.worktree anywhere in a .git directory, including its worktrees' and
// submodules'. Either case, since macOS folds case.
var gitConfigPath = regexp.MustCompile(`(?i)/\.git/(.*/)?config(\.worktree)?$`)

// writesGitProgram refuses an edit that would give a git config file a setting that
// makes git run a program, read a file or fetch and push somewhere else, as package
// gitconfig lists them, or change one it has. Under a git_write_grant the sandbox lets
// edit write config, and the person's own git would obey such a setting later,
// outside any sandbox. One that was there already can stay. Where git fetches and
// pushes is the person's: see gitconfig.Judge. A file that can't be
// read the way git reads it, before or after, is refused too, since it can't be
// checked.
func writesGitProgram(c *change, was []byte) *Failure {
	if !gitConfigPath.MatchString(filepath.ToSlash(c.abs)) {
		return nil
	}
	before, err := gitconfig.Parse(was)
	if err != nil {
		return fail(CodeDenied, c.rel, "this git config can't be checked for settings that make git run something, so edit won't change it; nothing was applied").
			hint("Change config with git config, under a git-write grant.")
	}
	after, err := gitconfig.Parse(c.new)
	if err != nil {
		return fail(CodeDenied, c.rel, "this edit leaves git config that can't be checked for settings that make git run something (%v); nothing was applied", err).
			hint("Change config with git config, under a git-write grant.")
	}
	changes := gitconfig.For(c.abs).Changes(before, after)
	if len(changes) == 0 {
		return nil
	}
	names := make([]string, len(changes))
	where := false
	for i, ch := range changes {
		names[i] = ch.Name
		where = where || gitconfig.Where(ch.Name)
	}
	hint := "Only the person can set this, outside omni. Ask them, or leave it out."
	if where {
		hint = "Adding, changing, renaming or removing a remote, and which remote a branch, push or pull goes to, are the person's to do: ask them to run it, such as git remote add or gh repo fork --remote, themselves."
	}
	return fail(CodeDenied, c.rel, "this edit changes %s, which makes git run a program, read a file or fetch and push somewhere the person didn't say, and the person's own git would obey it later, outside the sandbox; nothing was applied", strings.Join(names, ", ")).
		hint("%s", hint)
}

// computeUpdate works out an update's new content from the snapshot.
func computeUpdate(c *change, o op, hide func(string) string) *Failure {
	data := c.old.data
	if looksBinary(data) {
		return fail(CodeBinary, c.rel, "file looks binary or UTF-16; nothing was applied").
			hint("Edit it with a tool that understands the format.")
	}
	text := newTextFile(data)
	text.hide = hide
	splices, f := o.compute(text)
	if f != nil {
		f.Path = c.rel
		return f
	}
	splices = text.joinTail(splices)
	if sortSplices(splices) {
		return fail(CodeOverlap, c.rel, "two edits touch the same text; nothing was applied")
	}
	if !utf8.Valid(data) {
		for _, s := range splices {
			if !isASCII(s.repl) {
				return fail(CodeEncoding, c.rel, "file isn't valid UTF-8, so non-ASCII text can't be added safely; nothing was applied").
					hint("Use ASCII, or convert the file first.")
			}
		}
	}
	c.splices = splices
	c.new = applySplices(data, splices)
	return nil
}

func rejected(f *Failure) tools.Result {
	r, _ := result(outcome{Status: StatusRejected, Error: f})
	r.IsError = true
	return r
}

func result(o outcome) (tools.Result, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return tools.Result{}, fmt.Errorf("edit: encode result: %w", err)
	}
	return tools.Result{Output: raw}, nil
}

// report describes what was committed, to the model and to the log.
func report(id event.ToolCallID, changes []*change, known *tools.Secrets) ([]fileResult, event.Diff) {
	diff := event.Diff{ToolCallID: id}
	files := make([]fileResult, 0, len(changes))
	for _, c := range changes {
		fc := event.FileChange{Path: c.rel, Change: c.changeKind(), OldHash: c.old.hash, NewHash: c.newHash}
		fc.Patch, fc.Added, fc.Removed = lineDiff(c)
		fc.Patch = known.Patch(c.abs, fc.Patch)
		diff.Changes = append(diff.Changes, fc)
		fr := fileResult{Path: c.rel, Change: string(fc.Change), Hash: c.newHash, Added: fc.Added, Removed: fc.Removed}
		if c.trashed != nil {
			fr.Trash = c.trashed.Path
		}
		files = append(files, fr)
	}
	return files, diff
}

// lineDiff renders a change as zero-context hunks, grouped over whole lines.
// Text that isn't UTF-8 can't go in JSON intact, so it's counted but not shown.
func lineDiff(c *change) (string, int, int) {
	old := c.old.data
	splices := c.splices
	if len(splices) == 0 {
		switch {
		case !c.old.exists:
			splices = []splice{{repl: c.new}}
		case c.deleted:
			splices = []splice{{end: len(old)}}
		default:
			return "", 0, 0 // a bare move
		}
	}
	t := newTextFile(old)
	var b strings.Builder
	added, removed, shift := 0, 0, 0
	for i := 0; i < len(splices); {
		first := t.lineStartOf(splices[i].off)
		endOff := t.lineEndOf(splices[i].end)
		j := i + 1
		for j < len(splices) && splices[j].off <= endOff {
			endOff = t.lineEndOf(splices[j].end)
			j++
		}
		oldText := old[first:endOff]
		newText := applySplices(oldText, offsetSplices(splices[i:j], first))
		oldLines, newLines := diffLines(oldText), diffLines(newText)
		line := t.lineAt(first) + 1
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", line, len(oldLines), line+shift, len(newLines))
		for _, l := range oldLines {
			b.WriteString("-" + l + "\n")
		}
		for _, l := range newLines {
			b.WriteString("+" + l + "\n")
		}
		added += len(newLines)
		removed += len(oldLines)
		shift += len(newLines) - len(oldLines)
		i = j
	}
	patch := b.String()
	if !utf8.ValidString(patch) || len(patch) > maxPatchBytes {
		patch = ""
	}
	return patch, added, removed
}

func offsetSplices(s []splice, by int) []splice {
	out := make([]splice, len(s))
	for i, sp := range s {
		out[i] = splice{sp.off - by, sp.end - by, sp.repl}
	}
	return out
}

func diffLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return splitText(string(b))
}

// lineStartOf returns the start of the line holding offset.
func (t *textFile) lineStartOf(offset int) int {
	if i := t.lineAt(offset); i < len(t.lines) {
		return t.lines[i].start
	}
	if n := len(t.lines); n > 0 && len(t.ending(n-1)) == 0 {
		return t.lines[n-1].start // appending joins the unterminated last line
	}
	return len(t.data)
}

// lineEndOf returns the end of the line holding the last byte before offset,
// terminator included.
func (t *textFile) lineEndOf(offset int) int {
	if offset == 0 {
		return 0
	}
	if i := t.lineAt(offset - 1); i < len(t.lines) {
		return t.lines[i].next
	}
	return len(t.data)
}

// OnePath is the one file a call writes, when it is a str_replace or hash-anchored
// call to a path given whole, in no working directory: the only calls a caller can
// hold to a folder by their path alone. A patch, which can touch, move and delete
// several, is never one.
func OnePath(input json.RawMessage) (string, bool) {
	req, f := parseInput(input)
	if f != nil || req.workdir != "" || len(req.ops) != 1 || (req.format != FormatStrReplace && req.format != FormatHashline) {
		return "", false
	}
	o := req.ops[0]
	if o.moveTo != "" || !filepath.IsAbs(o.path) || filepath.Clean(o.path) != o.path {
		return "", false
	}
	return o.path, true
}
