package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	maxSearchLines   = 200
	maxSearchBytes   = 40_000
	maxSearchColumns = 1000
	maxSearchContext = 10
	maxSearchStderr  = 2000
	searchTimeout    = 20 * time.Second
)

// Search is the search tool, a wrapper around ripgrep. Results are ordered by
// path, so a cut-off result is the same one every time.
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
}

type searchOutput struct {
	Matches   string `json:"matches"`
	Truncated bool   `json:"truncated,omitempty"`
	Note      string `json:"note,omitempty"`
}

func (Search) Name() string { return "search" }

func (Search) Render(string) ToolSpec {
	return ToolSpec{
		Name:        "search",
		Description: "Search files with ripgrep: path:line:text, sorted by path. Skips hidden and ignored files. At most 200 lines.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"pattern":{"type":"string","description":"Regular expression"},` +
			`"path":{"type":"string","description":"File or directory. Default: the workspace"},` +
			`"glob":{"type":"string","description":"Only files matching this, e.g. *.go"},` +
			`"literal":{"type":"boolean","description":"Treat pattern as plain text"},` +
			`"ignore_case":{"type":"boolean"},` +
			`"context":{"type":"integer","description":"Lines shown around each match"}` +
			`},"required":["pattern"],"additionalProperties":false}`),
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
	if env.Workspace == "" {
		return Result{}, errors.New("tools: search: no workspace")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	rg, err := exec.LookPath("rg")
	if err != nil {
		return failure("search needs ripgrep, and rg was not found on PATH. " +
			"Install it (https://github.com/BurntSushi/ripgrep#installation) or use grep through bash.")
	}

	cmd, err := confine(env, Command{Argv: searchArgv(rg, in), Env: commandEnv(false), Dir: env.Workspace})
	if err != nil {
		return failure("sandbox refused the command: %v", err)
	}
	out := newHeadLines(maxSearchLines, maxSearchBytes)
	stderr := newCapture(maxSearchStderr, "")
	p, err := startProcess(spawn{Command: cmd, Stdout: out, Stderr: stderr})
	if err != nil {
		return failure("start ripgrep: %v", err)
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
		res, err := success(searchOutput{Matches: out.text(in), Truncated: true, Note: "cancelled"})
		if err != nil {
			return res, err
		}
		return res, ctx.Err()
	}

	result := searchOutput{Matches: out.text(in)}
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
	case code != 0 && result.Matches == "" && warnings == "":
		return failure("ripgrep failed with exit code %d", code)
	case code != 0 && result.Matches == "":
		return failure("%s", withHint(warnings, env))
	case warnings != "":
		result.Note = withHint(warnings, env)
	}
	return success(result)
}

// withHint adds what the sandbox has to say about ripgrep's complaints.
func withHint(warnings string, env Env) string {
	if hint := env.Sandbox.Explain(warnings); hint != "" {
		return warnings + "\n" + hint
	}
	return warnings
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
	if in.Literal {
		argv = append(argv, "--fixed-strings")
	}
	if in.IgnoreCase {
		argv = append(argv, "--ignore-case")
	}
	if in.Context > 0 {
		argv = append(argv, "--context="+strconv.Itoa(min(in.Context, maxSearchContext)))
	}
	if in.Glob != "" {
		argv = append(argv, "--glob="+in.Glob)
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
