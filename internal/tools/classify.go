package tools

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// classifyCommand says what a shell command does to the world, as far as that
// can be read from its text. It is a judgment for retries and policy, not a
// security boundary: confinement is the sandbox's job.
//
// The default is Mutating. ReadOnly needs every command in the line to be one
// known to change nothing, in a form with no redirection or expansion that
// could make it do otherwise. External is a known way off the machine, or out
// of the workspace's control, anywhere in the line.
func classifyCommand(command string) Effect {
	commands, opaque := lexShell(command)
	for _, c := range commands {
		if reachesOut(c) {
			return External
		}
	}
	if opaque || len(commands) == 0 {
		return Mutating
	}
	for _, c := range commands {
		if !changesNothing(c) {
			return Mutating
		}
	}
	return ReadOnly
}

// simpleCommand is one command in a shell line.
type simpleCommand struct {
	words []string
	glob  bool // an unquoted glob, which can expand into flags
	// sep is what ended it: "&&", "||", ";", "|", "&", a line break, "(", ")", "`",
	// or "" at the end of the line.
	sep string
}

// lexShell splits a line into its commands, honouring quotes. opaque is true
// if the line has anything whose effect isn't in the words themselves:
// expansion, substitution, redirection, a subshell, or a background job. The
// text of a substitution still comes back as commands of its own, so what it
// runs can be seen.
func lexShell(s string) (commands []simpleCommand, opaque bool) {
	var cur simpleCommand
	var word strings.Builder
	inWord := false

	endWord := func() {
		if inWord {
			cur.words = append(cur.words, word.String())
			word.Reset()
			inWord = false
		}
	}
	endCommand := func(sep string) {
		endWord()
		if len(cur.words) > 0 {
			cur.sep = sep
			commands = append(commands, cur)
		}
		cur = simpleCommand{}
	}

	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case ' ', '\t':
			endWord()
		case '\n', ';':
			endCommand(string(c))
		case '|':
			if i+1 < len(s) && s[i+1] == '|' {
				i++
				endCommand("||")
			} else {
				endCommand("|")
			}
		case '&':
			if i+1 < len(s) && s[i+1] == '&' {
				i++
				endCommand("&&")
			} else {
				endCommand("&")
				opaque = true
			}
		case '(', ')', '`':
			opaque = true
			endCommand(string(c))
		case '<', '>':
			opaque = true
			endWord()
		case '$':
			opaque = true
			inWord = true
			word.WriteByte(c)
		case '#':
			if inWord {
				word.WriteByte(c)
				continue
			}
			for i < len(s) && s[i] != '\n' {
				i++
			}
			endCommand("\n")
		case '\\':
			inWord = true
			if i++; i < len(s) {
				word.WriteByte(s[i])
			}
		case '\'':
			inWord = true
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return commands, true
			}
			word.WriteString(s[i+1 : i+1+end])
			i += end + 1
		case '"':
			inWord = true
			closed := false
			for i++; i < len(s); i++ {
				if s[i] == '"' {
					closed = true
					break
				}
				if s[i] == '$' || s[i] == '`' {
					opaque = true
				}
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				word.WriteByte(s[i])
			}
			if !closed {
				return commands, true
			}
		case '{':
			// Brace expansion can make a word into anything, flags included.
			opaque = true
			inWord = true
			word.WriteByte(c)
		case '*', '?', '[':
			cur.glob = true
			inWord = true
			word.WriteByte(c)
		default:
			inWord = true
			word.WriteByte(c)
		}
	}
	endCommand("")
	return commands, opaque
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// program returns a command's name and arguments, past any assignments in
// front of it.
func program(c simpleCommand) (string, []string) {
	words := c.words
	for len(words) > 0 && assignment.MatchString(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return "", nil
	}
	return words[0], words[1:]
}

// launchers run the command given to them, so what matters is in their
// arguments.
var launchers = map[string]bool{
	"env": true, "nohup": true, "time": true, "command": true, "exec": true,
	"xargs": true, "timeout": true, "nice": true, "busybox": true,
}

// networkPrograms always leave the machine, or act on something beyond it.
var networkPrograms = map[string]bool{
	"curl": true, "wget": true, "ssh": true, "scp": true, "sftp": true, "rsync": true,
	"nc": true, "ncat": true, "telnet": true, "ftp": true, "gh": true,
	"aws": true, "gcloud": true, "az": true, "kubectl": true, "helm": true,
	"docker": true, "podman": true, "terraform": true, "sudo": true, "doas": true,
	"brew": true, "apt": true, "apt-get": true, "yum": true, "dnf": true, "pacman": true,
}

// networkSubcommands are the verbs that do the same for tools that are mostly
// local.
var networkSubcommands = map[string][]string{
	"git":   {"push", "pull", "fetch", "clone", "ls-remote"},
	"npm":   {"install", "i", "ci", "add", "publish", "update"},
	"pnpm":  {"install", "i", "add", "publish", "update"},
	"yarn":  {"install", "add", "publish", "upgrade"},
	"pip":   {"install", "download"},
	"pip3":  {"install", "download"},
	"cargo": {"install", "publish", "fetch", "update"},
	"go":    {"get", "install"},
}

// shellKeywords come before a command without changing which one it is. The
// lexer splits at the semicolons, so "then curl x" arrives as one command.
var shellKeywords = map[string]bool{
	"if": true, "then": true, "elif": true, "else": true, "while": true, "until": true,
	"do": true, "{": true, "!": true,
}

