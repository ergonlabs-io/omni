// Package gitconfig says which settings in a git config file make git run a
// program or read another file, or send the person's fetches and pushes somewhere
// else, and puts them back as they were. A git_write_grant lets a command write a
// repository's config, for git config, git clone and git init, but config can
// also name what git runs later, outside any sandbox, as the person: core.hooksPath,
// an alias starting with !, a filter. It can also name where git goes: a remote's
// url, which remote a push goes to, url.*.insteadOf, a proxy, or no checking of
// certificates: where git goes is the person's alone to say. The sandbox undoes
// such a setting after each command, and edit refuses to write one, both by Changes.
//
// It reads config the way git does, and refuses what git would refuse, or what it
// can't be sure it reads the same way: Parse fails, and the caller treats the whole
// file as changed. A setting that runs something and was there before is left alone,
// so whatever the person set themselves still works.
package gitconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// rule matches a setting by its section, subsection and key, all but the
// subsection without regard to case, as git names them. sub is "" for none, "*" for
// any one, and "?" for either. key "*" is any key. leading means only a value that
// starts with ! (a shell command) or - (options for git, such as -c, which can set
// any of the rest).
type rule struct {
	section, sub, key string
	leading           bool
	alias             bool // an alias: see sends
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
	// destination is where a remote fetches and pushes, and route picks the remote
	// a push or pull goes to: see Judge.
	destination
	route
	// submodule is where a submodule comes from. It counts only for one the
	// repository had: git submodule init copies a new one in.
	submodule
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
	{section: "alias", sub: "?", key: "*", alias: true},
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
	{section: "submodule", sub: "*", key: "url", kind: submodule},

	{section: "remote", key: "pushdefault", kind: route},
	{section: "branch", sub: "*", key: "pushremote", kind: route},
	{section: "branch", sub: "*", key: "remote", kind: route},
	{section: "push", key: "default", kind: route},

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
	v := strings.TrimSpace(e.Value)
	if r.leading || r.alias {
		if strings.HasPrefix(v, "!") || strings.HasPrefix(v, "-") {
			return true
		}
		return r.alias && sends(v)
	}
	return true
}

// network is the git commands that fetch or push, or say where to: an alias of one
// that names where, git up for git push somewhere, sends the person's work there.
var network = []string{"push", "fetch", "pull", "clone", "ls-remote", "remote", "submodule", "send-pack", "fetch-pack", "archive", "request-pull", "bundle", "config", "branch"}

