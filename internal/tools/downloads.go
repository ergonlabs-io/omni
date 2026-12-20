package tools

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
)

// Bounds on what one command's text costs to check. Past any, the command is taken
// to name a download: not knowing must not let one through.
const (
	// maxGlobFiles is how many files the globs in one command may expand to.
	maxGlobFiles = 256
	// maxGlobDepth is how many path elements of one glob may hold a wildcard.
	maxGlobDepth = 2
)

// Bounds a test can lower, so that it needn't make 20,000 files.
var (
	// maxListedNames is how many entries the folders a command runs in or names may
	// hold between them, for the check of their names against its text.
	maxListedNames = 20_000
	// maxJoined is how many relative paths may be tried inside the folders a command
	// names, for a path after a cd.
	maxJoined = 4096
)

// namesDownload reports whether a shell command's text names a file with a download
// mark, before it runs, and the namer that says which. It is a best effort, made to catch the common cases and to
// taint rarely when nothing was downloaded: a command can always build a name this
// can't see. dir is the folder the command runs in, and own says whether a path
// leads into the session's folders: a glob is expanded, and a folder's names listed,
// only there, as a read of anything outside them taints by itself for a native
// session (MarkCommandReads). Nil means everywhere, for a wrapped agent's command or
// for text sent to a shell already running, where nothing else checks that.
//
// It looks at the command's words, quoted and unquoted, and at every run of characters
// between spaces, quotes, brackets and shell punctuation, so that a name inside a
// script given inline (python3 -c "open('statement.csv')", bash -c '...', sqlite3's
// .import) counts too. Each is tried as it is, after an = (--in=x, if=x, FOO=x), after
// a one-letter flag (-fx), with $PWD and ~ filled in, with a simple {a,b} expanded,
// and as a glob: one the command wrote, or one made of a word whose {1..4} or $name
// parts can't be filled in. Each relative path is tried in the folders the command
// names too, for one after a cd. Then every file in dir, and in the folders the
// command names, whose name appears in the text as a word of its own is checked: a
// name with spaces in a script is found that way.
//
// A file that can't be asked counts as marked, and so does going past a bound. A
// command made only of programs that show no file's content (see showsNoContent)
// doesn't count, unless it takes download marks off files: that counts whatever it
// names (removesMarks).
func namesDownload(dir, command string, own func(path string) bool) (bool, *namer) {
	if dir != "" {
		dir = filepath.Clean(dir)
	}
	text := strings.ReplaceAll(command, "\\\n", "")
	commands, _ := lexShell(text)
	if removesMarks(commands) {
		return true, &namer{what: "it takes the download marks off files", over: true}
	}
	if plain, opaque := lexShell(withoutPlumbing(text)); !opaque && showsNoContent(plain) {
		return false, nil
	}
	if own == nil {
		own = func(string) bool { return true }
	}
	n := namer{dir: dir, inside: own, tried: map[string]bool{}, listings: map[string][]os.DirEntry{}, elevated: elevates(text)}

	// A heredoc's body is text a command is given, often a file being written: its
	// words are tried as paths, but taken as no folder, glob or path after a cd, as
	// code is full of / and *.
	outer, bodies := heredocs(text)
	outerCommands, _ := lexShell(outer)
	var words, scripts []string
	for _, c := range outerCommands {
		// A cd to a folder only the shell can name (s?b, $dir, ~+) goes where none of
		// the relative paths below can be followed, so the command counts: the namer
		// would otherwise check them in the wrong folder and find nothing.
		if folder, ok := cdUnfollowable(c.words); ok {
			return true, &namer{what: folder, over: true}
		}
		for _, w := range c.words {
			// A word over several lines is most often a script given inline, as in
			// python3 -c "...". Taken as any other word, its slashes, ? and [ made
			// it a glob past the depth bound, which counts as a download, so any
			// such script tainted. It is tried below without that bound's answer,
			// and its pieces as splitLoose's.
			if strings.Contains(w, "\n") {
				scripts = append(scripts, w)
			} else {
				words = append(words, w)
			}
		}
	}
	words = append(words, splitLoose(outer)...)
	// A string in a script given inline is a path as its code has it, spaces and
	// brackets and all, as in python3 -c "open('my dir/bank statement.csv')", which
	// the runs above cut apart.
	for _, w := range slices.Concat(words, scripts) {
		words = append(words, quotedRuns(w)...)
	}
	// A {a,b} in such a script is cut apart by splitLoose, so a word of its lines
	// that holds one is tried whole, to be expanded. One with a glob's characters
	// stays out, for the reason above.
	for _, w := range scripts {
		for _, f := range strings.Fields(w) {
			if strings.Contains(f, "{") && strings.Contains(f, ",") && !strings.ContainsAny(f, "*?[") {
				words = append(words, f)
			}
		}
	}
	for _, w := range splitLoose(bodies) {
		for _, v := range variants(dir, w) {
			if !n.tried[v] && !strings.ContainsAny(v, "*?[") {
				n.tried[v] = true
				if n.file(v) {
					return true, &n
				}
			}
		}
	}

	var globs, relative []string
	for _, w := range words {
		for _, v := range variants(dir, w) {
			if n.tried[v] {
				continue
			}
			n.tried[v] = true
			if n.literal(v) {
				return true, &n
			}
			if strings.ContainsAny(v, "*?[") {
				globs = append(globs, v)
			}
			// A path from the folder the command runs in may be one from a folder
			// it went to, as in `cd ~/Downloads && cat *.csv`. A bare * is left to
			// the folder the command runs in: it is as often arithmetic as a glob.
			if r, ok := strings.CutPrefix(v, dir+string(filepath.Separator)); ok && dir != "" && !filepath.IsAbs(w) && strings.Trim(r, "*?") != "" {
				relative = append(relative, r)
			}
		}
		if r := strings.TrimPrefix(w, "./"); strings.Contains(r, "/") && !filepath.IsAbs(r) && !strings.HasPrefix(r, "~") && !strings.ContainsAny(r, "$*?[{") {
			relative = append(relative, r)
		}
	}
	for _, g := range globs {
		if n.glob(g) {
			return true, &n
		}
	}
	// A path can still hide a newline in an expansion that gives nothing, as in
	// "sub/state${x+<newline>}ment.csv", or have one in a name. Such a word is
	// tried as it is and as a glob of what it can't fill in, as any word is, but a
	// glob deeper than the bound is a script's text, not a path, so it is left out
	// rather than counted.
	for _, w := range scripts {
		for _, v := range variants(dir, w) {
			if n.tried[v] {
				continue
			}
			n.tried[v] = true
			if n.literal(v) {
				return true, &n
			}
			if strings.ContainsAny(v, "*?[") && wildDepth(v) <= maxGlobDepth && n.glob(v) {
				return true, &n
			}
		}
	}
	if n.joined(relative) {
		return true, &n
	}
	return n.mentioned(text), &n
}

