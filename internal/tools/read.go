package tools

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	defaultReadLines = 1000
	maxReadBytes     = 100_000 // about 25k tokens
	maxReadLineBytes = 2000
	// maxAnchoredLineBytes bounds a line read whole so that it can be hashed for an
	// anchor, though only maxReadLineBytes of it are shown. A longer one has none.
	maxAnchoredLineBytes = 16 << 20
	maxListedEntries     = 200
	binarySniffBytes     = 8192
	maxObservedBytes     = 64 << 20
)

// Read is the read tool: lines of a file, numbered, in pages. What it leaves
// out it says, so the model always knows what it hasn't seen. Text goes through
// Secrets.FileLines, which leaves code as it is, because a model edits what it reads.
type Read struct {
	// Observer, if set, hears about every file read successfully.
	Observer ReadObserver
	// Label, if set, replaces a line's number and tab, for a model that edits by
	// anchors. It gets a whole line, so a line cut short keeps its number.
	Label func(n int, line []byte) string
}

// ReadObserver learns the whole of a file the model read, even if it was
// shown only a range. The lines shown come from the same data, so a file
// changing underneath can't make the two disagree. A file over 64 MiB isn't
// held in memory for this, and isn't observed.
type ReadObserver interface {
	Observe(path string, data []byte)
}

var _ Tool = Read{}

type readInput struct {
	Path   string `json:"path"`
	Offset int    `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type readOutput struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	StartLine  int    `json:"startLine"`
	EndLine    int    `json:"endLine"`
	TotalLines *int   `json:"totalLines,omitempty"` // once the end was reached
	NextOffset int    `json:"nextOffset,omitempty"`
	Note       string `json:"note,omitempty"`
}

func (Read) Name() string { return "read" }

func (Read) Render(string) ToolSpec {
	return ToolSpec{
		Name:        "read",
		Description: "Read text as numbered lines. A picture is shown or described.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"path":{"type":"string"},` +
			`"offset":{"type":"integer","description":"First line, from 1"},` +
			`"limit":{"type":"integer","description":"Default 1000"}` +
			`},"required":["path"]}`),
	}
}

func (Read) Classify(json.RawMessage) Effect { return ReadOnly }

func (r Read) Run(ctx context.Context, call Call, env Env) (Result, error) {
	var in readInput
	err := decode(call.Input, &in)
	info := CallInfo{Kind: event.ToolKindRead, Title: in.Path}
	if err == nil && in.Path != "" {
		info.Locations = []event.Location{{Path: in.Path, Line: in.Offset}}
	}
	return Report(call, env, info, func() (Result, error) {
		if err != nil {
			return failure("%v", err)
		}
		return r.run(ctx, in, env)
	})
}