// sends says an alias, git's words after its name, pushes or fetches somewhere it
// names, sets where git goes, or runs a program of its own on the other side.
func sends(v string) bool {
	words := strings.Fields(strings.NewReplacer(`"`, " ", "'", " ", `\`, " ").Replace(v))
	if len(words) == 0 {
		return false
	}
	for _, w := range words {
		for _, opt := range []string{"--upload-pack", "--receive-pack", "--exec", "--set-upstream-to", "--track", "--config"} {
			if strings.HasPrefix(w, opt) {
				return true
			}
		}
	}
	verb := words[0]
	switch verb {
	case "clone":
		if slices.Contains(words, "-u") || slices.Contains(words, "-c") {
			return true
		}
	case "branch", "checkout", "switch":
		if slices.Contains(words, "-u") || slices.Contains(words, "-t") {
			return true
		}
	}
	if !slices.Contains(network, verb) || verb == "branch" {
		return false
	}
	return slices.ContainsFunc(words[1:], func(w string) bool { return !strings.HasPrefix(w, "-") })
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
// were in before, by name, in the order after has them, then those before had. A
// setting that runs something and was taken out, or some of whose values were, isn't
// one: git runs nothing more for that. Where git fetches and pushes is another
// matter: see Judge. path is where the file is, which says where core.worktree may
// point: "" lets it point nowhere new.
func Changes(before, after *File, path string) []Change {
	return Judge{Path: path}.Changes(before, after)
}

// Judge says how a config file's changes are judged. Where a repository fetches and
// pushes is the person's to say: a remote's url, pushurl, fetch, push and mirror,
// and which remote a branch, a push or a pull goes to. So in a repository's config
// any change to those counts, a remote added, changed, renamed or taken out alike,
// with two exceptions that send nothing anywhere new: a branch that had no remote
// given the one git takes anyway, origin or the repository itself, as git push -u
// origin and git checkout -b do; and a deleted branch's settings going with it. In
// config.worktree, which git reads with config, none of those settings can change at
// all. A repository a command made, by git clone or git init, is the command's own:
// its config can say where it goes.
type Judge struct {
	// Path is where the file is, for core.worktree.
	Path string
	// New says the file is the config of a repository that wasn't there before.
	New bool
	// Worktree says the file is a config.worktree.
	Worktree bool
	// Other is the file git reads with this one, as it was before: a config.worktree
	// for config, and the repository's config for a config.worktree. Nil for none.
	Other *File
	// Branch says whether the repository has a branch of that name now. Nil says
	// every branch is there.
	Branch func(name string) bool
}

// For is how the config file at path is judged when it is edited in place: as the
// config of a repository that is there, read with its other file, as it is now.
func For(path string) Judge {
	j := Judge{Path: path, Worktree: IsWorktreeFile(path)}
	gitDir := filepath.Dir(path)
	other := filepath.Join(gitDir, "config.worktree")
	if j.Worktree {
		other = filepath.Join(CommonDir(gitDir), "config")
	}
	if data, err := os.ReadFile(other); err == nil {
		if f, err := Parse(data); err == nil {
			j.Other = f
		}
	}
	j.Branch = func(name string) bool { return HasBranch(gitDir, name) }
	return j
}

// maxInclude is how deep git follows include.path, as git does.
const maxInclude = 10

// Includes lists the files git reads with the config file at path, through
// include.path and includeIf.*.path, whatever the condition, followed as deep as git
// goes: a relative path is from the directory of the file that names it, and ~ is
// home. A relative one is joined as written, not cleaned, since the system resolves
// .. after any link before it, as git leaves it to: see the sandbox's kernelWalk. A
// file that isn't there, or can't be read, is listed all the same, since it can be
// made.
func Includes(path, home string) []string {
	var out []string
	depth := map[string]int{path: 0}
	var follow func(file string, d int)
	follow = func(file string, d int) {
		if d >= maxInclude {
			return
		}
		data, err := readSmall(file)
		if err != nil {
			return
		}
		f, err := Parse(data)
		if err != nil {
			return
		}
		for _, e := range f.Entries {
			if e.Key != "path" || (e.Section != "include" && e.Section != "includeif") || e.Value == "" {
				continue
			}
			to := resolveInclude(e.Value, file, home)
			if to == "" {
				continue
			}
			// Reached again nearer the top, it is followed deeper this time.
			if was, ok := depth[to]; ok && was <= d+1 {
				continue
			}
			if _, ok := depth[to]; !ok {
				out = append(out, to)
			}
			depth[to] = d + 1
			follow(to, d+1)
		}
	}
	follow(path, 0)
	return out
}

// resolveInclude is where git looks for an include's value in file. ~user is
// followed only for the user omni runs as, whose home is home.
func resolveInclude(value, file, home string) string {
	if strings.HasPrefix(value, "~") {
		name, rest, _ := strings.Cut(value[1:], "/")
		if name != "" && (currentUser() == "" || name != currentUser()) {
			return ""
		}
		if home == "" {
			return ""
		}
		// As written, not cleaned: .. is the system's to take, after any link.
		return strings.TrimSuffix(home, "/") + "/" + rest
	}
	if filepath.IsAbs(value) {
		return value
	}
	// The file's folder as git cuts it, at its last separator, not cleaned.
	return file[:strings.LastIndex(file, "/")+1] + value
}

// currentUser is the name omni runs as.
func currentUser() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.Username
}

// readSmall reads a file a command may have put anything at: not a FIFO, and no
// more than git config could be.
func readSmall(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFile {
		return nil, errors.New("too big")
	}
	return data, nil
}

// maxFile bounds what is read of a config file.
const maxFile = 1 << 20

// IsWorktreeFile says path is a config.worktree, in either case.
func IsWorktreeFile(path string) bool {
	return strings.EqualFold(filepath.Base(path), "config.worktree")
}

// CommonDir is the git directory whose config a git directory reads: its own, or for
// a linked worktree the one its commondir names.
func CommonDir(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return gitDir
	}
	common := strings.TrimSpace(string(data))
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	return filepath.Clean(common)
}

// HasBranch says the repository whose git directory is gitDir has a branch of that
// name, loose or packed. Where that can't be told, as with reftable, it says yes.
func HasBranch(gitDir, name string) bool {
	common := CommonDir(gitDir)
	if !filepath.IsLocal(name) {
		return true
	}
	if _, err := os.Lstat(filepath.Join(common, "refs", "heads", name)); err == nil {
		return true
	}
	if _, err := os.Lstat(filepath.Join(common, "reftable")); err == nil {
		return true
	}
	packed, err := os.ReadFile(filepath.Join(common, "packed-refs"))
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	for _, line := range strings.Split(string(packed), "\n") {
		if _, ref, ok := strings.Cut(strings.TrimSpace(line), " "); ok && ref == "refs/heads/"+name {
			return true
		}
	}
	return false
}

// Where says the setting named, as Change names it, is one of where git fetches
// and pushes: a remote's, or which remote a push or pull goes to.
func Where(name string) bool {
	section, sub, key := split(name)
	r, ok := Entry{Section: section, Sub: sub, HasSub: sub != "", Key: key}.rule()
	return ok && r.lasting()
}

func (r rule) lasting() bool { return r.kind == destination || r.kind == route }

// Changes is Changes, judged by j.
func (j Judge) Changes(before, after *File) []Change {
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
		past, now := valuesOf(before, name), valuesOf(after, name)
		switch r.kind {
		case destination, route:
			if j.free(e, past, now) {
				continue
			}
		case submodule:
			// git submodule init copies a new one in from .gitmodules, which is fine.
			if !hasSub(before, "submodule", e.Sub) || subsequence(now, past) {
				continue
			}
		case worktree:
			if allInside(now, past, j.Path) {
				continue
			}
		default:
			if subsequence(now, past) {
				continue
			}
		}
		add(name, past)
	}
	// Where git goes taken out counts too: a pushurl gone sends pushes to the url.
	for _, e := range before.Entries {
		name := e.Name()
		if r, risky := e.rule(); seen[name] || !risky || !r.lasting() {
			continue
		}
		if past, now := valuesOf(before, name), valuesOf(after, name); !j.free(e, past, now) {
			add(name, past)
		}
	}
	// What git push -u writes with a remote goes with it, so a branch isn't left
	// half set up.
	for _, c := range slices.Clone(changes) {
		if section, sub, key := split(c.Name); section == "branch" && key == "remote" {
			name := "branch." + sub + ".merge"
			if past, now := valuesOf(before, name), valuesOf(after, name); !slices.Equal(now, past) {
				add(name, past)
			}
		}
	}
	return changes
}

// free says a setting of where git goes, which had past and has now, sends nothing
// anywhere the person didn't send it.
func (j Judge) free(e Entry, past, now []string) bool {
	switch {
	case slices.Equal(now, past):
		return true
	case j.Worktree:
		return false
	case j.New:
		return true
	case e.Section != "branch" || !e.HasSub:
		return false
	case e.Key == "remote" && len(past) == 0 && len(now) == 1 && (now[0] == "origin" || now[0] == ".") &&
		(j.Other == nil || len(valuesOf(j.Other, e.Name())) == 0):
		// Where a branch with no remote of its own goes anyway.
		return true
	case len(now) == 0 && j.Branch != nil && !j.Branch(e.Sub):
		// git branch -d takes its settings with it.
		return true
	}
	return false
}

// Undo is Undo.
func (j Judge) Undo(before, after *File, changes []Change) []byte {
	return Undo(before, after, changes)
}

// split takes a setting's name apart: section, subsection, key.
func split(name string) (section, sub, key string) {
	i, k := strings.IndexByte(name, '.'), strings.LastIndexByte(name, '.')
	if i == k {
		return name[:i], "", name[k+1:]
	}
	return name[:i], name[i+1 : k], name[k+1:]
}

// hasSub says f has a setting in the section and subsection.
func hasSub(f *File, section, sub string) bool {
	return slices.ContainsFunc(f.Entries, func(e Entry) bool { return e.Section == section && e.HasSub && e.Sub == sub })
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