// quotedRun is a string in code: what is between a pair of quotes of one kind, on
// one line.
var quotedRun = regexp.MustCompile(`'([^'\n]+)'|"([^"\n]+)"`)

// quotedRuns are the strings in a word that holds code, without their quotes.
func quotedRuns(word string) []string {
	var out []string
	for _, m := range quotedRun.FindAllStringSubmatch(word, -1) {
		out = append(out, m[1]+m[2])
	}
	return out
}

// NamesDownload reports whether a shell command's text names a file with a download
// mark, before it runs: see namesDownload.
func NamesDownload(dir, command string, own func(path string) bool) bool {
	named, _ := namesDownload(dir, command, own)
	return named
}

// heredoc is the start of a heredoc: <<WORD, <<-WORD, <<'WORD' or <<"WORD". A
// here-string, <<<, isn't one.
var heredoc = regexp.MustCompile(`(?:^|[^<])<<(-?)[ \t]*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// heredocs splits a command's text into what is outside its heredocs' bodies and
// the bodies. A body runs from the line after its <<WORD to a line that is only
// WORD, or to the end.
func heredocs(text string) (outer, bodies string) {
	var o, b strings.Builder
	for {
		m := heredoc.FindStringSubmatchIndex(text)
		if m == nil {
			o.WriteString(text)
			return o.String(), b.String()
		}
		strip, word := text[m[2]:m[3]] == "-", text[m[4]:m[5]]
		eol := strings.IndexByte(text[m[1]:], '\n')
		if eol < 0 {
			o.WriteString(text)
			return o.String(), b.String()
		}
		start := m[1] + eol + 1
		o.WriteString(text[:start])
		rest, end := text[start:], len(text)-start
		for i := 0; i < len(rest); {
			line, _, _ := strings.Cut(rest[i:], "\n")
			if l := line; (strip && strings.TrimLeft(l, "\t") == word) || l == word {
				end = i
				break
			}
			i += len(line) + 1
		}
		b.WriteString(rest[:end])
		b.WriteByte('\n')
		text = rest[end:]
	}
}

// namer checks the paths a command's text could name, within its bounds.
type namer struct {
	dir      string
	inside   func(path string) bool
	tried    map[string]bool // the paths already checked, each once
	globbed  int
	listed   int
	joins    int
	folders  []string                 // folders inside the roots that the text names
	listings map[string][]os.DirEntry // each folder read once, against maxListedNames
	what     string                   // what made the answer yes: a file, or what passed a bound
	over     bool                     // what passed a bound, rather than a marked file
	elevated bool                     // the line runs something as another account: see elevates
}

// marked says a file carries a download mark, or can't be asked, and keeps the
// first such file to name in the session's mark.
func (n *namer) marked(path string) bool {
	if !marked(path, n.elevated) {
		return false
	}
	n.what, n.over = path, false
	return true
}

// unchecked is the answer for what went past a bound, which counts as a download,
// keeping what it was to name in the session's mark. It is always true.
func (n *namer) unchecked(what string) bool {
	n.what, n.over = what, true
	return true
}

// file checks a path as it is, if it is a file.
func (n *namer) file(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && n.marked(path)
}

// literal checks a path as it is. A folder inside the roots is kept, for mentioned
// and joined, unless it is the file system's root: a // in code names it as well.
func (n *namer) literal(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if info.IsDir() {
		if path != string(filepath.Separator) && n.inside(path) && !slices.Contains(n.folders, path) {
			n.folders = append(n.folders, path)
		}
		return false
	}
	return info.Mode().IsRegular() && n.marked(path)
}

// listing is a folder's entries, read once a call, counted against maxListedNames.
// over says the bound is passed.
func (n *namer) listing(folder string) (entries []os.DirEntry, over bool) {
	if e, ok := n.listings[folder]; ok {
		return e, false
	}
	entries, _ = os.ReadDir(folder)
	n.listings[folder] = entries
	n.listed += len(entries)
	return entries, n.listed > maxListedNames
}

// hidden says a glob's match has a name starting with a dot where the pattern's
// part doesn't, which the shell doesn't match: /* isn't /.file.
func hidden(pattern, match string) bool {
	parts, got := strings.Split(pattern, string(filepath.Separator)), strings.Split(match, string(filepath.Separator))
	if len(parts) != len(got) {
		return false
	}
	for i, part := range parts {
		if strings.HasPrefix(got[i], ".") && !strings.HasPrefix(part, ".") && strings.ContainsAny(part, "*?[") {
			return true
		}
	}
	return false
}

// glob checks what a pattern matches, inside the roots only. A file is counted once
// however many patterns match it.
func (n *namer) glob(pattern string) bool {
	if !n.inside(globRoot(pattern)) {
		return false
	}
	depth := wildDepth(pattern)
	if depth > maxGlobDepth {
		// Too deep to expand here, so it counts as a download, unless nothing in the
		// folder it starts in could begin its first wildcard part: a regular
		// expression with a / in brackets, such as grep's '20[0-9]{2}[-:/][0-9]{2}',
		// reads as a deep glob, and the shell expands it to nothing.
		return n.couldMatch(globRoot(pattern), firstWild(pattern))
	}
	folder, base := filepath.Split(pattern)
	if strings.Contains(folder, "[") {
		// Go's matcher reads brackets differently from bash ([!a], [[:alpha:]], []a]),
		// so a folder named by brackets is not expanded here: it counts unless nothing
		// in the folder it starts in could begin its name.
		return n.couldMatch(globRoot(pattern), firstWild(pattern))
	}
	var matches []string
	if depth == 1 && strings.ContainsAny(base, "*?[") {
		// One folder's names: read it once for every glob of this command.
		folder = filepath.Clean(folder)
		entries, over := n.listing(folder)
		if over {
			return n.unchecked(folder)
		}
		for _, e := range entries {
			// Go reads brackets differently from bash, and refuses some it takes,
			// such as []a] or [a-]: with brackets, any name the shell could match
			// is taken as matched.
			ok := strings.HasPrefix(e.Name(), literalPrefix(base))
			if !strings.Contains(base, "[") {
				ok, _ = filepath.Match(base, e.Name())
			}
			if ok {
				matches = append(matches, filepath.Join(folder, e.Name()))
			}
		}
	} else {
		var err error
		if matches, err = filepath.Glob(pattern); err != nil {
			return n.couldMatch(globRoot(pattern), firstWild(pattern))
		}
	}
	for _, m := range matches {
		if n.tried[m] || hidden(pattern, m) {
			continue
		}
		n.tried[m] = true
		info, err := os.Stat(m)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if n.globbed++; n.globbed > maxGlobFiles {
			return n.unchecked(pattern)
		}
		if n.marked(m) {
			return true
		}
	}
	return false
}

// joined tries each relative path, and each relative glob, in each folder the text
// names, as for `cd ~/Downloads && cat bank/december.csv` or `cd ~/Downloads &&
// head *.csv`. A folder found that way is tried in turn, for a second cd. A glob's
// files count against the same bound as the command's own.
func (n *namer) joined(relative []string) bool {
	for i := 0; i < len(n.folders); i++ {
		folder := n.folders[i]
		for _, r := range relative {
			path := filepath.Join(folder, r)
			if n.tried[path] {
				continue
			}
			n.tried[path] = true
			if n.joins++; n.joins > maxJoined {
				return n.unchecked(folder)
			}
			if strings.ContainsAny(r, "*?[") {
				if n.glob(path) {
					return true
				}
			} else if n.literal(path) {
				return true
			}
		}
	}
	return false
}

// mentioned checks each file in dir, and in each folder the text named, whose name
// appears in the text as a word of its own.
func (n *namer) mentioned(text string) bool {
	folders := n.folders
	if n.dir != "" && n.inside(n.dir) {
		folders = append([]string{n.dir}, folders...)
	}
	for _, folder := range folders {
		entries, over := n.listing(folder)
		if over {
			return n.unchecked(folder)
		}
		for _, e := range entries {
			if e.IsDir() || !mentions(text, e.Name()) {
				continue
			}
			path := filepath.Join(folder, e.Name())
			if n.tried[path] {
				continue
			}
			n.tried[path] = true
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && n.marked(path) {
				return true
			}
		}
	}
	return false
}

// mentions says name appears in text with no letter, digit, dot, dash or underscore
// right before or after it: as a name of its own, not as part of a longer one.
func mentions(text, name string) bool {
	if name == "" {
		return false
	}
	for i := 0; ; {
		j := strings.Index(text[i:], name)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(name)
		if (start == 0 || !nameByte(text[start-1])) && (end == len(text) || !nameByte(text[end])) {
			return true
		}
		i = start + 1
	}
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' || c >= 0x80
}

// wildDepth is how many path elements of a glob hold a wildcard.
func wildDepth(pattern string) int {
	depth := 0
	for _, part := range strings.Split(pattern, string(filepath.Separator)) {
		if strings.ContainsAny(part, "*?[") {
			depth++
		}
	}
	return depth
}

// couldMatch says whether any entry of folder could be matched by part, a glob's
// path element, as the shell reads it, or whether that can't be told: folder can't
// be listed, has more names than the bound, or part has no letters before its first
// wildcard. Only the part's letters before its first wildcard, brace, $ or backslash
// are relied on, which every reading of the rest leaves as they are.
func (n *namer) couldMatch(folder, part string) bool {
	prefix := literalPrefix(part)
	// A ~ form the namer doesn't fill in (~+, ~-, ~user) is a folder the shell finds
	// and the namer can't, as a $ or a brace is.
	if prefix == "" || strings.ContainsAny(folder, "{$\\") || strings.Contains(folder, string(filepath.Separator)+"~") {
		return n.unchecked(folder + string(filepath.Separator) + part)
	}
	if info, err := os.Stat(folder); err != nil || !info.IsDir() {
		return !errors.Is(err, fs.ErrNotExist) && n.unchecked(folder)
	}
	entries, over := n.listing(folder)
	if over {
		return n.unchecked(folder)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			return n.unchecked(folder + string(filepath.Separator) + part)
		}
	}
	return false
}

