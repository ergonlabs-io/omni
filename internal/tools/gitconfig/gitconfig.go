// Package gitconfig says which settings in a git config file make git run a
// program or read another file, and puts them back as they were. A git_write_grant
// lets a command write a repository's config, for git config, git remote add and git
// init, but config can also name what git runs later, outside any sandbox, as the
// person: core.hooksPath, an alias starting with !, a filter. The sandbox undoes such
// a setting after each command, and edit refuses to write one, both by Risky.
//
// It reads config the way git does, and refuses what git would refuse, or what it
// can't be sure it reads the same way: Parse fails, and the caller treats the whole
// file as changed. A setting that was there before is left alone, so whatever the
// person set themselves still works.
package gitconfig

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// rule matches a setting by its section, subsection and key, all but the
// subsection without regard to case, as git names them. sub is "" for none, "*" for
// any one, and "?" for either. key "*" is any key. leading means only a value that
// starts with ! (a shell command) or - (options for git, such as -c, which can set
// any of the rest).
type rule struct {
	section, sub, key string
	leading           bool
}

// rules is the one list of settings that make git run something or read another
// file. Each is a program, a command line, a path git runs from or includes, or a
// switch that lets one through, such as protocol.allow for ext::.
var rules = []rule{
	{section: "core", key: "hookspath"},
	{section: "core", key: "fsmonitor"},
	{section: "core", key: "sshcommand"},
	{section: "core", key: "pager"},
	{section: "core", key: "editor"},
	{section: "core", key: "askpass"},
	{section: "core", key: "gitproxy"},
	{section: "core", key: "alternaterefscommand"},
	{section: "sequence", key: "editor"},
	{section: "include", key: "path"},
	{section: "includeif", sub: "*", key: "path"},
	{section: "alias", sub: "?", key: "*", leading: true},
	{section: "pager", key: "*"},
	{section: "hook", sub: "*", key: "*"},
	{section: "filter", sub: "*", key: "clean"},
	{section: "filter", sub: "*", key: "smudge"},
	{section: "filter", sub: "*", key: "process"},
	{section: "diff", key: "external"},
	{section: "diff", sub: "*", key: "command"},
	{section: "diff", sub: "*", key: "textconv"},
	{section: "merge", sub: "*", key: "driver"},
	{section: "interactive", key: "difffilter"},
	{section: "credential", sub: "?", key: "helper"},
	{section: "difftool", sub: "*", key: "cmd"},
	{section: "difftool", sub: "*", key: "path"},
	{section: "mergetool", sub: "*", key: "cmd"},
	{section: "mergetool", sub: "*", key: "path"},
	{section: "man", sub: "*", key: "cmd"},
	{section: "man", sub: "*", key: "path"},
	{section: "browser", sub: "*", key: "cmd"},
	{section: "browser", sub: "*", key: "path"},
	{section: "guitool", sub: "*", key: "cmd"},
	{section: "gpg", sub: "?", key: "program"},
	{section: "gpg", sub: "*", key: "defaultkeycommand"},
	{section: "sendemail", sub: "?", key: "smtpserver"},
	{section: "sendemail", sub: "?", key: "sendmailcmd"},
	{section: "sendemail", sub: "?", key: "tocmd"},
	{section: "sendemail", sub: "?", key: "cccmd"},
	{section: "sendemail", sub: "?", key: "headercmd"},
	{section: "remote", sub: "*", key: "uploadpack"},
	{section: "remote", sub: "*", key: "receivepack"},
	{section: "remote", sub: "*", key: "vcs"},
	{section: "protocol", sub: "?", key: "allow"},
	{section: "uploadpack", key: "packobjectshook"},
	{section: "gc", key: "recentobjectshook"},
	{section: "tar", sub: "*", key: "command"},
	{section: "trailer", sub: "*", key: "command"},
	{section: "trailer", sub: "*", key: "cmd"},
	{section: "submodule", sub: "*", key: "update", leading: true},
	{section: "init", key: "templatedir"},
	{section: "instaweb", key: "httpd"},
}

// Entry is one setting in a file.
type Entry struct {
	Section string // lowercase
	Sub     string // as written: git compares it with case
	HasSub  bool
	Key     string // lowercase
	Value   string // unquoted; empty for a bare key, which git reads as true
	raw     string // the setting's own text, from its key to the end of its line
	line    int    // which of File.lines holds it
}

// Name is the setting's name as git config prints it.
func (e Entry) Name() string {
	if e.HasSub {
		return e.Section + "." + e.Sub + "." + e.Key
	}
	return e.Section + "." + e.Key
}

// Risky says whether git would run a program or read a file because of this setting.
func (e Entry) Risky() bool {
	return slices.ContainsFunc(rules, func(r rule) bool { return r.matches(e) })
}

