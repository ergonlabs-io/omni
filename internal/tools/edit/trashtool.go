package edit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/trash"
	"golang.org/x/sys/unix"
)

// TrashTool moves files and folders to the person's Trash: the way the agent
// deletes the person's files, by a bash "trash" command (tools.InterceptTrash), so
// they can take them back from the Trash as well as by putting the turn back. It
// reaches files as the edit tool does, through the session's sandbox and folders held
// open one name at a time.
//
// It moves exactly what was looked at before anyone was asked (JudgeTrash): each file
// and folder by its device and inode, and the folder it is in by its own. A person
// asked about "Drafts" said yes to the files Drafts held then. If a command left
// running swaps a folder on the way for a link, or for another folder of the same
// name, or puts new files in, those are not what was asked about, and they stay.
type TrashTool struct {
	bin    *trash.Trash
	judged *trashJudgment
}

var _ tools.Tool = (*TrashTool)(nil)

// NewTrash returns the trash tool with nothing judged, which moves nothing: see
// JudgeTrash. A nil bin has no Trash, and every call says so.
func NewTrash(bin *trash.Trash) *TrashTool { return &TrashTool{bin: bin} }

// JudgeTrash returns the trash tool for one call, having looked at what it names now:
// before the call is authorized, so that what the person is asked about is what moves.
// workspace is where relative paths start.
func JudgeTrash(bin *trash.Trash, workspace string, input json.RawMessage) *TrashTool {
	return &TrashTool{bin: bin, judged: judgeTrash(workspace, input)}
}

// TrashFile is a file a call will move, as it was judged.
type TrashFile struct {
	Path string // absolute, links in the folders above it resolved
	// Disk is Path with its folder spelled the way the disk spells it, read in the
	// same look: on a disk that folds names, another spelling of a person's folder is
	// still theirs, and the sandbox lets it be written. Empty if it couldn't be read.
	Disk string
	Link bool // the name is a link: the link goes, not what it leads to
	// Self is the file judged, by the same identity the Trash moves it by: device,
	// inode and, on Linux, when it was made or its inode last changed.
	Self trash.File
}

// Judged is every file the call will move, as it was judged: what the person is
// asked about, so that the question names exactly what can go. Folders aren't in it:
// one goes only once it is empty. ok is false when nothing was judged, or the
// judgment refused the call: then nothing moves at all.
func (t *TrashTool) Judged() (files []TrashFile, ok bool) {
	if t.judged == nil || t.judged.refused != "" {
		return nil, false
	}
	for _, tg := range t.judged.targets {
		for _, f := range tg.files {
			files = append(files, TrashFile{Path: f.abs, Disk: f.disk, Link: f.link, Self: f.self})
		}
	}
	return files, true
}

// maxTrashFiles bounds the files one call takes, a folder's included.
const maxTrashFiles = 1000

// trashDescription and trashSchema describe the tool, though no request lists it:
// the loop hands it a bash "trash" command, and the turn's context tells the model.
const trashDescription = "Move the user's files or folders to the Trash."

const trashSchema = `{"type":"object","properties":{"paths":{"type":"array","items":{"type":"string"}}},"required":["paths"]}`

// Name implements tools.Tool.
func (t *TrashTool) Name() string { return tools.TrashToolName }

// Render implements tools.Tool.
func (t *TrashTool) Render(string) tools.ToolSpec {
	return tools.ToolSpec{Name: tools.TrashToolName, Description: trashDescription, InputSchema: json.RawMessage(trashSchema)}
}

// Classify implements tools.Tool.
func (t *TrashTool) Classify(json.RawMessage) tools.Effect { return tools.Mutating }

type trashInput struct {
	Paths []string `json:"paths"`
}

type trashOutcome struct {
	Status  string        `json:"status"`
	Message string        `json:"message,omitempty"`
	Trashed []trashedFile `json:"trashed,omitempty"`
	Failed  []trashFailed `json:"failed,omitempty"`
}

type trashedFile struct {
	Path  string `json:"path"`
	Trash string `json:"trash,omitempty"`
}

type trashFailed struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

// ident is a file by its device and inode, and on Linux a second factor, since an
// inode's number goes to the next file made there: what it is, whatever its name
// (see trash.File).
type ident = trash.File