// literalPrefix is a glob element's letters before the first that the shell could
// read as anything but itself.
func literalPrefix(part string) string {
	if i := strings.IndexAny(part, "*?[{$\\"); i >= 0 {
		return part[:i]
	}
	return part
}

// firstWild is a glob's first path element that holds a wildcard.
func firstWild(pattern string) string {
	for _, part := range strings.Split(pattern, string(filepath.Separator)) {
		if strings.ContainsAny(part, "*?[") {
			return part
		}
	}
	return ""
}

// globRoot is the folder a glob starts in: everything before the path element that
// holds its first wildcard.
func globRoot(pattern string) string {
	i := strings.IndexAny(pattern, "*?[")
	if i < 0 {
		return pattern
	}
	return filepath.Dir(pattern[:i] + "x")
}

// Marked reports whether path leads to a regular file with a download mark, or to one
// that can't be asked. Nothing there, or something that isn't a file, isn't marked.
func Marked(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return marked(path, false)
}

// MarkedWith is Marked for a path on a line that may run something as another
// account (elevated, as Elevates says), which can read a file the person's account
// can't open.
func MarkedWith(path string, elevated bool) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return marked(path, elevated)
}

// marked says a regular file carries a download mark, or can't be asked. A file
// another account owns that the person's may not open isn't counted: a command runs
// as the person's account and can't read it either. Linux keeps a root-only swap
// file at the top of the disk, which a /* in code would otherwise reach on every
// such command. One the person owns still counts, as a chmod on the same line opens
// it, and so does any such file on an elevated line, which can read it as root or
// another group.
func marked(path string, elevated bool) bool {
	has, err := downloadmark.Path(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, downloadmark.ErrNotRegular) {
		return false // gone since it was looked at, or swapped for a folder
	}
	if errors.Is(err, fs.ErrPermission) && !elevated && unopenable(path) {
		return false
	}
	return has || err != nil
}