// shells run the text they are given.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}

func reachesOut(c simpleCommand) bool {
	words := c.words
	for len(words) > 0 && shellKeywords[words[0]] {
		words = words[1:]
	}
	name, args := program(simpleCommand{words: words})
	base := path.Base(name)
	if text, ok := shellText(base, args); ok {
		return classifyCommand(text) == External
	}
	if launchers[base] {
		for i, word := range args {
			if isNetwork(path.Base(word), args[i+1:]) {
				return true
			}
			if text, ok := shellText(path.Base(word), args[i+1:]); ok && classifyCommand(text) == External {
				return true
			}
		}
		return false
	}
	return isNetwork(base, args)
}

// shellText returns what a command hands to a shell to run, if it does.
func shellText(name string, args []string) (string, bool) {
	if name == "eval" {
		return strings.Join(args, " "), true
	}
	if !shells[name] {
		return "", false
	}
	for i, word := range args {
		if !strings.HasPrefix(word, "-") {
			return "", false
		}
		if !strings.HasPrefix(word, "--") && strings.IndexByte(word, 'c') >= 0 && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// gitValueOptions are git's global options that take the next word as a value.
var gitValueOptions = []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix"}

func isNetwork(name string, args []string) bool {
	if networkPrograms[name] {
		return true
	}
	verbs, ok := networkSubcommands[name]
	if !ok {
		return false
	}
	for i := 0; i < len(args); i++ {
		switch word := args[i]; {
		case name == "git" && slices.Contains(gitValueOptions, word):
			i++
		case strings.HasPrefix(word, "-"):
		default:
			return slices.Contains(verbs, word)
		}
	}
	return false
}

// readOnlyPrograms maps commands that change nothing to a check of their
// arguments. A nil check means there is no form of the command that writes.
var readOnlyPrograms = map[string]func(c simpleCommand, args []string) bool{
	"basename": nil, "cat": nil, "cmp": nil, "comm": nil, "cut": nil, "df": nil,
	"diff": nil, "dirname": nil, "du": nil, "echo": nil, "egrep": nil, "false": nil,
	"fgrep": nil, "grep": nil, "head": nil, "id": nil, "ls": nil, "nl": nil,
	"printf": nil, "pwd": nil, "readlink": nil, "realpath": nil, "stat": nil,
	"tail": nil, "tr": nil, "true": nil, "uname": nil, "wc": nil, "which": nil,
	"whoami": nil,

	"find": flagFree(func(w string) bool {
		return strings.HasPrefix(w, "-exec") || strings.HasPrefix(w, "-ok") ||
			w == "-delete" || strings.HasPrefix(w, "-fprint") || w == "-fls"
	}),
	"rg": flagFree(func(w string) bool {
		return strings.HasPrefix(w, "--pre") || strings.HasPrefix(w, "--hostname-bin")
	}),
	"sort": flagFree(func(w string) bool {
		return shortFlag(w, 'o') || longFlag(w, "--output") || longFlag(w, "--compress-program")
	}),
	"tree": flagFree(func(w string) bool { return shortFlag(w, 'o') }),
	"uniq": func(_ simpleCommand, args []string) bool {
		// A second file name is where uniq writes, and - is a file name.
		files := 0
		for _, w := range args {
			if w == "-" || !strings.HasPrefix(w, "-") {
				files++
			}
		}
		return files <= 1
	},
	"git": func(c simpleCommand, args []string) bool {
		// A global option such as -c can set a program to run, so the
		// subcommand must come first.
		if c.glob || len(args) == 0 || !slices.Contains(readOnlyGit, args[0]) {
			return false
		}
		return !slices.ContainsFunc(args[1:], func(w string) bool {
			return longFlag(w, "--output") || longFlag(w, "--ext-diff") ||
				longFlag(w, "--open-files-in-pager") || strings.HasPrefix(w, "-O")
		})
	},
}

var readOnlyGit = []string{
	"blame", "describe", "diff", "grep", "log", "ls-files", "rev-parse", "shortlog", "show", "status",
}

// flagFree checks arguments against flags that make a command write or run
// something. A glob could expand into one of them.
func flagFree(forbidden func(word string) bool) func(simpleCommand, []string) bool {
	return func(c simpleCommand, args []string) bool {
		return !c.glob && !slices.ContainsFunc(args, forbidden)
	}
}

// longFlag reports whether word is a long flag, or any abbreviation of one:
// git and GNU tools accept the shortest form that is unique, and which forms
// those are changes between versions.
func longFlag(word, flag string) bool {
	name, _, _ := strings.Cut(word, "=")
	return strings.HasPrefix(word, flag) || (len(name) > 2 && strings.HasPrefix(flag, name))
}

func shortFlag(word string, flag byte) bool {
	return strings.HasPrefix(word, "-") && !strings.HasPrefix(word, "--") &&
		strings.IndexByte(word, flag) >= 0
}

// changesNothing is exact about the name on purpose: an assignment in front
// or a path to some other program of the same name doesn't qualify.
func changesNothing(c simpleCommand) bool {
	check, known := readOnlyPrograms[c.words[0]]
	if !known {
		return false
	}
	return check == nil || check(c, c.words[1:])
}
