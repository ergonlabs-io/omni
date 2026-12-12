package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools/gosearch"
)

const (
	maxSearchLines   = 200
	maxSearchBytes   = 40_000
	maxSearchColumns = 1000
	maxSearchContext = 10
	maxSearchStderr  = 2000
	searchTimeout    = 20 * time.Second
)

// Search is the search tool, a wrapper around ripgrep, or around omni's own copy of it
// when there is no rg on PATH. Results are ordered by path, so a cut-off result is the
// same one every time.
type Search struct {
	Timeout time.Duration // default 20s
}

var _ Tool = Search{}

type searchInput struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path,omitempty"`
	Glob       string `json:"glob,omitempty"`
	Literal    bool   `json:"literal,omitempty"`
	IgnoreCase bool   `json:"ignore_case,omitempty"`
	Context    int    `json:"context,omitempty"`
	Hidden     bool   `json:"hidden,omitempty"`
	Mode       string `json:"mode,omitempty"`
}

// The modes of a search: matching lines, the files that have a match, or a count of
// matching lines per file.
const (
	modeLines = "lines"
	modeFiles = "files"
	modeCount = "count"
)

type searchOutput struct {
	Matches   string `json:"matches"`
	Truncated bool   `json:"truncated,omitempty"`
	Note      string `json:"note,omitempty"`
}

func (Search) Name() string { return "search" }

func (Search) Render(string) ToolSpec {
	return ToolSpec{
		Name:        "search",
		Description: "Search files with ripgrep: path:line:text. Skips hidden and ignored files unless hidden.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"pattern":{"type":"string","description":"Regex"},` +
			`"path":{"type":"string"},` +
			`"glob":{"type":"string"},` +
			`"literal":{"type":"boolean"},` +
			`"ignore_case":{"type":"boolean"},` +
			`"context":{"type":"integer"},` +
			`"hidden":{"type":"boolean"},` +
			`"mode":{"type":"string","enum":["lines","files","count"]}` +
			`},"required":["pattern"]}`),
	}
}

func (Search) Classify(json.RawMessage) Effect { return ReadOnly }

func (s Search) Run(ctx context.Context, call Call, env Env) (Result, error) {
	var in searchInput
	err := decode(call.Input, &in)
	info := CallInfo{Kind: event.ToolKindSearch, Title: title(in.Pattern)}
	if in.Path != "" {
		info.Locations = []event.Location{{Path: in.Path}}
	}
	return Report(call, env, info, func() (Result, error) {
		if err != nil {
			return failure("%v", err)
		}
		return s.run(ctx, in, env)
	})
}