// unopenable is othersUnopenable, which a test can stand in for: only root can make
// a file another account owns.
var unopenable = othersUnopenable

// asAnother are the programs that run a command as another account or group, and
// so can read a file the person's account can't open.
var asAnother = map[string]bool{
	"sudo": true, "sudoedit": true, "doas": true, "sg": true, "su": true, "pkexec": true,
	"run0": true, "runuser": true, "setpriv": true,
}

// elevates says a command's text may run something as another account: any run of
// it, inline scripts and heredoc bodies included, that names one of asAnother, by
// itself or as a path. It looks at every run, not only a command's first word, so
// `bash -c 'sudo cat f'`, `xargs sudo` and a script fed to sh all count; a run that
// only looks like one costs a mark on a file nobody can read, never a missed one.
func elevates(text string) bool {
	// A name can also be spelled past splitLoose's cuts: \sudo past an alias,
	// ${SUDO:-sudo}, "sud""o". Each of those is tried too.
	glued := strings.NewReplacer(`"`, "", "'", "", `\`, "").Replace(text)
	return Elevates(splitLoose(text)...) || Elevates(strings.FieldsFunc(glued, func(r rune) bool {
		return strings.ContainsRune(" \t\n\r`;|&<>(),[]{}$=:-", r)
	})...)
}