func (r rule) matches(e Entry) bool {
	if e.Section != r.section || (r.key != "*" && e.Key != r.key) {
		return false
	}
	switch r.sub {
	case "":
		if e.HasSub {
			return false
		}
	case "*":
		if !e.HasSub {
			return false
		}
	}
	if r.leading {
		v := strings.TrimSpace(e.Value)
		return strings.HasPrefix(v, "!") || strings.HasPrefix(v, "-")
	}
	return true
}

// File is a parsed config file, line by line, so that one setting can be taken
// out with the rest left as written.
type File struct {
	lines   []line
	Entries []Entry
}

// line is one line of the file, with any lines a backslash joins to it. A line
// that holds a section header and then a setting keeps the header in head.
type line struct {
	text  string // all of it, with its line ending
	head  string // what comes before a setting on the same line, if there is one
	entry bool
}

// ErrSyntax means a file isn't config as git reads it, or not in a way this
// package is sure to read the same way.
var ErrSyntax = errors.New("not a git config file that can be checked")

// Parse reads a config file. An error means it can't be checked.
func Parse(data []byte) (*File, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	f := &File{}
	var section, sub string
	var hasSub, inSection bool
	text := string(data)
	n := 0
	for len(text) > 0 {
		// A backslash before the end of a line carries the line on.
		end := 0
		for {
			i := strings.IndexByte(text[end:], '\n')
			if i < 0 {
				end = len(text)
				break
			}
			end += i + 1
			body := strings.TrimSuffix(strings.TrimSuffix(text[:end], "\n"), "\r")
			if !strings.HasSuffix(body, "\\") || escapedBackslash(body) {
				break
			}
		}
		whole := text[:end]
		text = text[end:]
		n++
		rest := strings.TrimLeft(strings.TrimRight(whole, "\r\n"), " \t")
		l := line{text: whole}
		for strings.HasPrefix(rest, "[") {
			var err error
			section, sub, hasSub, rest, err = header(rest)
			if err != nil {
				return nil, fmt.Errorf("%w: line %d: %v", ErrSyntax, n, err)
			}
			inSection = true
			rest = strings.TrimLeft(rest, " \t")
		}
		if rest == "" || rest[0] == '#' || rest[0] == ';' {
			f.lines = append(f.lines, l)
			continue
		}
		if !inSection {
			return nil, fmt.Errorf("%w: line %d: a setting outside any section", ErrSyntax, n)
		}
		e, err := setting(rest)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", ErrSyntax, n, err)
		}
		e.Section, e.Sub, e.HasSub = section, sub, hasSub
		e.raw = strings.TrimRight(rest, "\r\n")
		e.line = len(f.lines)
		l.entry = true
		l.head = strings.TrimSuffix(strings.TrimRight(whole, "\r\n"), e.raw)
		f.lines = append(f.lines, l)
		f.Entries = append(f.Entries, e)
	}
	return f, nil
}

// escapedBackslash says the backslash a line ends in is itself escaped, so the
// line doesn't go on. Only an odd run of backslashes carries a line.
func escapedBackslash(s string) bool {
	run := len(s) - len(strings.TrimRight(s, "\\"))
	return run%2 == 0
}

// header reads [section], [section "sub"] or the old [section.sub], and returns
// what follows the bracket.
func header(s string) (section, sub string, hasSub bool, rest string, err error) {
	s = s[1:]
	i := 0
	for i < len(s) && (isAlnum(s[i]) || s[i] == '-' || s[i] == '.') {
		i++
	}
	name := strings.ToLower(s[:i])
	if name == "" {
		return "", "", false, "", errors.New("a section with no name")
	}
	s = s[i:]
	if strings.HasPrefix(s, "]") {
		if dot := strings.IndexByte(name, '.'); dot >= 0 {
			// The old form, which git reads as a subsection in lowercase.
			return name[:dot], name[dot+1:], true, s[1:], nil
		}
		return name, "", false, s[1:], nil
	}
	if strings.Contains(name, ".") {
		return "", "", false, "", errors.New("a section name with a dot and a subsection")
	}
	t := strings.TrimLeft(s, " \t")
	if len(t) == len(s) || !strings.HasPrefix(t, "\"") {
		return "", "", false, "", errors.New("a section header git can't read")
	}
	var b strings.Builder
	for j := 1; j < len(t); j++ {
		switch c := t[j]; c {
		case '\\':
			if j+1 >= len(t) || t[j+1] == '\n' || t[j+1] == '\r' {
				return "", "", false, "", errors.New("a subsection that doesn't end")
			}
			j++
			b.WriteByte(t[j])
		case '"':
			if j+1 >= len(t) || t[j+1] != ']' {
				return "", "", false, "", errors.New("a subsection not followed by ]")
			}
			return name, b.String(), true, t[j+2:], nil
		case '\n', '\r', 0:
			return "", "", false, "", errors.New("a subsection that doesn't end")
		default:
			b.WriteByte(c)
		}
	}
	return "", "", false, "", errors.New("a subsection that doesn't end")
}

