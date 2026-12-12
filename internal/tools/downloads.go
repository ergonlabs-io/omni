package tools

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
)

// Bounds on what one command's text costs to check. Past either, the command is taken
// to name a download: not knowing must not let one through.
const (
	// maxGlobFiles is how many files the globs in one command may expand to.
	maxGlobFiles = 256
	// maxListedNames is how many entries the folders a command runs in or names may
	// hold between them, for the check of their names against its text.
	maxListedNames = 20_000
	// maxGlobDepth is how many path elements of one glob may hold a wildcard.
	maxGlobDepth = 2
)

// NamesDownload reports whether a shell command's text names a file with a download
// mark, before it runs. dir is the folder the command runs in, and own says whether a
// path leads into the session's folders: a glob is expanded, and a folder's names
// listed, only there, as a read of anything outside them taints by itself
// (MarkCommandReads, and the gate's own check of reads outside).
//
// It looks at the command's words, quoted and unquoted, and at every run of characters
// between spaces, quotes, brackets and shell punctuation, so that a name inside a
// script given inline (python3 -c "open('statement.csv')", bash -c '...', sqlite3's
// .import) counts too. Each is tried as it is, after an = (--in=x, if=x, FOO=x), after
// a one-letter flag (-fx), with $PWD and ~ filled in, with a simple {a,b} expanded,
// and as a glob. Then every file in dir, and in a folder inside the roots the command
// names, whose name appears anywhere in the text is checked: a name with spaces in a
// script is found that way.
//
// What it can't see is a name the command makes as it runs: one a program finds by
// itself, a folder it walks, a name built from a variable or read from a file, or a
// path after a cd in the same line, outside dir. See the docs.
//
// A file that can't be asked counts as marked, and so does going past a bound. A
// command made only of programs that show no file's content (ls, rm, mv, echo, git
// add and the like) doesn't count, unless it takes download marks off files: that
// counts whatever it names (removesMarks).
func NamesDownload(dir, command string, own func(path string) bool) bool {
	text := strings.ReplaceAll(command, "\\\n", "")
	commands, opaque := lexShell(text)
	if removesMarks(commands) {
		return true
	}
	if !opaque && showsNoContent(commands) {
		return false
	}
	n := namer{dir: dir, inside: own}

	var words []string
	for _, c := range commands {
		words = append(words, c.words...)
	}
	words = append(words, splitLoose(text)...)

	var globs []string
	for _, w := range words {
		for _, v := range variants(dir, w) {
			if n.literal(v) {
				return true
			}
			if strings.ContainsAny(v, "*?[") {
				globs = append(globs, v)
			}
		}
	}
	for _, g := range globs {
		if n.glob(g) {
			return true
		}
	}
	return n.mentioned(text)
}

// namer checks the paths a command's text could name, within its bounds.
type namer struct {
	dir     string
	inside  func(path string) bool
	globbed int
	listed  int
	folders []string // folders inside the roots that the text names
}

// literal checks a path as it is. A folder inside the roots is kept, for mentioned.
func (n *namer) literal(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	if info.IsDir() {
		if n.inside(path) && !slices.Contains(n.folders, path) {
			n.folders = append(n.folders, path)
		}
		return false
	}
	return info.Mode().IsRegular() && marked(path)
}

// glob checks what a pattern matches, inside the roots only.
func (n *namer) glob(pattern string) bool {
	if !n.inside(globRoot(pattern)) {
		return false
	}
	depth := 0
	for _, part := range strings.Split(pattern, string(filepath.Separator)) {
		if strings.ContainsAny(part, "*?[") {
			depth++
		}
	}
	if depth > maxGlobDepth {
		return true
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return false // a malformed pattern matches nothing, for the shell too
	}
	for _, m := range matches {
		info, err := os.Stat(m)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if n.globbed++; n.globbed > maxGlobFiles {
			return true
		}
		if marked(m) {
			return true
		}
	}
	return false
}

// mentioned checks each file in dir, and in each folder the text named, whose name
// appears in the text.
func (n *namer) mentioned(text string) bool {
	folders := n.folders
	if n.dir != "" && n.inside(n.dir) {
		folders = append([]string{n.dir}, folders...)
	}
	for _, folder := range folders {
		entries, err := os.ReadDir(folder)
		if err != nil {
			continue
		}
		if n.listed += len(entries); n.listed > maxListedNames {
			return true
		}
		for _, e := range entries {
			if e.IsDir() || !strings.Contains(text, e.Name()) {
				continue
			}
			path := filepath.Join(folder, e.Name())
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && marked(path) {
				return true
			}
		}
	}
	return false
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
	return marked(path)
}

// marked says a regular file carries a download mark, or can't be asked.
func marked(path string) bool {
	has, err := downloadmark.Path(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, downloadmark.ErrNotRegular) {
		return false // gone since it was looked at, or swapped for a folder
	}
	return has || err != nil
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
		for _, e := range braces(f) {
			e = strings.ReplaceAll(strings.ReplaceAll(e, "${PWD}", dir), "$PWD", dir)
			if strings.Contains(e, "$") || e == "" {
				continue
			}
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

// noContent are programs that show the model no file's content, whatever they are
// given: names, sizes and dates at most. git's are by subcommand.
var noContent = map[string]bool{
	"ls": true, "rm": true, "rmdir": true, "mv": true, "mkdir": true, "touch": true,
	"echo": true, "pwd": true, "cd": true, "stat": true,
}

var gitNoContent = map[string]bool{"add": true, "rm": true, "mv": true, "status": true}

// showsNoContent says every command in a line is one of noContent.
func showsNoContent(commands []simpleCommand) bool {
	for _, c := range commands {
		name, args := program(c)
		switch {
		case noContent[filepath.Base(name)]:
		case filepath.Base(name) == "git" && len(args) > 0 && gitNoContent[args[0]]:
		default:
			return false
		}
	}
	return len(commands) > 0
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
func MarkCommandDownloads(env Env, command string) error {
	own := func(path string) bool {
		out, err := Outside(env, path)
		return err == nil && !out
	}
	if !NamesDownload(env.Workspace, command, own) {
		return nil
	}
	return MarkTaint(env, TaintDownloaded("bash"))
}