// Elevates says one of words, as itself or as a path, names a program that runs a
// command as another account (see elevates), for an argv rather than a line.
func Elevates(words ...string) bool {
	for _, w := range words {
		if asAnother[filepath.Base(w)] {
			return true
		}
	}
	return false
}

// variants are the paths a word of a command could name, made absolute from dir.
func variants(dir, word string) []string {
	if word == "" {
		return nil
	}
	forms := []string{word}
	if _, after, ok := strings.Cut(word, "="); ok {
		forms = append(forms, after)
	}
	if len(word) > 2 && word[0] == '-' && word[1] != '-' {
		forms = append(forms, word[2:])
	}
	var out []string
	for _, f := range forms {
		var expanded []string
		for _, e := range braces(f) {
			e = strings.ReplaceAll(strings.ReplaceAll(e, "${PWD}", dir), "$PWD", dir)
			if !strings.ContainsAny(e, "${}") {
				expanded = append(expanded, e)
				continue
			}
			// A brace can be part of a file's name, quoted, so the word is tried as
			// it is too; a $ that is left can't be.
			if !strings.Contains(e, "$") {
				expanded = append(expanded, e)
			}
			if g := unexpanded(e); g != "" {
				expanded = append(expanded, g)
			}
		}
		for _, e := range expanded {
			if e == "~" || strings.HasPrefix(e, "~/") {
				home, err := os.UserHomeDir()
				if err != nil {
					continue
				}
				e = filepath.Join(home, e[1:])
			}
			if !filepath.IsAbs(e) {
				if dir == "" {
					continue
				}
				e = filepath.Join(dir, e)
			}
			out = append(out, e)
		}
	}
	return out
}