// setting reads key, key = value or key followed by a comment.
func setting(s string) (Entry, error) {
	if !isAlpha(s[0]) {
		return Entry{}, errors.New("a setting whose name doesn't start with a letter")
	}
	i := 1
	for i < len(s) && (isAlnum(s[i]) || s[i] == '-') {
		i++
	}
	e := Entry{Key: strings.ToLower(s[:i])}
	rest := strings.TrimLeft(s[i:], " \t")
	switch {
	case rest == "", strings.TrimRight(rest, "\r\n") == "", rest[0] == '#', rest[0] == ';':
		return e, nil
	case rest[0] != '=':
		return Entry{}, errors.New("a setting with something other than = after its name")
	}
	v, err := value(rest[1:])
	if err != nil {
		return Entry{}, err
	}
	e.Value = v
	return e, nil
}

// value undoes git's quoting, as git does: quotes, the escapes git knows, a
// backslash that carries the line on, and a comment to the end of the line.
// Spaces at either end count only inside quotes.
func value(raw string) (string, error) {
	var out []byte
	quoted, keep := false, 0
	raw = strings.TrimLeft(raw, " \t")
scan:
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '\n' || (c == '\r' && i+1 < len(raw) && raw[i+1] == '\n') || (c == '\r' && i+1 == len(raw)):
			break scan
		case c == '"':
			quoted = !quoted
		case c == '\\':
			if i+1 >= len(raw) {
				return "", errors.New("a value ending in a backslash")
			}
			i++
			switch raw[i] {
			case '\n':
				continue
			case '\r':
				if i+1 < len(raw) && raw[i+1] == '\n' {
					i++
					continue
				}
				return "", errors.New("an escape git doesn't know")
			case 'n':
				out = append(out, '\n')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case '\\', '"':
				out = append(out, raw[i])
			default:
				return "", errors.New("an escape git doesn't know")
			}
		case !quoted && (c == '#' || c == ';'):
			break scan
		case c == 0:
			return "", errors.New("a NUL in a value")
		default:
			out = append(out, c)
		}
		if quoted || (c != ' ' && c != '\t') {
			keep = len(out)
		}
	}
	if quoted {
		return "", errors.New("a quote that doesn't end")
	}
	return string(out[:keep]), nil
}

func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isAlnum(c byte) bool { return isAlpha(c) || c >= '0' && c <= '9' }

// Change is a risky setting a file gained, or that changed, against another.
type Change struct {
	Name string
	// Before says the setting was there before with another value, which Undo
	// puts back.
	Before bool
}

// Changes lists the risky settings that are new in after or no longer what they
// were in before, by name, in the order after has them. A setting that was taken
// out, or some of whose values were, isn't one: git runs nothing more for that.
func Changes(before, after *File) []Change {
	var changes []Change
	seen := map[string]bool{}
	for _, e := range after.Entries {
		name := e.Name()
		if seen[name] || !e.Risky() {
			continue
		}
		seen[name] = true
		was, now := valuesOf(before, name), valuesOf(after, name)
		if !subsequence(now, was) {
			changes = append(changes, Change{Name: name, Before: len(was) > 0})
		}
	}
	return changes
}

// Risky is Changes against nothing: every risky setting in a file.
func Risky(f *File) []Change { return Changes(&File{}, f) }

func valuesOf(f *File, name string) []string {
	var values []string
	for _, e := range f.Entries {
		if e.Name() == name {
			values = append(values, e.Value)
		}
	}
	return values
}

// subsequence says every value in now was in was, in the same order: the last
// still wins as it did, or was already one of the person's.
func subsequence(now, was []string) bool {
	i := 0
	for _, v := range was {
		if i < len(now) && now[i] == v {
			i++
		}
	}
	return i == len(now)
}

// Undo returns after's text with the named settings as before had them: every
// value after has for each name taken out, and before's put back at the end, in
// sections of their own.
func Undo(before, after *File, changes []Change) []byte {
	names := map[string]bool{}
	for _, c := range changes {
		names[c.Name] = true
	}
	drop := map[int]bool{}
	for _, e := range after.Entries {
		if names[e.Name()] {
			drop[e.line] = true
		}
	}
	var out bytes.Buffer
	for i, l := range after.lines {
		switch {
		case !drop[i]:
			out.WriteString(l.text)
		case strings.TrimSpace(l.head) != "":
			// A header on the same line still holds what comes after it.
			out.WriteString(l.head + "\n")
		}
	}
	var last string
	for _, e := range before.Entries {
		if !names[e.Name()] {
			continue
		}
		if out.Len() > 0 && !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
			out.WriteByte('\n')
		}
		if h := headerOf(e); h != last {
			out.WriteString(h + "\n")
			last = h
		}
		out.WriteString("\t" + e.raw + "\n")
	}
	return out.Bytes()
}

func headerOf(e Entry) string {
	if !e.HasSub {
		return "[" + e.Section + "]"
	}
	sub := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(e.Sub)
	return "[" + e.Section + ` "` + sub + `"]`
}