func (r Read) run(ctx context.Context, in readInput, env Env) (Result, error) {
	if in.Path == "" {
		return failure("path is required")
	}
	if in.Offset < 0 || in.Limit < 0 {
		return failure("offset and limit can't be negative")
	}
	path, err := resolve(env.Workspace, in.Path)
	if err != nil {
		return failure("%v", err)
	}
	if env.Sandbox == nil {
		return Result{}, errNoSandbox
	}
	if err := env.Sandbox.CheckRead(path); err != nil {
		return failure("%v", err)
	}
	offset := max(in.Offset, 1)
	limit := in.Limit
	if limit == 0 {
		limit = defaultReadLines
	}

	f, info, err := openForRead(path)
	if err != nil {
		return failure("%v", err)
	}
	defer f.Close()
	at, err := checkOpened(env.Sandbox, path, f)
	if err != nil {
		return failure("%v", err)
	}
	if info.IsDir() {
		return listDirectory(in.Path, at, f, env)
	}
	if !info.Mode().IsRegular() {
		return failure("%s is not a regular file", path)
	}
	size := info.Size()
	// A file from outside the project isn't the person's, so it taints, before any of
	// it is read, unless it is a toolchain's or a dependency's. Asked of where the
	// open file is, so it is about the file in hand.
	if err := MarkOutsideRead(env, "read", at); err != nil {
		return TaintFailed(err)
	}
	// So does a file a browser or a mail client saved, wherever it is, whatever its
	// type: a downloaded bank statement is outside content.
	if err := MarkDownloaded(env, "read", f); err != nil {
		return TaintFailed(err)
	}

	var src io.Reader = f
	var whole []byte
	observed := false
	if r.Observer != nil && size <= maxObservedBytes {
		whole, err = io.ReadAll(io.LimitReader(f, maxObservedBytes+1))
		if err != nil {
			return failure("read %s: %v", in.Path, err)
		}
		// Past the limit it grew after the size was taken, so it is streamed
		// like any other big file.
		observed = len(whole) <= maxObservedBytes
		src = io.MultiReader(bytes.NewReader(whole), f)
	}

	br := bufio.NewReaderSize(src, 64<<10)
	sniff, err := br.Peek(binarySniffBytes)
	if err != nil && !errors.Is(err, io.EOF) {
		return failure("read %s: %v", in.Path, err)
	}
	if format := PictureFormat(sniff); format != "" {
		return readPicture(br, f, info, at, in.Path, format, env)
	}
	if bytes.IndexByte(sniff, 0) >= 0 {
		return failure("%s is a binary file (%s)", in.Path, plural(size, "byte"))
	}

	out := readOutput{Path: in.Path, StartLine: offset}
	var content strings.Builder
	var buf []byte
	var cutLines int
	var hidden bool
	known := env.Secrets.current()
	// The name it was asked by and the file in hand both decide how strictly its
	// lines are hidden: a link can give a secrets file a harmless name.
	hide := known.FileLines(path, at)
	lineNo := 0
	lineLimit := maxReadLineBytes
	if r.Label != nil {
		lineLimit = maxAnchoredLineBytes
	}
	for {
		// Every line is scanned, even those before offset, and a slow disk
		// or a huge file must not outlive the call.
		if lineNo%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
		}
		line, cut, err := nextLine(ctx, br, buf, lineLimit)
		buf = line[:0]
		if errors.Is(err, io.EOF) && len(line) == 0 && cut == 0 {
			break
		}
		if err != nil && !errors.Is(err, io.EOF) {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			return failure("read %s: %v", in.Path, err)
		}
		lineNo++
		// The label is of the line itself, which is what an edit is checked against, so
		// it is made before a long line is cut for showing. A line too long to have been
		// read whole (cut > 0 here) has none.
		label := ""
		if r.Label != nil && cut == 0 && lineNo >= offset {
			label = r.Label(lineNo, line)
		}
		if len(line) > maxReadLineBytes {
			cut += int64(len(line) - maxReadLineBytes)
			line = line[:maxReadLineBytes]
		}
		// Lines before offset go through too: one of them can start a private key.
		kept := string(line)
		if cut > 0 {
			kept = known.dropPartial(kept)
		}
		shown := hide(kept)
		if lineNo >= offset {
			if lineNo-offset >= limit || content.Len() >= maxReadBytes {
				out.NextOffset = lineNo
				break
			}
			hidden = hidden || shown != kept
			prefix := strconv.Itoa(lineNo) + "\t"
			if label != "" {
				prefix = label
			}
			writeLine(&content, prefix, []byte(shown), cut+int64(len(line)-len(kept)))
			if cut > 0 {
				cutLines++
			}
			out.EndLine = lineNo
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}

	if offset > 1 && lineNo < offset {
		return failure("offset %d is past the end of %s (%s)", offset, in.Path, plural(int64(lineNo), "line"))
	}
	if out.NextOffset == 0 {
		total := lineNo
		out.TotalLines = &total
	} else {
		out.Note = fmt.Sprintf("more of the file follows (%s in all); continue with offset=%d",
			plural(size, "byte"), out.NextOffset)
	}
	if cutLines > 0 {
		out.Note = strings.TrimPrefix(out.Note+fmt.Sprintf(
			"; %s cut at %d bytes, marked in the content", plural(int64(cutLines), "long line"), maxReadLineBytes), "; ")
	}
	if hidden {
		out.Note = strings.TrimPrefix(out.Note+"; "+RedactedNote, "; ")
	}
	out.Content = strings.ToValidUTF8(content.String(), "\uFFFD")
	if !observed {
		return success(out)
	}
	r.Observer.Observe(path, whole)
	res, err := success(out)
	res.Seen = &event.FileSeen{Path: path, Hash: FileHash(whole)}
	return res, err
}