// unfilled are the parts of a word the shell fills in as it runs: a variable, and a
// brace expansion such as {1..4}, or one inside another.
var unfilled = regexp.MustCompile(`\$\{[^{}]*\}|\$[A-Za-z_][A-Za-z0-9_]*|\$[0-9@*#?$!-]|\{[^{}]*\}`)

// unexpanded makes a word whose parts the shell fills in into a glob, with a * for
// each part: report{1..4}.csv is report*.csv. A word that is nothing but such parts
// would match every file, and one with any other $ or brace left in it can't be
// read, so both are none.
func unexpanded(word string) string {
	g := word
	for range 4 {
		next := unfilled.ReplaceAllString(g, "*")
		if next == g {
			break
		}
		g = next
	}
	if strings.ContainsAny(g, "${}") || strings.Trim(g, "*/.") == "" {
		return ""
	}
	return g
}

// braces expands the first {a,b,...} in a word that has no other braces in it, as the
// shell does. A word without one, or with nested ones, is itself.
func braces(word string) []string {
	open := strings.IndexByte(word, '{')
	end := strings.IndexByte(word, '}')
	if open < 0 || end < open || strings.Count(word, "{") != 1 || strings.Count(word, "}") != 1 {
		return []string{word}
	}
	inner := word[open+1 : end]
	if !strings.Contains(inner, ",") {
		return []string{word}
	}
	var out []string
	for _, alt := range strings.Split(inner, ",") {
		out = append(out, word[:open]+alt+word[end+1:])
	}
	return out
}

// splitLoose is every run of characters between spaces, quotes, brackets and shell
// punctuation: the words of a script inside a command as well as the command's own.
func splitLoose(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', '"', '\'', '`', ';', '|', '&', '<', '>', '(', ')', ',', '[', ']':
			return true
		}
		return false
	})
}

// noContent are programs that show the model no file's content, as long as none of
// the arguments contentArgs looks for is given: names, sizes, dates, types and paths
// at most. cp is by cpChecked. find, git and the filters are by their arguments
// (showsNoContent).
var noContent = map[string]bool{
	"ls": true, "rm": true, "rmdir": true, "mv": true, "mkdir": true,
	"touch": true, "echo": true, "pwd": true, "cd": true, "stat": true, "du": true,
	"file": true, "test": true, "[": true, "basename": true, "dirname": true,
	"realpath": true, "chmod": true, "tr": true,
}

// cpChecked says cp is checked as a reader would be. It is on Linux, where the copy
// loses the download mark and would make a download look like the person's own
// without a word; macOS keeps the mark on the copy, so there cp shows nothing. A
// variable so that both can be tested on either.
var cpChecked = runtime.GOOS == "linux"

