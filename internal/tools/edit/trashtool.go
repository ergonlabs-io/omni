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
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// TrashTool moves files and folders to the person's Trash: the way the agent
// deletes the person's files, by a bash "trash" command (tools.InterceptTrash), so they can take them back from the Trash as well as
// by putting the turn back. It reaches files as the edit tool does, through the
// session's sandbox and folders held open one name at a time.
type TrashTool struct {
	bin *trash.Trash
}

var _ tools.Tool = (*TrashTool)(nil)

// NewTrash returns the trash tool. A nil bin has no Trash, and every call says so.
func NewTrash(bin *trash.Trash) *TrashTool { return &TrashTool{bin: bin} }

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
		return t.run(ctx, call.Input, env)
	})
}

func (t *TrashTool) run(ctx context.Context, input json.RawMessage, env tools.Env) (tools.Result, error) {
	var in trashInput
	if err := json.Unmarshal(input, &in); err != nil || len(in.Paths) == 0 {
		return trashRefused("Send {\"paths\": [...]}, the files or folders to move to the Trash."), nil
	}
	if t.bin == nil {
		return trashRefused("There is no Trash here, so nothing was deleted."), nil
	}
	if env.Sandbox == nil {
		return tools.Result{}, errNoSandbox
	}
	if !filepath.IsAbs(env.Workspace) {
		return trashRefused("The working folder isn't an absolute path, so nothing was deleted."), nil
	}
	root, err := realPath(env.Workspace)
	if err != nil {
		return trashRefused(fmt.Sprintf("The working folder can't be used: %v", err)), nil
	}

	// Every path is looked at, and every file found, before anything moves, so a
	// call that names something it may not touch, or too much, takes nothing.
	type target struct {
		abs, rel string
		files    []string // a folder's files, deepest first; the path itself for a file
		dirs     []string // a folder's folders, deepest first
	}
	var targets []target
	count := 0
	for _, p := range in.Paths {
		// The name is what goes, never what a link leads to: the person was asked
		// about the name, and a link may lead anywhere.
		abs, rel, f := resolveName(env.Sandbox, root, p)
		if f != nil {
			return trashRefused(fmt.Sprintf("%s: %s. Nothing was moved to the Trash.", p, f.Message)), nil
		}
		st, err := os.Lstat(abs)
		if err != nil {
			return trashRefused(fmt.Sprintf("%s: %v. Nothing was moved to the Trash.", rel, err)), nil
		}
		tg := target{abs: abs, rel: rel}
		if !st.IsDir() {
			tg.files = []string{abs}
		} else {
			err := filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
				switch {
				case err != nil:
					return err
				case d.IsDir():
					tg.dirs = append(tg.dirs, p)
				default:
					tg.files = append(tg.files, p)
					if count+len(tg.files) > maxTrashFiles {
						return errTooMany
					}
				}
				return nil
			})
			if errors.Is(err, errTooMany) {
				return trashRefused(fmt.Sprintf("That is more than %d files, so nothing was moved to the Trash. Send fewer at a time.", maxTrashFiles)), nil
			}
			if err != nil {
				return trashRefused(fmt.Sprintf("%s: %v. Nothing was moved to the Trash.", rel, err)), nil
			}
			slices.Reverse(tg.dirs)
		}
		count += len(tg.files)
		targets = append(targets, tg)
	}

	var out trashOutcome
	name := func(abs string) string {
		if r, err := filepath.Rel(root, abs); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
		return abs
	}
	for _, tg := range targets {
		for _, file := range tg.files {
			if err := ctx.Err(); err != nil {
				return tools.Result{}, err
			}
			it, err := t.move(env.Sandbox, file)
			if err != nil {
				out.Failed = append(out.Failed, trashFailed{Path: name(file), Why: err.Error()})
				continue
			}
			out.Trashed = append(out.Trashed, trashedFile{Path: name(file), Trash: it.Path})
		}
		// The folders the files left go too, when nothing is left in them.
		for _, d := range tg.dirs {
			dir, err := pinParent(env.Sandbox, d)
			if err != nil {
				continue
			}
			_ = dir.Remove(filepath.Base(d))
			dir.Close()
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
	return tools.Result{Output: raw, IsError: len(out.Failed) > 0}, nil
}

var errTooMany = errors.New("too many files")

// trashFailedNote is what the agent is told to do when a file couldn't go. Testing
// caught an agent whose Trash failed make ~/.Trash itself and mv the file into it.
const trashFailedNote = "Don't move them to the Trash another way, and never into the Trash folder yourself: tell the person which files couldn't go, and why."

// move takes one file to the Trash through its folder, held open and checked with
// the sandbox, so a link swapped in on the way leads nowhere it may not go.
func (t *TrashTool) move(sb tools.Sandbox, abs string) (*trash.Item, error) {
	dir, err := pinParent(sb, abs)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return withDir(dir, func(d *os.File) (*trash.Item, error) {
		it, err := t.bin.Move(d, filepath.Base(abs), abs)
		return &it, err
	})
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
