// Package gosearch is the search tool's own ripgrep, for a machine that has none. It
// understands only the flags the tool passes to rg and prints what rg would: the same
// ordering, ignore rules, line format and long-line cut. The tool runs it as a
// command of its own, so the sandbox confines it exactly as it confines rg.
package gosearch

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Arg is the first argument that makes a program run Run instead of itself.
const Arg = "__omni-search"

// maxLine bounds the memory one line can take. The rest of a longer line is dropped.
const maxLine = 16 << 20

type options struct {
	re       *regexp.Regexp
	context  int
	maxCols  int
	glob     *rule
	paths    []string
	fixed    bool
	foldCase bool
	hidden   bool // --hidden: dot files and directories count
	skipGit  bool // --glob=!.git: whatever else is globbed, .git is not searched
	files    bool // --files-with-matches
	count    bool // --count
	pattern  string
	havePat  bool
}

// Run searches as rg would for the flags the tool uses, and returns rg's exit code:
// 0 for a match, 1 for none, 2 for an error. Like rg it prints the matches it found
// before an error. A flag it doesn't know is an error, so a flag added to the tool
// without being added here is found by the first test.
func Run(args []string, stdout, stderr io.Writer) int {
	opt, err := parse(args)
	if err != nil {
		fmt.Fprintln(stderr, "search:", err)
		return 2
	}
	out := bufio.NewWriterSize(stdout, 32<<10)
	s := &searcher{opt: opt, out: out, stderr: stderr}
	for _, p := range opt.paths {
		s.root(p)
	}
	if err := out.Flush(); err != nil {
		return 2
	}
	switch {
	case s.failed:
		return 2
	case s.matched:
		return 0
	}
	return 1
}

func parse(args []string) (*options, error) {
	opt := &options{maxCols: 0}
	rest := false
	for _, a := range args {
		if rest && !opt.havePat {
			opt.pattern, opt.havePat = a, true
			continue
		}
		if rest {
			opt.paths = append(opt.paths, a)
			continue
		}
		name, val, _ := strings.Cut(a, "=")
		switch name {
		case "--":
			rest = true
		case "--no-config", "--no-heading", "--with-filename", "--line-number", "--null",
			"--max-columns-preview", "--color", "--sort":
			// Always the same here: --color=never, --sort=path.
			if name == "--color" && val != "never" || name == "--sort" && val != "path" {
				return nil, fmt.Errorf("unsupported flag %s", a)
			}
		case "--max-columns":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("bad %s", a)
			}
			opt.maxCols = n
		case "--hidden":
			opt.hidden = true
		case "--files-with-matches":
			opt.files = true
		case "--count":
			opt.count = true
		case "--fixed-strings":
			opt.fixed = true
		case "--ignore-case":
			opt.foldCase = true
		case "--context":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("bad %s", a)
			}
			opt.context = n
		case "--glob":
			if val == "!.git" {
				opt.skipGit = true
				continue
			}
			opt.glob = parseRule(val)
			if opt.glob == nil {
				return nil, fmt.Errorf("bad %s", a)
			}
		case "--regexp":
			opt.pattern, opt.havePat = val, true
		default:
			return nil, fmt.Errorf("unsupported flag %s", a)
		}
	}
	if !opt.havePat {
		return nil, errors.New("no pattern")
	}
	pat := opt.pattern
	if opt.fixed {
		pat = regexp.QuoteMeta(pat)
	}
	if opt.foldCase {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, fmt.Errorf("regex parse error:\n    %v", err)
	}
	opt.re = re
	return opt, nil
}

type searcher struct {
	opt     *options
	out     *bufio.Writer
	stderr  io.Writer
	matched bool
	failed  bool

	printed  bool   // anything has been written, so a gap needs a --
	lastFile string // the file the last line came from
	lastLine int
}

func (s *searcher) warn(format string, a ...any) {
	s.failed = true
	fmt.Fprintf(s.stderr, "search: "+format+"\n", a...)
}

// root searches one path from the command line. A file named there is searched
// whatever the ignore rules say, as in rg.
func (s *searcher) root(p string) {
	info, err := os.Stat(p)
	if err != nil {
		s.warn("%s: %s (os error)", p, reason(err))
		return
	}
	if !info.IsDir() {
		s.file(p, p)
		return
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		s.warn("%s: %v", p, err)
		return
	}
	stack, repo := inherited(abs)
	w := &walker{s: s, shown: p, stack: stack, repo: repo}
	w.dir(abs, "")
}

// join puts a path under the one the search was given, as rg does: without cleaning it,
// so "." gives "./a.txt".
func join(root, rel string) string {
	if rel == "" {
		return root
	}
	if strings.HasSuffix(root, "/") {
		return root + rel
	}
	return root + "/" + rel
}

func reason(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "No such file or directory"
	case errors.Is(err, fs.ErrPermission):
		return "Permission denied"
	}
	return err.Error()
}

type walker struct {
	s     *searcher
	shown string // the root as given
	stack []*ignoreFile
	repo  bool // inside a git repository, so .gitignore files count
}

