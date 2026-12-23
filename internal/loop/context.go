package loop

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// maxInstructionBytes is what project instructions may take up, together. They
// sit in the tail, so they don't count against the prefix, but they are sent with
// every request.
const maxInstructionBytes = 32 << 10

// noInstructions is what the model is told when a file it was given has gone.
const noInstructions = "This project has no instruction files any more."

// instructionFiles are looked for in each directory, and the first one found
// counts. Most projects that have both keep them the same.
var instructionFiles = []string{"AGENTS.md", "CLAUDE.md"}

// noCheck drops the documents note's ask for a second way to the figures, for an
// eval that measures what that sentence does (see [Config.NoCheckNote]).
func environment(workspace, date, scratch string, documents, noCheck bool) string {
	env := fmt.Sprintf("Date: %s\nWorking directory: %s\nPlatform: %s/%s", date, workspace, runtime.GOOS, runtime.GOARCH)
	if scratch != "" {
		env += "\n" + fmt.Sprintf(scratchNote, scratch)
	}
	env += "\n" + trashNote + "\n" + putBackNote + "\n" + photosNote
	switch {
	case documents && noCheck:
		env += "\n" + documentsToolsNote
	case documents:
		env += "\n" + documentsNote
	}
	return env
}

// scratchNote names the session's scratch folder. Testing caught models leaving what
// they unpacked, rendered or copied in the person's folder, and asking to leave the
// sandbox to write to /tmp, which it refuses: running outside it taints the session,
// and a tainted session's next request for access stops it.
const scratchNote = "Scratch folder: %s (TMPDIR in bash). Put temporary files there, such as scripts, unpacked or rendered documents, working copies and intermediate versions, " +
	"not in the working directory or /tmp. It is kept for this session's later turns. The working directory is the person's: only finished files they asked for go in it."

// trashNote is how the model deletes the person's files. It sits in the tail, as
// documentsNote does, so it costs the frozen prefix nothing. A file removed with rm
// never reaches the person's Trash, where they would look for it, and a deletion
// isn't permanent while its turn can be put back.
const trashNote = "To delete the person's files, run `trash <paths>` in bash as a call of its own, with nothing before or after it: they go to the person's Trash, and the person is asked first. " +
	"Never create, read or write in the Trash folder (~/.Trash) or move files into it yourself; if trash fails, tell the person. " +
	"Use rm only for files you made yourself in the scratch folder. Every turn can be put back, so never call a deletion permanent."

// putBackNote is what the model does when asked in words to undo a turn. Without it
// models put files back by hand with mv and cp, which misses what the turn made,
// leaves the turn's own record saying it is still done, and can't itself be undone.
// The put back is the person's: the model never runs omni's own commands for it.
const putBackNote = "If the person asks you to undo or put back what you did, don't redo it by hand: tell them to press \"Put back what this turn changed\" under that turn's changes. " +
	"It moves files back, takes away what the turn made, and can itself be undone. Never run omni revert or omni session from bash."

// photosNote keeps the model from installing exiftool or PIL to sort photos: read
// already gives a picture's date taken, camera and place from the file.
const photosNote = "To sort photos by date, read each one: read gives the date taken from the picture itself. Don't install or run exiftool, PIL or similar."

// documentsNote steers the model to `omni doc` for Office files. It sits in the
// tail with the environment, so it costs the frozen prefix nothing, and it is
// there only for a session whose commands can reach `omni doc`. Testing caught the
// python libraries dropping comments, tables and protections, and leaving every
// formula's cached value empty; naming them primed models to try them, so the note
// names none and says that what omni doc can't do is not to be done another way. Edits
// read from files through $(...) can't be previewed, so in a session that read outside
// content they ran where nothing in the person's folder can be written, and a model then
// asked for full access to save them; given in the command itself, the change is shown
// and saved. A table too big for the dialog went through scratch files, each of them asked
// about, so the note says beforehand what fits, and how to write an apostrophe without a
// file. A model was also seen spending a whole ask on turning straight apostrophes
// into curly ones. It also asks for a second way to the figures: testing
// caught a model leave a not-yet-due invoice out of an aging, call the workbook ready
// and be wrong by its amount, which a total of the open invoices would have shown.
const documentsNote = documentsToolsNote + " " + documentsCheckNote