// lookAt is what is at path, not followed if it is a link.
func lookAt(dirfd int, name string) (ident, bool, error) {
	f, kind, err := trash.Look(dirfd, name)
	return f, kind == unix.S_IFLNK, err
}

// judgedFile is a file or folder as it was judged: its path, itself, and the folder
// it is in.
type judgedFile struct {
	abs, disk    string // disk: see TrashFile.Disk
	self, parent ident
	link         bool
}

// judgedTarget is one path of a call, and what it held.
type judgedTarget struct {
	path, abs string
	files     []judgedFile // a folder's files and links; the path itself for a file
	dirs      []judgedFile // a folder's folders, deepest first, itself last
}

// trashJudgment is what a call named, as it was when it was judged. refused says why
// it can't go at all.
type trashJudgment struct {
	targets []judgedTarget
	refused string
	paths   []string // every path the call named, as written
}

// judgeTrash looks at what a call names. Every path is looked at, and every file
// found, before anything moves, so a call that names something it can't take, or too
// much, takes nothing. Whether the session may touch it is the sandbox's to say when
// it runs.
func judgeTrash(workspace string, input json.RawMessage) *trashJudgment {
	var in trashInput
	if err := json.Unmarshal(input, &in); err != nil || len(in.Paths) == 0 {
		return &trashJudgment{refused: "Send {\"paths\": [...]}, the files or folders to move to the Trash."}
	}
	j := judgeTrashPaths(workspace, in.Paths)
	j.paths = in.Paths
	return j
}

func judgeTrashPaths(workspace string, paths []string) *trashJudgment {
	if !filepath.IsAbs(workspace) {
		return &trashJudgment{refused: "The working folder isn't an absolute path, so nothing was deleted."}
	}
	root, err := realPath(workspace)
	if err != nil {
		return &trashJudgment{refused: fmt.Sprintf("The working folder can't be used: %v", err)}
	}
	parents := map[string]ident{}
	parentOf := func(abs string) (ident, error) {
		dir := filepath.Dir(abs)
		if id, ok := parents[dir]; ok {
			return id, nil
		}
		id, _, err := lookAt(unix.AT_FDCWD, dir)
		if err != nil {
			return ident{}, err
		}
		parents[dir] = id
		return id, nil
	}
	spelled := map[string]string{}
	diskName := func(abs string) string {
		dir := filepath.Dir(abs)
		d, ok := spelled[dir]
		if !ok {
			if c, err := project.Canonical(dir); err == nil {
				d = c
			}
			spelled[dir] = d
		}
		if d == "" {
			return ""
		}
		return filepath.Join(d, filepath.Base(abs))
	}
	j := &trashJudgment{}
	count, dirs := 0, 0
	for _, p := range paths {
		refuse := func(why any) *trashJudgment {
			return &trashJudgment{refused: fmt.Sprintf("%s: %v. Nothing was moved to the Trash.", p, why)}
		}
		// The name is what goes, never what a link leads to: the person was asked
		// about the name, and a link may lead anywhere.
		abs, f := nameIn(root, p)
		if f != nil {
			return refuse(f.Message)
		}
		tg := judgedTarget{path: p, abs: abs}
		err := filepath.WalkDir(abs, func(q string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			self, link, err := lookAt(unix.AT_FDCWD, q)
			if err != nil {
				return err
			}
			parent, err := parentOf(q)
			if err != nil {
				return err
			}
			jf := judgedFile{abs: q, disk: diskName(q), self: self, parent: parent, link: link}
			if d.IsDir() {
				// Folders count toward the bound as well: a tree of empty folders
				// is no cheaper to walk.
				if dirs++; dirs > maxTrashFiles {
					return errTooMany
				}
				tg.dirs = append(tg.dirs, jf)
				return nil
			}
			tg.files = append(tg.files, jf)
			if count+len(tg.files) > maxTrashFiles {
				return errTooMany
			}
			return nil
		})
		if errors.Is(err, errTooMany) {
			return &trashJudgment{refused: fmt.Sprintf("That is more than %d files, so nothing was moved to the Trash. Send fewer at a time.", maxTrashFiles)}
		}
		if err != nil {
			return refuse(err)
		}
		slices.Reverse(tg.dirs)
		count += len(tg.files)
		j.targets = append(j.targets, tg)
	}
	return j
}