// FileHash names file content the way the log does.
func FileHash(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// cantSee is what a model that can't be shown pictures is told with one's facts.
const cantSee = "This model can't look at pictures. These are facts from the file, not what is in the picture: " +
	"don't guess what it shows or look for another way to see it, and if the task needs that, say you can't."

// readPicture shows the model a picture, which has no lines to number, along with
// what the file says of itself, which the picture as sent no longer does. A model
// that can't be shown it, and a picture that can't be, get the facts alone.
func readPicture(src io.Reader, f *os.File, info os.FileInfo, at, path, format string, env Env) (Result, error) {
	why := cantSee
	var shown []event.Image
	if env.Images != nil {
		data, err := io.ReadAll(io.LimitReader(src, MaxSourceImageBytes+1))
		if err != nil {
			return failure("read %s: %v", path, err)
		}
		img, err := env.Images.Keep(data)
		if err == nil {
			shown = []event.Image{img}
			why = fmt.Sprintf("an image, shown below: a copy of %s, scaled down if the picture is large. The facts are from the file.", plural(img.Size, "byte"))
		} else {
			why = fmt.Sprintf("This picture can't be shown to you: %v. These are facts from the file, not what is in it.", err)
		}
	}

	p := readPhoto(f, info.Size(), format)
	// What a file says of itself is text anyone could have put there, so it is hidden
	// from as its lines would be.
	hide := env.Secrets.current().FileLines(path, at)
	lines := []string{"format: " + format, "file size: " + plural(info.Size(), "byte")}
	if p.Width > 0 && p.Height > 0 {
		lines = append(lines, fmt.Sprintf("pixels: %d x %d", p.Width, p.Height))
	}
	taken := cmp.Or(p.Taken, "not recorded in the file")
	lines = append(lines, "date taken: "+taken, "file last changed: "+info.ModTime().Format(time.DateTime))
	if p.Camera != "" {
		lines = append(lines, "camera: "+hide(p.Camera))
	}
	if p.Placed {
		lines = append(lines, fmt.Sprintf("place (latitude, longitude): %.5f, %.5f", p.Lat, p.Lon))
	}
	total := len(lines)
	res, err := success(readOutput{Path: path, Content: strings.Join(lines, "\n") + "\n", StartLine: 1, EndLine: total, TotalLines: &total, Note: why})
	res.Images = shown
	return res, err
}

func writeLine(w *strings.Builder, prefix string, line []byte, cut int64) {
	w.WriteString(prefix)
	if cut > 0 {
		kept := cutRune(string(line))
		w.WriteString(kept)
		fmt.Fprintf(w, " [... line cut, %s more ...]", plural(cut+int64(len(line)-len(kept)), "byte"))
	} else {
		w.Write(line)
	}
	w.WriteByte('\n')
}

// nextLine returns one line without its newline, keeping at most limit bytes
// in buf and counting the rest in cut, so a file that is one huge line stays
// small in memory. err is io.EOF if the input ended, possibly with a last
// line that had no newline. One line can be the whole file, so ctx is checked
// inside it too.
func nextLine(ctx context.Context, br *bufio.Reader, buf []byte, limit int) (line []byte, cut int64, err error) {
	line = buf[:0]
	for {
		frag, err := br.ReadSlice('\n')
		if len(frag) > 0 && frag[len(frag)-1] == '\n' {
			frag = frag[:len(frag)-1]
		}
		n := min(limit-len(line), len(frag))
		line = append(line, frag[:n]...)
		cut += int64(len(frag) - n)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, cut, err
		}
		if err := ctx.Err(); err != nil {
			return line, cut, err
		}
	}
}

// openForRead opens path for reading, a file or a directory. Opening without
// blocking matters: a plain open of a FIFO hangs until a writer turns up. What
// it is comes from the open handle, so it is the thing in hand.
func openForRead(path string) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// openRegular opens path for reading, and refuses anything but a regular
// file, since reading a device may never end.
func openRegular(path string) (*os.File, int64, error) {
	f, info, err := openForRead(path)
	if err != nil {
		return nil, 0, err
	}
	switch {
	case info.IsDir():
		f.Close()
		return nil, 0, fmt.Errorf("%s is a directory", path)
	case !info.Mode().IsRegular():
		f.Close()
		return nil, 0, fmt.Errorf("%s is not a regular file", path)
	}
	return f, info.Size(), nil
}

// checkOpened asks the sandbox about a file that is now open, by where the
// system says the open file is, and returns that path. Asking of the path it was
// opened by, before or after, leaves a moment for a command to flip a link under
// it: a check that sees a harmless file then would pass the secret in hand.
func checkOpened(sb Sandbox, path string, f *os.File) (string, error) {
	at, err := OpenedPath(f)
	if err != nil {
		return "", fmt.Errorf("%s: can't tell where the opened file is: %w", path, err)
	}
	if err := sb.CheckRead(at); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Moved or replaced since it was opened: say which file, not a bare ENOENT.
			return "", fmt.Errorf("%s changed while it was being opened", path)
		}
		return "", err
	}
	return at, nil
}

// resolve makes a path from a tool call absolute. Whether it may be touched
// is for the sandbox and policy to say, not the path's spelling.
func resolve(workspace, path string) (string, error) {
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	if workspace == "" {
		return "", fmt.Errorf("relative path %q with no workspace", path)
	}
	return filepath.Join(workspace, path), nil
}

// listDirectory answers a read of a directory with its entries, one name a line,
// directories ending in /, in name order. Models read directories as often as they
// list them, and the answer is one call instead of a failure and a second. It is
// said to be a listing, not file contents, in the note, and a cut one says how many
// there are. The directory is held to the same checks as a file: the sandbox's
// answer is taken already, of the open directory dir, which is at path, and one
// outside the project taints as a file there would. The entries are read from dir
// itself, not looked up by path again.
func listDirectory(shown, path string, dir *os.File, env Env) (Result, error) {
	if err := MarkOutsideRead(env, "read", path); err != nil {
		return TaintFailed(err)
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return failure("read %s: %v", shown, err)
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	var content strings.Builder
	for i, e := range entries {
		if i == maxListedEntries {
			break
		}
		content.WriteString(strings.ToValidUTF8(e.Name(), "�"))
		if e.IsDir() {
			content.WriteByte('/')
		}
		content.WriteByte('\n')
	}
	shownCount := min(len(entries), maxListedEntries)
	out := readOutput{Path: shown, Content: content.String(), StartLine: 1, EndLine: shownCount}
	total := shownCount
	out.TotalLines = &total
	out.Note = fmt.Sprintf("a directory listing (%d entries), not file contents; directories end in /", len(entries))
	if len(entries) > shownCount {
		out.TotalLines = nil
		out.Note = fmt.Sprintf("a directory listing, cut at %d of %d entries; list the rest with bash (ls)",
			maxListedEntries, len(entries))
	}
	return success(out)
}
