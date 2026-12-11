// Package gitconfig says which settings in a git config file make git run a
// program or read another file, or send the person's fetches and pushes somewhere
// else, and puts them back as they were. A git_write_grant lets a command write a
// repository's config, for git config, git remote add and git init, but config can
// also name what git runs later, outside any sandbox, as the person: core.hooksPath,
// an alias starting with !, a filter. It can also name where git goes: a remote's
// url, url.*.insteadOf, a proxy, or no checking of certificates. The sandbox undoes
// such a setting after each command, and edit refuses to write one, both by Changes.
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
	"path/filepath"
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
	kind              kind
}

// kind is what a rule's setting does, which decides when a new one counts.
type kind int

const (
	// runs is a program, a command line or a file git reads: any new one counts.
	runs kind = iota
	// redirects sends git somewhere other than where the person's settings say, or
	// lets it go there unchecked: any new one counts.
	redirects
	// destination is where one remote, or submodule, fetches and pushes. It counts
	// only for one the repository had when the session first saw it: git remote
	// add, a clone or git submodule init makes a new one. A remote taken out and
	// put back is still that remote, and gets back where it went.
	destination
	// route picks the remote a plain git push or pull goes to. It counts when it
	// names a remote the repository didn't have when the session first saw it, so
	// that a remote added since, in this command or any before, can't take the
	// person's next push. A remote that goes only where one of those went, as after
	// git remote rename, is as good as it. A repository with no remotes then has none
	// to take: a clone or git init makes its own.
	route
	// worktree is core.worktree, where git checks files out. It counts unless it is
	// in a submodule's config and inside the working tree of the repository that
	// holds the submodule, which is where git submodule puts it, links followed.
	worktree
)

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
	{section: "imap", key: "tunnel"},
	{section: "lfs", sub: "*", key: "path"}, // lfs.customtransfer.<name>.path
	{section: "lfs", sub: "*", key: "clean"},
	{section: "lfs", sub: "*", key: "smudge"},

	{section: "url", sub: "*", key: "insteadof", kind: redirects},
	{section: "url", sub: "*", key: "pushinsteadof", kind: redirects},
	{section: "http", sub: "?", key: "proxy", kind: redirects},
	{section: "remote", sub: "*", key: "proxy", kind: redirects},
	{section: "http", sub: "?", key: "sslverify", kind: redirects},
	{section: "http", sub: "?", key: "sslcainfo", kind: redirects},
	{section: "http", sub: "?", key: "sslcapath", kind: redirects},
	{section: "http", sub: "?", key: "extraheader", kind: redirects},
	{section: "http", sub: "?", key: "cookiefile", kind: redirects},
	{section: "http", sub: "?", key: "savecookies", kind: redirects},
	{section: "http", sub: "?", key: "curloptresolve", kind: redirects},
	{section: "http", sub: "?", key: "sslcert", kind: redirects},
	{section: "http", sub: "?", key: "sslkey", kind: redirects},
	{section: "http", sub: "?", key: "proxysslcert", kind: redirects},
	{section: "http", sub: "?", key: "proxysslkey", kind: redirects},
	{section: "http", sub: "?", key: "proxysslcainfo", kind: redirects},
	{section: "http", sub: "?", key: "followredirects", kind: redirects},
	{section: "credential", sub: "?", key: "usehttppath", kind: redirects},
	{section: "credential", sub: "?", key: "username", kind: redirects},
	{section: "lfs", key: "url", kind: redirects},
	{section: "lfs", key: "pushurl", kind: redirects},
	{section: "remote", sub: "*", key: "lfsurl", kind: redirects},
	{section: "remote", sub: "*", key: "lfspushurl", kind: redirects},
	{section: "sendemail", sub: "?", key: "to", kind: redirects},
	{section: "sendemail", sub: "?", key: "cc", kind: redirects},
	{section: "sendemail", sub: "?", key: "bcc", kind: redirects},

	{section: "remote", sub: "*", key: "url", kind: destination},
	{section: "remote", sub: "*", key: "pushurl", kind: destination},
	{section: "remote", sub: "*", key: "push", kind: destination},
	{section: "remote", sub: "*", key: "mirror", kind: destination},
	{section: "remote", sub: "*", key: "fetch", kind: destination},
	// git submodule init copies a new one in from .gitmodules, which is fine.
	{section: "submodule", sub: "*", key: "url", kind: destination},

	{section: "remote", key: "pushdefault", kind: route},
	{section: "branch", sub: "*", key: "pushremote", kind: route},
	{section: "branch", sub: "*", key: "remote", kind: route},

	{section: "core", key: "worktree", kind: worktree},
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