func (w *walker) dir(abs, rel string) {
	entries, err := os.ReadDir(abs)
	if err != nil {
		w.s.warn("%s: %s", join(w.shown, rel), reason(err))
		return
	}
	mark, repo := len(w.stack), w.repo
	defer func() { w.stack, w.repo = w.stack[:mark], repo }()
	if !w.repo {
		if _, err := os.Lstat(filepath.Join(abs, ".git")); err == nil {
			w.repo = true
			if rules := exclude(abs); len(rules) > 0 {
				w.stack = append(w.stack, &ignoreFile{dir: abs, rules: rules})
			}
		}
	}
	if f := load(abs, w.repo); f != nil {
		w.stack = append(w.stack, f)
	}
	for _, e := range entries { // already sorted by name
		name := e.Name()
		childAbs := filepath.Join(abs, name)
		childRel := name
		if rel != "" {
			childRel = rel + "/" + name
		}
		isDir := e.IsDir()
		if !isDir && !e.Type().IsRegular() {
			continue // symlinks aren't followed, and a socket has nothing to search
		}
		if name == ".git" && w.s.opt.skipGit {
			continue
		}
		whitelisted := false
		if g := w.s.opt.glob; g != nil {
			switch {
			case isDir:
				if g.negate && g.matches(childRel, true) {
					continue
				}
			case g.negate:
				if g.matches(childRel, false) {
					continue
				}
			default:
				if !g.matches(childRel, false) {
					continue
				}
				whitelisted = true
			}
		}
		if !whitelisted {
			if strings.HasPrefix(name, ".") && !w.s.opt.hidden || ignored(w.stack, childAbs, isDir) {
				continue
			}
		}
		if isDir {
			w.dir(childAbs, childRel)
			continue
		}
		w.s.file(childAbs, join(w.shown, childRel))
	}
}

func (s *searcher) file(abs, shown string) {
	f, err := os.Open(abs)
	if err != nil {
		s.warn("%s: %s", shown, reason(err))
		return
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	if s.opt.files || s.opt.count {
		s.tally(r, shown)
		return
	}

	var before []numbered
	after := 0
	n := 0
	for {
		line, err := readLine(r)
		if err != nil && len(line) == 0 {
			if err != io.EOF {
				s.warn("%s: %v", shown, err)
			}
			return
		}
		if bytes.IndexByte(line, 0) >= 0 {
			return // binary: rg stops at the first NUL too
		}
		n++
		switch {
		case s.opt.re.Match(line):
			s.matched = true
			for _, b := range before {
				s.emit(shown, b.n, b.text, '-')
			}
			before = before[:0]
			s.emit(shown, n, line, ':')
			after = s.opt.context
		case after > 0:
			s.emit(shown, n, line, '-')
			after--
		case s.opt.context > 0:
			before = append(before, numbered{n, line})
			if len(before) > s.opt.context {
				before = before[1:]
			}
		}
		if err != nil {
			return
		}
	}
}

// tally prints one file's line for --files-with-matches or --count: its path, or its
// path, a NUL and the number of lines that match. A file with none prints nothing.
func (s *searcher) tally(r *bufio.Reader, shown string) {
	n := 0
	for {
		line, err := readLine(r)
		if err != nil && len(line) == 0 {
			if err != io.EOF {
				s.warn("%s: %v", shown, err)
			}
			break
		}
		if bytes.IndexByte(line, 0) >= 0 {
			break // binary: rg stops at the first NUL too
		}
		if s.opt.re.Match(line) {
			n++
			if s.opt.files {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if n == 0 {
		return
	}
	s.matched = true
	s.out.WriteString(shown)
	if s.opt.files {
		s.out.WriteByte('\n')
		return
	}
	s.out.WriteByte(0)
	s.out.WriteString(strconv.Itoa(n))
	s.out.WriteByte('\n')
}

type numbered struct {
	n    int
	text []byte
}

// readLine returns one line without its newline. The slice is a copy, kept as long as
// the caller wants.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if room := maxLine - len(line); len(chunk) > room {
			chunk = chunk[:room]
		}
		line = append(line, chunk...)
		switch err {
		case bufio.ErrBufferFull:
			continue
		case nil:
			return line[:len(line)-1], nil
		default:
			return line, err
		}
	}
}

// emit writes one line, behind a -- if it doesn't follow the last one written.
func (s *searcher) emit(file string, n int, text []byte, sep byte) {
	if s.opt.context > 0 && s.printed && (file != s.lastFile || n != s.lastLine+1) {
		s.out.WriteString("--\n")
	}
	s.printed, s.lastFile, s.lastLine = true, file, n

	s.out.WriteString(file)
	s.out.WriteByte(0)
	s.out.WriteString(strconv.Itoa(n))
	s.out.WriteByte(sep)
	marker := ""
	if s.opt.maxCols > 0 && len(text) > s.opt.maxCols {
		// A line over the limit in bytes is cut at the limit in characters, which may
		// be all of it: rg does the same.
		cut := 0
		for i := 0; i < s.opt.maxCols && cut < len(text); i++ {
			_, size := utf8.DecodeRune(text[cut:])
			cut += size
		}
		text, marker = text[:cut], " [... omitted end of long line]"
	}
	s.out.Write(text)
	s.out.WriteString(marker)
	s.out.WriteByte('\n')
}