const (
	documentsToolsNote = "Office files (.docx, .xlsx, .pptx) and PDFs: work on them only with `omni doc` in bash. " +
		"Before the first call on a kind of file, run `omni doc help word`, `deck`, `workbook` or `pdf`: it lists every edit that kind takes. " +
		"Start a new workbook or Word file with `omni doc new <file>`. " +
		"The person may be asked about each `omni doc edit` of their file, so put all of a change in one edit: a whole table is one set over its range, never an edit per row. " +
		"Once this session has read something from outside, such as a web page, they are asked about every edit, and only about what fits a dialog: about 40 cells of short text, or 3 rows of a wide table with long notes. Set a bigger table in blocks of whole rows then, straight into the workbook, never through scratch files. " +
		"Give each edit in the command itself, as --edit '<json>' in single quotes, with a straight apostrophe in its text written as \\u0027; never through $(...), a variable such as $TMPDIR or a pipe: omni shows the person exactly the change it can read from the command, and can't save one it can't. " +
		"Write text in its final form the first time: never spend an edit only on punctuation or quote marks. " +
		"If `omni doc` can't do something, that is the answer: tell the person what couldn't be done and stop. " +
		"Don't reach for python libraries, other programs or hand-built files; they damage documents."
	documentsCheckNote = "Before saying a workbook or report is done, check the figures you produced against the source data, worked out a second way, " +
		"such as a total against the sum of what it summarizes, and say what you checked."
)

type instructions struct {
	text      string
	truncated bool
}

// loadInstructions gathers instruction files from the top of the repository down
// to the workspace, so the nearest speaks last. Outside a repository that is just
// the workspace. A file can be a symlink, but only to somewhere inside that range:
// otherwise a cloned repository could have omni send ~/.ssh to a model provider.
// allowed is the sandbox's read check, since this reads from the daemon, where no
// sandbox reaches.
func loadInstructions(workspace string, allowed func(path string) error) (instructions, error) {
	dirs, root, err := projectDirs(workspace)
	if err != nil {
		return instructions{}, err
	}

	var out instructions
	left := maxInstructionBytes
	for _, dir := range dirs {
		name, data, cut, err := readInstructions(dir, root, left, allowed)
		if err != nil {
			return instructions{}, err
		}
		if name == "" {
			continue
		}
		out.truncated = out.truncated || cut
		left -= len(data)
		rel, err := filepath.Rel(root, filepath.Join(dir, name))
		if err != nil {
			rel = name
		}
		body := strings.TrimSpace(string(data))
		if cut {
			// The model would otherwise follow half a file as if it were whole.
			marker := fmt.Sprintf("[cut here at the %d KB limit: read %s with the read tool for the rest]", maxInstructionBytes>>10, rel)
			body = strings.TrimSpace(body + "\n\n" + marker)
		}
		out.text += fmt.Sprintf("Project instructions from %s:\n\n%s\n\n", rel, body)
	}
	out.text = strings.TrimSpace(out.text)
	return out, nil
}

// projectDirs is the directories a project's own files are read from, from the top
// of the repository down to the workspace, and that top. Outside a repository that
// is just the workspace.
func projectDirs(workspace string) ([]string, string, error) {
	root, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return nil, "", err
	}
	dirs := []string{root}
	if top, ok := repositoryRoot(root); ok {
		dirs = nil
		for dir := root; ; dir = filepath.Dir(dir) {
			dirs = append(dirs, dir)
			if dir == top {
				break
			}
		}
		root = top
		slices.Reverse(dirs)
	}
	return dirs, root, nil
}

// repositoryRoot walks up from dir to the nearest .git.
func repositoryRoot(dir string) (string, bool) {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// readInstructions reads dir's instruction file, up to limit bytes and on a line
// boundary. name is empty if there isn't one it can use.
func readInstructions(dir, root string, limit int, allowed func(path string) error) (name string, data []byte, cut bool, err error) {
	for _, candidate := range instructionFiles {
		path := filepath.Join(dir, candidate)
		real, err := filepath.EvalSymlinks(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, false, err
		}
		if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
			continue
		}
		if allowed(real) != nil {
			continue
		}
		info, err := os.Stat(real)
		if err != nil {
			return "", nil, false, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(real)
		if err != nil {
			return "", nil, false, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
		if err != nil {
			return "", nil, false, err
		}
		if len(data) <= limit {
			return candidate, data, false, nil
		}
		data = data[:limit]
		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			data = data[:i+1]
		}
		return candidate, data, true, nil
	}
	return "", nil, false, nil
}