// Run implements tools.Tool.
func (t *TrashTool) Run(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	var in trashInput
	_ = json.Unmarshal(call.Input, &in)
	info := tools.CallInfo{Kind: event.ToolKindDelete, Title: tools.TrashToolName}
	for _, p := range in.Paths {
		info.Locations = append(info.Locations, event.Location{Path: p})
	}
	if len(in.Paths) > 0 {
		info.Title = in.Paths[0]
		if len(in.Paths) > 1 {
			info.Title += fmt.Sprintf(" and %d more", len(in.Paths)-1)
		}
	}
	return tools.Report(call, env, info, func() (tools.Result, error) {
		return t.run(ctx, env)
	})
}

func (t *TrashTool) run(ctx context.Context, env tools.Env) (tools.Result, error) {
	if t.bin == nil {
		return trashRefused("There is no Trash here, so nothing was deleted."), nil
	}
	if t.judged == nil {
		// Fail closed: what wasn't looked at before the ask isn't moved.
		return trashRefused("omni didn't look at these files before asking, so nothing was moved to the Trash."), nil
	}
	if env.Sandbox == nil {
		return tools.Result{}, errNoSandbox
	}
	root, err := realPath(env.Workspace)
	if err != nil {
		return trashRefused(fmt.Sprintf("The working folder can't be used: %v", err)), nil
	}
	if t.judged.refused != "" {
		// The judgment looked at the disk before the sandbox was asked: what it says
		// of a path the session can't reach (that it isn't there, or holds too many
		// files) isn't the agent's to hear. The sandbox speaks first.
		for _, p := range t.judged.paths {
			if _, _, f := resolveName(env.Sandbox, root, p); f != nil {
				return trashRefused(fmt.Sprintf("%s: %s. Nothing was moved to the Trash.", p, f.Message)), nil
			}
		}
		return trashRefused(t.judged.refused), nil
	}
	// The sandbox is asked about every path before anything moves.
	for _, tg := range t.judged.targets {
		abs, _, f := resolveName(env.Sandbox, root, tg.path)
		if f != nil {
			return trashRefused(fmt.Sprintf("%s: %s. Nothing was moved to the Trash.", tg.path, f.Message)), nil
		}
		if abs != tg.abs {
			return trashRefused(fmt.Sprintf("%s: a folder on its way changed after you were asked, so nothing was moved to the Trash.", tg.path)), nil
		}
	}

	var out trashOutcome
	var moved []trash.Moved
	name := func(abs string) string {
		if r, err := filepath.Rel(root, abs); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
		return abs
	}
	for _, tg := range t.judged.targets {
		for _, file := range tg.files {
			if err := ctx.Err(); err != nil {
				return tools.Result{}, err
			}
			it, err := t.move(env.Sandbox, file)
			if err != nil {
				out.Failed = append(out.Failed, trashFailed{Path: name(file.abs), Why: err.Error()})
				continue
			}
			out.Trashed = append(out.Trashed, trashedFile{Path: name(file.abs), Trash: it.Path})
			moved = append(moved, trash.Moved{Abs: file.abs, Item: *it})
		}
		// The folders the files left go too, when nothing is left in them: by a call
		// that removes only an empty folder, and only the folder that was judged, so
		// a file put at its name since is never deleted.
		for _, d := range tg.dirs {
			_ = inJudgedParent(env.Sandbox, d, func(dir *os.File, base string) error {
				got, _, err := lookAt(int(dir.Fd()), base)
				if err != nil {
					return err
				}
				if !d.self.SameFolder(got) {
					return errChanged
				}
				return unix.Unlinkat(int(dir.Fd()), base, unix.AT_REMOVEDIR)
			})
		}
	}
	switch {
	case len(out.Failed) == 0:
		out.Status = StatusApplied
		out.Message = fmt.Sprintf("Moved %d %s to the Trash. The person can take them back from the Trash, or by putting this turn back.", len(out.Trashed), plural(len(out.Trashed), "file", "files"))
	case len(out.Trashed) == 0:
		out.Status = StatusRejected
		out.Message = "Nothing was moved to the Trash: every file is still where it was. " + trashFailedNote
	default:
		out.Status = "partial"
		out.Message = fmt.Sprintf("Moved %d %s to the Trash; %d couldn't go and are still where they were. ", len(out.Trashed), plural(len(out.Trashed), "file", "files"), len(out.Failed)) + trashFailedNote
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return tools.Result{}, err
	}
	return tools.Result{Output: raw, IsError: len(out.Failed) > 0, Trashed: moved}, nil
}