// Risky says whether git would run a program or read a file because of this
// setting, or go somewhere else: whether it is one Changes looks at.
func (e Entry) Risky() bool {
	_, ok := e.rule()
	return ok
}

func (e Entry) rule() (rule, bool) {
	i := slices.IndexFunc(rules, func(r rule) bool { return r.matches(e) })
	if i < 0 {
		return rule{}, false
	}
	return rules[i], true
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
// path is where the file is, which says where core.worktree may point: "" lets it
// point nowhere new. Where git fetches and pushes is judged against before alone:
// Judge has a lasting baseline.
func Changes(before, after *File, path string) []Change {
	return Judge{Path: path}.Changes(before, after)
}

// Judge judges a config file's changes against the file as the session first saw
// it, for where git fetches and pushes, so that two commands can't do what one
// can't: one adding a remote, the next sending the person's pushes to it. What runs
// a program is judged against before alone, so a setting the person made since is
// theirs.
type Judge struct {
	// Base is the file as the session first saw it, nil for before.
	Base *File
	// Remotes are the files that say which remotes and submodules the repository
	// had when the session first saw it, Base among them: a config.worktree's own,
	// and its repository's config, which git reads with it. Nil is Base alone.
	Remotes []*File
	// Path is where the file is, for core.worktree.
	Path string
}

// view is before with where git goes as Base has it: what is judged against, and
// what Undo puts back.
func (j Judge) view(before *File) *File {
	if j.Base == nil {
		return before
	}
	v := &File{}
	for _, e := range before.Entries {
		if r, ok := e.rule(); !ok || !r.lasting() {
			v.Entries = append(v.Entries, e)
		}
	}
	for _, e := range j.Base.Entries {
		if r, ok := e.rule(); ok && r.lasting() {
			v.Entries = append(v.Entries, e)
		}
	}
	return v
}

func (r rule) lasting() bool { return r.kind == destination || r.kind == route }

// Changes is Changes, judged by j.
func (j Judge) Changes(before, after *File) []Change {
	was := j.view(before)
	known := j.known(before)
	var changes []Change
	seen := map[string]bool{}
	add := func(name string, past []string) {
		if !seen[name] {
			seen[name] = true
			changes = append(changes, Change{Name: name, Before: len(past) > 0})
		}
	}
	for _, e := range after.Entries {
		name := e.Name()
		r, risky := e.rule()
		if seen[name] || !risky {
			continue
		}
		past, now := valuesOf(was, name), valuesOf(after, name)
		if subsequence(now, past) {
			continue
		}
		switch r.kind {
		case destination:
			if !known.had(e.Section, e.Sub) && !known.takesOrigin(after, e) {
				continue
			}
		case route:
			if len(known.remotes) == 0 || known.allGo(after, now, past) {
				continue
			}
		case worktree:
			if allInside(now, past, j.Path) {
				continue
			}
		}
		add(name, past)
	}
	// What git push -u writes with a remote goes with it, so a branch isn't left
	// half set up. A new origin goes whole: it is where git goes with no remote set.
	for _, c := range slices.Clone(changes) {
		section, sub, key := split(c.Name)
		switch {
		case section == "branch" && key == "remote":
			name := "branch." + sub + ".merge"
			if past := valuesOf(was, name); !subsequence(valuesOf(after, name), past) {
				add(name, past)
			}
		case section == "remote" && sub == "origin" && !known.had("remote", "origin"):
			for _, e := range after.Entries {
				if e.Section == "remote" && e.HasSub && e.Sub == "origin" {
					add(e.Name(), valuesOf(was, e.Name()))
				}
			}
		}
	}
	return changes
}

// Undo is Undo, putting back where git goes as j's Base had it.
func (j Judge) Undo(before, after *File, changes []Change) []byte {
	return Undo(j.view(before), after, changes)
}

// split takes a setting's name apart: section, subsection, key.
func split(name string) (section, sub, key string) {
	i, k := strings.IndexByte(name, '.'), strings.LastIndexByte(name, '.')
	if i == k {
		return name[:i], "", name[k+1:]
	}
	return name[:i], name[i+1 : k], name[k+1:]
}

// knownSet is what the repository had when the session first saw it: its remotes
// and submodules by name, and every URL a remote of it fetched or pushed from.
type knownSet struct {
	remotes, submodules map[string]bool
	urls                map[string]bool
}

func (j Judge) known(before *File) knownSet {
	files := j.Remotes
	if files == nil {
		files = []*File{j.Base}
		if j.Base == nil {
			files = []*File{before}
		}
	}
	k := knownSet{remotes: map[string]bool{}, submodules: map[string]bool{}, urls: map[string]bool{}}
	for _, f := range files {
		if f == nil {
			continue
		}
		for _, e := range f.Entries {
			switch {
			case e.Section == "remote" && e.HasSub:
				k.remotes[e.Sub] = true
				if e.Key == "url" || e.Key == "pushurl" {
					k.urls[e.Value] = true
				}
			case e.Section == "submodule" && e.HasSub:
				k.submodules[e.Sub] = true
			}
		}
	}
	return k
}

func (k knownSet) had(section, sub string) bool {
	if section == "submodule" {
		return k.submodules[sub]
	}
	return k.remotes[sub]
}

// takesOrigin says a setting is of a new remote called origin, in a repository that
// had remotes but none of that name, going somewhere none of them went. A branch
// with no remote of its own fetches from origin, so it would take those.
func (k knownSet) takesOrigin(f *File, e Entry) bool {
	return e.Section == "remote" && e.Sub == "origin" && len(k.remotes) > 0 && !k.goesAsKnown(f, "origin")
}

// allGo says every value now has that past hadn't is the local repository, ".",
// or a remote that goes only where the repository's remotes went.
func (k knownSet) allGo(f *File, now, past []string) bool {
	for _, v := range now {
		if !slices.Contains(past, v) && v != "." && !k.remotes[v] && !k.goesAsKnown(f, v) {
			return false
		}
	}
	return true
}

// goesAsKnown says remote name in f has a url, and fetches and pushes only where a
// remote the repository had did.
func (k knownSet) goesAsKnown(f *File, name string) bool {
	urls := valuesOf(f, "remote."+name+".url")
	if len(urls) == 0 {
		return false
	}
	for _, u := range append(urls, valuesOf(f, "remote."+name+".pushurl")...) {
		if !k.urls[u] {
			return false
		}
	}
	return true
}

// Risky is Changes against nothing: every risky setting in a file.
func Risky(f *File) []Change { return Changes(&File{}, f, "") }

// allInside says every value now has that past hadn't is a path inside the working
// tree of the repository whose git directory holds the submodule config at path:
// what git submodule writes into .git/modules/<name>/config. A relative value is
// from that git directory, as git takes it. Links are followed, on both, as far as
// they lead: a link inside the tree can lead out of it. A repository's own config,
// .git/config, gets no new one at all: its working tree is where it is.
func allInside(now, past []string, path string) bool {
	top := TopOf(path)
	if top == "" {
		return false
	}
	gitDir := filepath.Dir(path)
	if strings.EqualFold(filepath.Base(gitDir), ".git") && filepath.Dir(gitDir) == top {
		return !slices.ContainsFunc(now, func(v string) bool { return !slices.Contains(past, v) })
	}
	realTop := resolve(top)
	for _, v := range now {
		if slices.Contains(past, v) {
			continue
		}
		if !filepath.IsAbs(v) {
			v = filepath.Join(gitDir, v)
		}
		for _, at := range []struct{ top, v string }{{top, filepath.Clean(v)}, {realTop, resolve(v)}} {
			if at.v == at.top || !strings.HasPrefix(at.v, at.top+string(filepath.Separator)) {
				return false
			}
			if rel, _ := filepath.Rel(at.top, at.v); strings.EqualFold(strings.SplitN(rel, string(filepath.Separator), 2)[0], ".git") {
				return false
			}
		}
	}
	return true
}

// resolve follows the links in path as far as it exists, and keeps the rest as
// written.
func resolve(path string) string {
	path = filepath.Clean(path)
	tail := ""
	for dir := path; ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, tail)
		}
		if dir == filepath.Dir(dir) {
			return path
		}
		tail = filepath.Join(filepath.Base(dir), tail)
	}
}

// TopOf returns the working tree a config at path belongs to: the directory that
// holds the first .git on the path, in any case, since macOS folds it. A config
// that isn't in a .git has no working tree here, so the result is "".
func TopOf(path string) string {
	if path == "" {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(path)), "/")
	for i, part := range parts[:len(parts)-1] {
		if strings.EqualFold(part, ".git") && i > 0 {
			return filepath.FromSlash(strings.Join(parts[:i], "/"))
		}
	}
	return ""
}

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