// filters read what is piped to them unless they are given a file, so they show no
// file's content when every argument is a flag or a number (head -n 5, wc -l).
var filters = map[string]bool{"head": true, "tail": true, "wc": true, "sort": true, "uniq": true, "cut": true}

// findActs are what makes find run something, or write somewhere, for what it finds.
var findActs = map[string]bool{
	"-exec": true, "-execdir": true, "-ok": true, "-okdir": true, "-delete": true,
	"-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true, "-files0-from": true,
}

// systemBins are the folders a program named by its whole path may be in and still
// be the system's own. Anywhere else, ./cp or scripts/test, it is a program of the
// project's, which can do anything.
var systemBins = []string{"/bin", "/usr/bin", "/sbin", "/usr/sbin", "/usr/local/bin", "/opt/homebrew/bin"}

// systemProgram is the name of the program a command runs, if it is one of the
// system's: a bare name, or a whole path in one of systemBins.
func systemProgram(name string) (string, bool) {
	if !strings.Contains(name, "/") {
		return name, true
	}
	if slices.Contains(systemBins, filepath.Dir(name)) {
		return filepath.Base(name), true
	}
	return "", false
}

// flagStart says an argument is one of flags, or a start of one long enough to say
// which, as GNU programs and git take --files0 for --files0-from.
func flagStart(arg string, flags ...string) bool {
	flag, _, _ := strings.Cut(arg, "=")
	if !strings.HasPrefix(flag, "--") || len(flag) <= 2 {
		return false
	}
	return slices.ContainsFunc(flags, func(f string) bool { return strings.HasPrefix(f, flag) })
}

// contentArgs says an argument makes a program that otherwise shows no content show
// some: a file of names to read (file -f, --files0-from), a magic file whose lines
// file prints (file -m), or, for cp, a copy to a device such as /dev/stdout.
func contentArgs(program string, args []string) bool {
	flags := true // before a --, past which nothing is a flag
	for _, a := range args {
		if a == "--" {
			flags = false
			continue
		}
		switch program {
		case "file":
			short := strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "fm")
			if flags && (short || flagStart(a, "--files-from", "--magic-file")) {
				return true
			}
		case "cp":
			if strings.HasPrefix(a, "/dev/") && a != "/dev/null" {
				return true
			}
		case "du", "wc", "sort":
			if flags && flagStart(a, "--files0-from") {
				return true
			}
		}
	}
	return false
}

// gitNoContent are git's subcommands that show no file's content, with the one-letter
// flags that would make them show some: git add -p shows each change, as does git
// status -v.
var gitNoContent = map[string]string{"add": "pie", "rm": "", "mv": "", "status": "v"}

// gitContentFlags are the long flags that make them show some. git takes any
// unambiguous start of one, such as --pat, so a start counts as the flag.
var gitContentFlags = []string{"--patch", "--interactive", "--edit", "--verbose", "--pathspec-from-file"}

// showsNoContent says every command in a line is one that shows no file's content.
func showsNoContent(commands []simpleCommand) bool {
	for _, c := range commands {
		name, args := program(c)
		base, ok := systemProgram(name)
		switch {
		case !ok:
			return false
		case contentArgs(base, args):
			return false
		case noContent[base], base == "cp" && !cpChecked:
		case base == "find" && !slices.ContainsFunc(args, func(a string) bool { return findActs[a] }):
		case filters[base] && !slices.ContainsFunc(args, positional):
		case base == "git" && len(args) > 0 && gitShowsNoContent(args[0], args[1:]):
		default:
			return false
		}
	}
	return len(commands) > 0
}

// positional says an argument is neither a flag nor a number: a file, for a filter.
func positional(arg string) bool {
	if strings.HasPrefix(arg, "-") && arg != "-" {
		return false
	}
	return strings.Trim(arg, "0123456789") != ""
}