// errChanged is a file or folder that isn't the one judged any more.
var errChanged = errors.New("it changed after you were asked, so it was left where it is")

// nameIn is where a path from the model is: links in the folders above it resolved,
// the name itself not followed.
func nameIn(root, path string) (string, *Failure) {
	if path == "" {
		return "", fail(CodeBadPath, path, "empty path")
	}
	if strings.IndexByte(path, 0) >= 0 {
		return "", fail(CodeBadPath, "", "path contains a NUL byte")
	}
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	p = filepath.Clean(p)
	base := filepath.Base(p)
	if base == string(filepath.Separator) || base == "." || base == ".." {
		return "", fail(CodeBadPath, path, "path names no file or folder")
	}
	dir, err := realPath(filepath.Dir(p))
	if errors.Is(err, errDangling) {
		return "", fail(CodeBadPath, path, "a folder on the path is a dangling symlink")
	}
	if err != nil {
		return "", fail(CodeBadPath, path, "cannot resolve path: %v", err)
	}
	return filepath.Join(dir, base), nil
}

// inJudgedParent runs f in the folder a judged file is in, held open, checked with the
// sandbox, and the very folder that was judged, by its device and inode: a folder
// swapped since for a link, or for another folder, leads nowhere.
func inJudgedParent(sb tools.Sandbox, jf judgedFile, f func(dir *os.File, name string) error) error {
	root, err := pinParent(sb, jf.abs)
	if err != nil {
		return err
	}
	defer root.Close()
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	got, _, err := lookAt(int(d.Fd()), ".")
	if err != nil {
		return err
	}
	if !jf.parent.SameFolder(got) {
		return errChanged
	}
	return f(d, filepath.Base(jf.abs))
}

var errTooMany = errors.New("too many files")

// trashFailedNote is what the agent is told to do when a file couldn't go. Testing
// caught an agent whose Trash failed make ~/.Trash itself and mv the file into it.
const trashFailedNote = "Don't move them to the Trash another way, and never into the Trash folder yourself: tell the person which files couldn't go, and why."

// move takes one judged file to the Trash, through the folder it was judged in, as
// long as the name there is still the file judged.
func (t *TrashTool) move(sb tools.Sandbox, jf judgedFile) (*trash.Item, error) {
	var it trash.Item
	err := inJudgedParent(sb, jf, func(d *os.File, base string) error {
		got, _, err := lookAt(int(d.Fd()), base)
		if err != nil {
			return err
		}
		if !jf.self.Same(got) {
			return errChanged
		}
		it, err = t.bin.MoveSame(d, base, jf.abs, jf.self)
		return err
	})
	return &it, err
}

func trashRefused(msg string) tools.Result {
	raw, _ := json.Marshal(trashOutcome{Status: StatusRejected, Message: msg})
	return tools.Result{Output: raw, IsError: true}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// deletesALink refuses an edit's delete of a link. An edit works on what a link
// leads to, so its delete would take that file, which may be anywhere, while the
// person was asked about the link's name. The trash tool takes the link itself.
// abs is where resolve took the path, and is what the delete would take: it must
// be the name itself, with only the folders above it resolved. Comparing the one
// resolution, rather than looking at the name again, leaves no moment for a link
// to be swapped for a file between the two.
func deletesALink(root, workdir, path, abs string) *Failure {
	p := path
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, workdir, p)
	}
	p = filepath.Clean(p)
	dir, err := realPath(filepath.Dir(p))
	if err == nil && filepath.Join(dir, filepath.Base(p)) == abs {
		return nil
	}
	return fail(CodeNotRegular, path, "this is a link, and an edit doesn't delete links").
		hint("To delete the link itself, move it to the Trash with the trash command.")
}