func (s Search) run(ctx context.Context, in searchInput, env Env) (Result, error) {
	if in.Pattern == "" {
		return failure("pattern is required")
	}
	if in.Context < 0 {
		return failure("context can't be negative")
	}
	switch in.Mode {
	case "", modeLines, modeFiles, modeCount:
	default:
		return failure("mode must be lines, files or count, not %q", in.Mode)
	}
	if env.Workspace == "" {
		return Result{}, errors.New("tools: search: no workspace")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	argv, err := searchCommand(in)
	if err != nil {
		return failure("%v", err)
	}
	// rg follows the path it is given, but no link below it, so the path is what says
	// where what it finds comes from. A search only reads, so the caches count as the
	// project's for it, as they do for read.
	root := env.Workspace
	if in.Path != "" {
		if root, err = resolve(env.Workspace, in.Path); err != nil {
			return failure("%v", err)
		}
	}
	if err := MarkOutsideRead(env, "search", root); err != nil {
		return TaintFailed(err)
	}

	cmd, err := confine(env, Command{Argv: argv, Env: commandEnv(false), Dir: env.Workspace})
	if err != nil {
		return failure("sandbox refused the command: %v", err)
	}
	out := newHeadLines(maxSearchLines, maxSearchBytes)
	stderr := newCapture(maxSearchStderr, "")
	p, err := startProcess(spawn{Command: cmd, Stdout: out, Stderr: stderr})
	if err != nil {
		return failure("start search: %v", err)
	}

	limit := s.Timeout
	if limit == 0 {
		limit = searchTimeout
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	var timedOut bool
	select {
	case <-p.done:
	case <-out.full:
		p.stop(0)
	case <-timer.C:
		timedOut = true
		p.stop(0)
	case <-ctx.Done():
		p.stop(0)
		text := out.text(in)
		if err := markSearchDownloads(env, in, text); err != nil {
			return TaintFailed(err)
		}
		matches, _ := render(text, in, env.Secrets)
		res, err := success(searchOutput{Matches: matches, Truncated: true, Note: "cancelled"})
		if err != nil {
			return res, err
		}
		return res, ctx.Err()
	}

	text := out.text(in)
	if err := markSearchDownloads(env, in, text); err != nil {
		return TaintFailed(err)
	}
	matches, redacted := render(text, in, env.Secrets)
	result := searchOutput{Matches: matches}
	code := p.exit().Code
	warnings := strings.TrimSpace(stderr.snapshot().text)
	switch {
	case out.isFull():
		result.Truncated = true
		result.Note = fmt.Sprintf("stopped at the limit of %d lines or %s; more matches exist. "+
			"Narrow the pattern, path or glob.", maxSearchLines, plural(maxSearchBytes, "byte"))
	case timedOut:
		result.Truncated = true
		result.Note = fmt.Sprintf("stopped after %s; these are the matches found so far. "+
			"Narrow the path or glob.", limit)
	case code == 1 && warnings == "":
		result.Note = "no matches"
		if !in.Hidden {
			result.Note += " (hidden and git-ignored files are skipped; hidden=true includes dotfiles, " +
				"and naming an ignored file as the path searches it)"
		}
	case code != 0 && result.Matches == "" && warnings == "":
		return failure("search failed with exit code %d", code)
	case code != 0 && result.Matches == "":
		return failure("%s", withHint(warnings, env))
	case warnings != "":
		result.Note = withHint(warnings, env)
	}
	if redacted {
		result.Note = strings.TrimPrefix(result.Note+"; "+RedactedNote, "; ")
	}
	return success(result)
}

// markSearchDownloads marks the session, before the model sees the matches, when a
// line of a file with a download mark is among them, as read does for such a file. A
// list of files or of counts shows no file's content, so it doesn't taint. Each file
// is asked once, as it is opened now: one that can't be opened or asked, gone or
// renamed since, counts as marked, as its lines are in the matches all the same, and
// so does a line that can't be read as a match's.
//
// The search read the file before this opens it, so a file swapped in under its name
// in between is the one asked about. Nothing the session's model has said could have
// done that before the model saw a marked file's lines.
func markSearchDownloads(env Env, in searchInput, text string) error {
	if in.Mode == modeFiles || in.Mode == modeCount {
		return nil
	}
	taint := func() error { return MarkTaint(env, TaintDownloaded("search")) }
	seen := map[string]bool{}
	var separators []string // the -- lines since the last match's
	for line := range strings.Lines(text) {
		name, _, ok := strings.Cut(line, "\x00")
		if !ok {
			// Only a -- between groups has no path. Anything else is part of a name
			// with a line break in it, which can't be told from here.
			if strings.TrimSuffix(line, "\n") != "--" {
				return taint()
			}
			separators = append(separators, line)
			continue
		}
		// A -- before a match's line can be the start of its file's name, one with a
		// line break after the --. Each such name is asked about too: if it is there,
		// it is the file whose lines these are.
		for i := range separators {
			candidate := strings.Join(separators[i:], "") + name
			if seen[candidate] {
				continue
			}
			seen[candidate] = true
			path, err := resolve(env.Workspace, candidate)
			if err != nil {
				return taint()
			}
			marked, err := downloadmark.Path(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue // no file has that name, so the -- was a separator
			}
			if err != nil || marked {
				return taint()
			}
		}
		separators = separators[:0]
		if seen[name] {
			continue
		}
		seen[name] = true
		path, err := resolve(env.Workspace, name)
		if err != nil {
			return taint()
		}
		if marked, err := downloadmark.Path(path); err != nil || marked {
			return taint()
		}
	}
	return nil
}

// render turns what the search printed into the result's matches. Only lines of
// matched text can hold a secret; a list of files or counts is paths and numbers.
func render(text string, in searchInput, known *Secrets) (string, bool) {
	switch in.Mode {
	case modeFiles:
		return text, false
	case modeCount:
		return strings.ReplaceAll(text, "\x00", ":"), false
	}
	return redactMatches(text, known)
}

// searchLineCut is what ripgrep ends a line with when it cuts one short.
var searchLineCut = regexp.MustCompile(` \[\.\.\. (?:\d+ more match(?:es)?|omitted end of long line)\]$`)

// redactMatches takes secrets out of ripgrep's output, where a NUL ends each path. No
// model edits from a match, so every pattern applies. Each file gets a redactor of its
// own, as a private key that starts in one has nothing to do with the next.
func redactMatches(text string, known *Secrets) (string, bool) {
	known = known.current()
	var b strings.Builder
	var r *redactor
	var file string
	hidden := false
	for _, line := range strings.SplitAfter(text, "\n") {
		path, rest, ok := strings.Cut(line, "\x00")
		if !ok {
			b.WriteString(line) // a -- between groups, or the end of the text
			continue
		}
		if r == nil || path != file {
			r, file = known.output(), path
		}
		// The line number ends in : for a match, and - for a line around one.
		head := strings.IndexFunc(rest, func(c rune) bool { return c < '0' || c > '9' }) + 1
		body := strings.TrimSuffix(rest[head:], "\n")
		marker := ""
		if at := searchLineCut.FindStringIndex(body); at != nil {
			body, marker = known.dropPartial(body[:at[0]]), body[at[0]:]
		}
		shown := r.fileLine(body)
		hidden = hidden || shown != body
		b.WriteString(path + rest[head-1:head] + rest[:head] + shown + marker + "\n")
	}
	return b.String(), hidden
}

// withHint adds what the sandbox has to say about ripgrep's complaints.
func withHint(warnings string, env Env) string {
	if hint := env.Sandbox.Explain(warnings); hint != "" {
		return warnings + "\n" + hint
	}
	return warnings
}

// searchCommand is what to run: rg if the machine has it, else this program with
// gosearch.Arg, which takes the same flags. Either way it is one command for the sandbox
// to confine, and --no-config is in it.
func searchCommand(in searchInput) ([]string, error) {
	if rg, err := exec.LookPath("rg"); err == nil {
		return searchArgv(rg, in), nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("search: no rg on PATH, and omni can't find itself to run its own: %v", err)
	}
	argv := searchArgv(self, in)
	return append([]string{argv[0], gosearch.Arg}, argv[1:]...), nil
}

// searchArgv builds the ripgrep command line. --no-config matters: a user's
// ripgrep config applies to every run, and --pre in one would run a program
// on every file searched. Pattern and path go where rg can't take them for
// flags.
func searchArgv(rg string, in searchInput) []string {
	argv := []string{rg,
		"--no-config",
		"--color=never",
		"--no-heading",
		"--with-filename",
		"--line-number",
		"--sort=path",
		"--max-columns=" + strconv.Itoa(maxSearchColumns),
		"--max-columns-preview",
	}
	switch in.Mode {
	case modeFiles:
		// One path a line, ended by a newline: with --null it would end in a NUL.
		argv = append(argv, "--files-with-matches")
	case modeCount:
		argv = append(argv, "--null", "--count")
	default:
		argv = append(argv, "--null")
	}
	if in.Literal {
		argv = append(argv, "--fixed-strings")
	}
	if in.IgnoreCase {
		argv = append(argv, "--ignore-case")
	}
	if in.Context > 0 && (in.Mode == "" || in.Mode == modeLines) {
		argv = append(argv, "--context="+strconv.Itoa(min(in.Context, maxSearchContext)))
	}
	if in.Glob != "" {
		argv = append(argv, "--glob="+in.Glob)
	}
	if in.Hidden {
		// Last, so that no glob of the model's brings the repository's own files back:
		// the last glob that matches wins.
		argv = append(argv, "--hidden", "--glob=!.git")
	}
	// Always name a path: with none, rg decides between the working directory
	// and stdin by looking at what stdin is.
	path := in.Path
	if path == "" {
		path = "."
	}
	return append(argv, "--regexp="+in.Pattern, "--", path)
}

// headLines keeps the start of a stream and signals when there is more than
// it will keep, so the producer can be stopped rather than left to run.
type headLines struct {
	maxLines, maxBytes int

	full chan struct{}
	once sync.Once

	mu    sync.Mutex
	buf   []byte
	lines int
}

func newHeadLines(maxLines, maxBytes int) *headLines {
	return &headLines{maxLines: maxLines, maxBytes: maxBytes, full: make(chan struct{})}
}

func (h *headLines) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	total := len(p)
	for len(p) > 0 {
		if h.lines == h.maxLines || len(h.buf) == h.maxBytes {
			h.once.Do(func() { close(h.full) })
			break
		}
		line := p
		if i := bytes.IndexByte(p, '\n'); i >= 0 {
			line = p[:i+1]
			h.lines++
		}
		line = line[:min(len(line), h.maxBytes-len(h.buf))]
		h.buf = append(h.buf, line...)
		p = p[len(line):]
	}
	return total, nil
}

func (h *headLines) isFull() bool {
	select {
	case <-h.full:
		return true
	default:
		return false
	}
}

// text is what was kept, ending on a whole line. With no path given, rg was
// told to search ".", and the prefix that adds to every path is noise.
func (h *headLines) text(in searchInput) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := h.buf
	if i := bytes.LastIndexByte(kept, '\n'); i >= 0 {
		kept = kept[:i+1]
	}
	text := strings.ToValidUTF8(string(kept), "\uFFFD")
	if in.Path == "" {
		text = strings.TrimPrefix(strings.ReplaceAll(text, "\n./", "\n"), "./")
	}
	return text
}