func gitShowsNoContent(sub string, args []string) bool {
	letters, ok := gitNoContent[sub]
	if !ok {
		return false
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if flagStart(a, gitContentFlags...) {
			return false
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && letters != "" && strings.ContainsAny(a[1:], letters) {
			return false
		}
	}
	return true
}

// plumbing is what sends a command's output nowhere or to its other output: it
// changes nothing of what the command shows the model, so it doesn't stop a command
// from counting as one that shows no content.
var plumbing = regexp.MustCompile(`(^|[ \t])(?:[0-9]?>>?[ \t]*/dev/null|&>>?[ \t]*/dev/null|[0-9]?>&[0-9]-?)([ \t;|\n]|$)`)

// withoutPlumbing is a line with its plumbing taken out.
func withoutPlumbing(text string) string {
	for range 8 {
		next := plumbing.ReplaceAllString(text, "$1$2")
		if next == text {
			break
		}
		text = next
	}
	return text
}

// ArgvShowsNoContent says a command given as its words, as Codex's shell tool gives
// one, shows no file's content and takes no download mark off one.
func ArgvShowsNoContent(argv []string) bool {
	c := []simpleCommand{{words: argv}}
	return !removesMarks(c) && showsNoContent(c)
}

// removesMarks says a command takes extended attributes off files, as `xattr -d
// com.apple.quarantine`, `xattr -c` or `setfattr -x user.xdg.origin.url` do. Done to
// a download, that makes it look like the person's own to every session after.
func removesMarks(commands []simpleCommand) bool {
	for _, c := range commands {
		name, args := program(c)
		switch filepath.Base(name) {
		case "xattr":
			for _, a := range args {
				if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "dc") {
					return true
				}
			}
		case "setfattr":
			for _, a := range args {
				if strings.HasPrefix(a, "-x") || strings.HasPrefix(a, "--remove") {
					return true
				}
			}
		}
	}
	return false
}

// MarkCommandDownloads marks the session, before a command starts, when its text
// names a file a browser or a mail client saved: see NamesDownload for what that
// covers. What it prints of the file is outside content, as read's would be.
//
// everywhere is for text sent to a shell already running, which MarkCommandReads
// doesn't see: its folders and globs outside the session's folders are checked too.
// Where an earlier cd took that shell isn't known, so the text is read from the
// workspace.
func MarkCommandDownloads(env Env, command string, everywhere bool) error {
	own := func(path string) bool {
		out, err := Outside(env, path)
		return err == nil && !out
	}
	if everywhere {
		own = nil
	}
	named, n := namesDownload(env.Workspace, command, own)
	if !named {
		return nil
	}
	if n.over {
		return MarkTaint(env, TaintUncheckedDownloads("bash", n.what))
	}
	return MarkTaint(env, TaintDownloadedFile("bash", n.what))
}

// unfollowable says a cd's folder is one only the shell can name: a glob, a
// variable other than $HOME or $PWD, a command's output, cd - (the folder before),
// or a ~ form other than ~ and ~/ (~+, ~-, ~user).
func unfollowable(folder string) bool {
	if folder == "-" || strings.HasPrefix(folder, "-") {
		return true
	}
	folder = knownFolder.ReplaceAllString(folder, "/")
	if strings.ContainsAny(folder, "*?[{$`") {
		return true
	}
	return strings.HasPrefix(folder, "~") && folder != "~" && !strings.HasPrefix(folder, "~/")
}

// knownFolder is $HOME or $PWD as a whole word of a path, which the namer follows.
var knownFolder = regexp.MustCompile(`\$(\{HOME\}|\{PWD\}|HOME|PWD)(/|$)`)

// cdUnfollowable says whether a command changes folder in a way the namer can't follow,
// and to what: a cd, pushd or popd, also through builtin or command, with any option
// or argument it can't read, or with CDPATH set, which picks the folder by search.
func cdUnfollowable(words []string) (string, bool) {
	for _, w := range words {
		if strings.HasPrefix(w, "CDPATH=") {
			return w, true
		}
	}
	i := 0
	for i < len(words) && strings.Contains(words[i], "=") && !strings.HasPrefix(words[i], "=") {
		i++
	}
	for i < len(words) && (words[i] == "builtin" || words[i] == "command") {
		i++
	}
	if i >= len(words) || (words[i] != "cd" && words[i] != "pushd" && words[i] != "popd") {
		return "", false
	}
	for _, w := range words[i+1:] {
		if unfollowable(w) {
			return w, true
		}
	}
	return "", false
}
