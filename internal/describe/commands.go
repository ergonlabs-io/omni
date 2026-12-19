package describe

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"strings"
	"unicode"
)

// An act is what one simple command does, in the terms a summary is put together from.
type act struct {
	kind  kind
	names []string // the files or folders it acts on, as the command names them
	to    string   // where a move, copy or download goes
	host  string   // the site a fetch or send reaches
	// hostport is host as omni's egress proxy names it, port and all.
	hostport string
	// files are what a send reads from this Mac and sends with it; filed says it
	// sends one whose name can't be shown plainly.
	files []string
	filed bool
}

type kind int

// The kinds, least to most a person would want to know of. A say only shows the agent
// some text of its own, and a look what is there; both are left out of a summary that
// has anything else in it.
const (
	say kind = iota
	look
	read
	search
	fetch
	makeDir
	makeFile
	makeDoc
	write
	appendTo
	copyTo
	rename
	move
	download
	send
	remove
)

// shellCommand is a whole command line in plain words, or false.
func shellCommand(command string) (string, bool) {
	acts, dir, ok := shellActs(command)
	if !ok {
		return "", false
	}
	return sentence(acts, dir)
}

// Hosts are the sites a bash call's command reads from or sends to, as host:port the
// way omni's egress proxy names them, when omni can say all of what the command does
// (so nothing else in it names a site); else none. The command is the call's
// arguments, as in Step, or the command itself.
func Hosts(command string) []string {
	if args, ok := object(command); ok {
		if command, ok = text(args, "command"); !ok {
			return nil
		}
	}
	acts, dir, ok := shellActs(command)
	if !ok {
		return nil
	}
	if _, ok := sentence(acts, dir); !ok {
		return nil
	}
	var out []string
	for _, a := range acts {
		if a.hostport != "" && !contains(out, a.hostport) {
			out = append(out, a.hostport)
		}
	}
	return out
}

// shellActs is what each part of a command line does, and the folder it moves to.
func shellActs(command string) ([]act, string, bool) {
	segs, ok := split(command)
	if !ok {
		return nil, "", false
	}
	dir := ""
	var acts []act
	for i, s := range segs {
		if s.join == "|" {
			// What a pipe feeds is only ever cut down or counted for the agent to see.
			if !filter(s.words) || s.out != "" {
				return nil, "", false
			}
			continue
		}
		if i+1 < len(segs) && segs[i+1].join == "|" && s.out != "" {
			return nil, "", false
		}
		if s.words[0] == "cd" {
			if len(s.words) != 2 || s.out != "" || !plainName(s.words[1]) {
				return nil, "", false
			}
			dir = s.words[1]
			continue
		}
		a, ok := one(s)
		if !ok {
			return nil, "", false
		}
		acts = append(acts, a)
	}
	return acts, dir, true
}

// filter says whether a command after a pipe only shows the agent less of, or a count
// of, what it is given.
func filter(words []string) bool {
	switch words[0] {
	case "head", "tail":
		return flagsOnly(words[1:], "ncqv", "n", "c")
	case "wc":
		return flagsOnly(words[1:], "lwcm")
	case "sort":
		// Not -o, which writes a file, nor -T or -S, which name a place or a size.
		return flagsOnly(words[1:], "rnufbdhMV")
	case "uniq":
		return flagsOnly(words[1:], "cdiu")
	case "grep":
		_, rest, ok := grepArgs(words[1:])
		return ok && len(rest) == 0
	}
	return false
}

// flagsOnly says whether words are all short flags of allowed, each of valued taking
// the next word (or written joined, as -n50), with numbers such as -50 allowed.
func flagsOnly(words []string, allowed string, valued ...string) bool {
	for i := 0; i < len(words); i++ {
		w := words[i]
		if !strings.HasPrefix(w, "-") || w == "-" {
			return false
		}
		f := strings.TrimPrefix(w, "-")
		if isNumber(f) {
			continue
		}
		joined := ""
		for _, v := range valued {
			if len(f) > len(v) && strings.HasPrefix(f, v) && isNumber(f[len(v):]) {
				joined = v
			}
		}
		if joined == "" && !only(f, allowed) {
			return false
		}
		for _, v := range valued {
			if v != "" && strings.HasPrefix(f, v) {
				if f == v {
					i++
					if i == len(words) {
						return false
					}
				}
				break
			}
		}
	}
	return true
}

// one is what a simple command does, or false.
func one(s segment) (act, bool) {
	w := s.words
	name, args := w[0], w[1:]
	if s.out != "" {
		// Only text the command makes itself may be written to a file.
		if name != "echo" && name != "printf" || !plainName(s.out) || s.out == "/dev/null" {
			return act{}, false
		}
		k := write
		if s.append {
			k = appendTo
		}
		return act{kind: k, names: []string{s.out}}, true
	}
	switch name {
	case "pwd", "date", "whoami":
		return act{kind: say}, len(args) == 0
	case "echo":
		return act{kind: say}, true
	case "printf":
		// printf -v sets a variable in place of showing anything: not a say.
		return act{kind: say}, len(args) == 0 || !strings.HasPrefix(args[0], "-v")
	case "ls":
		files, ok := operands(args, "laAhR1tSrFdGp")
		return act{kind: look, names: files}, ok
	case "find":
		// find walks from its first operands; a test that runs or deletes is refused.
		var roots []string
		for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			roots, args = append(roots, args[0]), args[1:]
		}
		for i := 0; i < len(args); i++ {
			switch args[i] {
			case "-name", "-iname", "-type", "-maxdepth", "-mindepth", "-size", "-mtime", "-newer", "-path":
				i++
				if i == len(args) {
					return act{}, false
				}
			case "-print":
			default:
				return act{}, false
			}
		}
		return act{kind: look, names: roots}, allPlain(roots)
	case "cat", "head", "tail", "wc", "file", "stat", "du":
		// Each with flags that only change what is shown: file -C writes, and -m
		// names a file it reads as its own.
		allowed := map[string]string{"cat": "nbsvetAu", "head": "ncqv", "tail": "ncqv", "wc": "lwcm", "file": "bhiLz", "stat": "Lx", "du": "shckaHL"}[name]
		var valued []string
		if name == "head" || name == "tail" {
			valued = []string{"n", "c"}
		}
		files, ok := operands(args, allowed, valued...)
		return act{kind: read, names: files}, ok && len(files) > 0
	case "grep", "rg":
		pattern, files, ok := grepArgs(args)
		_ = pattern
		return act{kind: search, names: files}, ok
	case "mkdir":
		files, ok := operands(args, "pv")
		return act{kind: makeDir, names: files}, ok && len(files) > 0
	case "touch":
		files, ok := operands(args, "c")
		return act{kind: makeFile, names: files}, ok && len(files) > 0
	case "rm":
		files, ok := operands(args, "rRfivd")
		return act{kind: remove, names: files}, ok && len(files) > 0
	case "rmdir":
		files, ok := operands(args, "pv")
		return act{kind: remove, names: files}, ok && len(files) > 0
	case "mv", "cp":
		// Never -t, which names the target first.
		files, ok := operands(args, map[string]string{"mv": "fivn", "cp": "fivnRrpaP"}[name])
		if !ok || len(files) < 2 {
			return act{}, false
		}
		// mv and cp can name their target first with -t; operands has refused that.
		a := act{kind: copyTo, names: files[:len(files)-1], to: files[len(files)-1]}
		if name == "mv" {
			a.kind = move
			// A rename only where the target can't be a folder the file goes into: it
			// is in the same folder and has a file's extension, as the source does.
			if len(a.names) == 1 && path.Dir(path.Clean(a.names[0])) == path.Dir(path.Clean(a.to)) && !strings.HasSuffix(a.to, "/") &&
				hasExt(a.names[0]) && hasExt(a.to) {
				a.kind = rename
			}
		}
		return a, true
	case "curl":
		return curl(args)
	case "wget":
		return wget(args)
	case "omni":
		if len(args) == 3 && args[0] == "doc" && args[1] == "read" && plainName(args[2]) {
			return act{kind: read, names: args[2:]}, true
		}
		// omni doc new makes only an empty .xlsx or .docx, and never over a file.
		if len(args) == 3 && args[0] == "doc" && args[1] == "new" && plainName(args[2]) && !strings.HasPrefix(args[2], "-") {
			switch strings.ToLower(path.Ext(args[2])) {
			case ".xlsx", ".docx":
				return act{kind: makeDoc, names: args[2:]}, true
			}
		}
	}
	return act{}, false
}

// operands are the words of a command that aren't flags, if every flag is a short
// one of allowed, and each of valued takes the next word. A long flag is refused: it
// may name a target, as --target-directory does.
func operands(args []string, allowed string, valued ...string) ([]string, bool) {
	var out []string
	flags := true
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case flags && a == "--":
			flags = false
		case flags && strings.HasPrefix(a, "-") && a != "-":
			f := a[1:]
			if isNumber(f) && contains(valued, "n") {
				continue
			}
			if !only(f, allowed) {
				return nil, false
			}
			for _, v := range valued {
				if v != "" && f == v {
					i++
					if i == len(args) {
						return nil, false
					}
				}
			}
		default:
			if !plainName(a) {
				return nil, false
			}
			out = append(out, a)
		}
	}
	return out, true
}

// grepArgs reads grep's words as short flags, a pattern and files.
// Every flag comes before the pattern, and is one that only changes what matches or
// how it is shown: after it, a word like --pre=prog would run a program.
func grepArgs(args []string) (pattern string, files []string, ok bool) {
	var rest []string
	ended := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" && !ended {
			ended = true
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" && !ended && len(rest) > 0 {
			return "", nil, false
		}
		if strings.HasPrefix(a, "-") && a != "-" && !ended && len(rest) == 0 {
			f := a[1:]
			if f == "e" || f == "m" || f == "A" || f == "B" || f == "C" {
				i++
				if i == len(args) {
					return "", nil, false
				}
				if f == "e" {
					rest = append(rest, args[i])
				}
				continue
			}
			if !only(f, "inrRlLcvwxFEHhsqoIu") && !isNumber(f) {
				return "", nil, false
			}
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) == 0 {
		return "", nil, false
	}
	return rest[0], rest[1:], allPlain(rest[1:])
}

// curl reads a fetch: one address, and flags known to change only what is shown or
// how long it waits, where it saves, or that it sends something.
func curl(args []string) (act, bool) {
	a := act{kind: fetch}
	var addr string
	for i := 0; i < len(args); i++ {
		w := args[i]
		takes := func() (string, bool) {
			i++
			if i == len(args) {
				return "", false
			}
			return args[i], true
		}
		switch {
		case w == "-o" || w == "--output":
			f, ok := takes()
			if !ok || !plainName(f) {
				return act{}, false
			}
			if f != "/dev/null" {
				a.kind, a.to = download, f
			}
		case w == "-O" || w == "--remote-name":
			a.kind = download
		case w == "-d" || w == "--data" || w == "--data-raw" || w == "--data-binary" || w == "--data-urlencode" ||
			w == "-F" || w == "--form" || w == "-T" || w == "--upload-file" || w == "--json":
			v, ok := takes()
			if !ok {
				return act{}, false
			}
			a.kind = send
			// curl reads a file for -T's value, an @ value, and a form field's @ or <.
			f, isFile := "", false
			switch {
			case w == "-T" || w == "--upload-file":
				f, isFile = v, true
			case w == "-F" || w == "--form":
				if _, val, cut := strings.Cut(v, "="); cut && (strings.HasPrefix(val, "@") || strings.HasPrefix(val, "<")) {
					f, isFile = val[1:], true
				} else if !cut || strings.ContainsAny(val, "@<") {
					a.filed = true
				}
			case strings.HasPrefix(v, "@"):
				f, isFile = v[1:], true
			case w == "--data-urlencode" && strings.Contains(v, "@"):
				a.filed = true
			}
			if isFile {
				if f, _, _ = strings.Cut(f, ";"); plainName(f) && f != "-" {
					a.files = append(a.files, f)
				} else {
					a.filed = true
				}
			}
		case w == "-X" || w == "--request":
			m, ok := takes()
			if !ok {
				return act{}, false
			}
			if m != "GET" && m != "HEAD" {
				a.kind = send
			}
		case w == "-H" || w == "--header" || w == "-A" || w == "--user-agent" || w == "-e" || w == "--referer":
			// A header can carry anything to the site, and -H @file sends a file's lines.
			v, ok := takes()
			if !ok {
				return act{}, false
			}
			a.kind = send
			if (w == "-H" || w == "--header") && strings.HasPrefix(v, "@") {
				a.filed = true
			}
		case w == "-m" || w == "--max-time" || w == "--connect-timeout" || w == "--retry" || w == "--max-redirs":
			if _, ok := takes(); !ok {
				return act{}, false
			}
		case w == "-w" || w == "--write-out":
			// What it prints, unless it reads a file (@) or writes one (%output).
			v, ok := takes()
			if !ok || strings.HasPrefix(v, "@") || strings.Contains(strings.ToLower(v), "%output") {
				return act{}, false
			}
		case strings.HasPrefix(w, "--"):
			switch w {
			case "--silent", "--show-error", "--location", "--fail", "--include", "--head", "--compressed":
			default:
				return act{}, false
			}
		case strings.HasPrefix(w, "-") && len(w) > 1:
			// Short flags run together, such as -sSL, of those that take nothing.
			for _, r := range w[1:] {
				if !strings.ContainsRune("sSLfiIk", r) {
					return act{}, false
				}
			}
		default:
			if addr != "" {
				return act{}, false
			}
			addr = w
		}
	}
	host, ok := webHost(addr)
	if !ok {
		return act{}, false
	}
	a.host = host
	a.hostport, _ = HostPort(addr)
	if carries(addr) {
		a.kind = send
	}
	if a.kind == send {
		a.to = ""
	}
	return a, true
}

// carries says an address sends something itself, in its query or fragment.
func carries(addr string) bool {
	u, err := url.Parse(addr)
	return err != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != ""
}

// wget reads a download: one address, and -q or -O file.
func wget(args []string) (act, bool) {
	a := act{kind: download}
	var addr string
	for i := 0; i < len(args); i++ {
		switch w := args[i]; {
		case w == "-q" || w == "--quiet":
		case w == "-O":
			i++
			if i == len(args) || !plainName(args[i]) {
				return act{}, false
			}
			if args[i] == "-" {
				a.kind = fetch
			} else {
				a.to = args[i]
			}
		case strings.HasPrefix(w, "-"):
			return act{}, false
		default:
			if addr != "" {
				return act{}, false
			}
			addr = w
		}
	}
	host, ok := webHost(addr)
	if carries(addr) {
		return act{}, false
	}
	a.host = host
	a.hostport, _ = HostPort(addr)
	return a, ok
}

// webHost is the site an http or https address is on, with a port only when it
// isn't the usual one. An address with a name and password in it, or a host that
// isn't plainly one, is refused.
func webHost(addr string) (string, bool) {
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return "", false
	}
	host := u.Hostname()
	if host == "" || strings.Trim(strings.ToLower(host), "abcdefghijklmnopqrstuvwxyz0123456789.-") != "" && net.ParseIP(host) == nil {
		return "", false
	}
	if p := u.Port(); p != "" && !(u.Scheme == "https" && p == "443" || u.Scheme == "http" && p == "80") {
		return net.JoinHostPort(host, p), true
	}
	return strings.ToLower(host), true
}

// HostPort is an http or https address's host and port, as omni's egress proxy names
// one (host:port), or false.
func HostPort(addr string) (string, bool) {
	u, err := url.Parse(addr)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "", false
	}
	if _, ok := webHost(addr); !ok {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port), true
}

// sentence puts a command's acts together, most telling first.
func sentence(acts []act, dir string) (string, bool) {
	var told []act
	looks := false
	for _, a := range acts {
		switch a.kind {
		case say:
		case look:
			looks = true
		default:
			told = append(told, a)
		}
	}
	if len(told) == 0 && !looks {
		// echo, pwd and the like show the agent words or a fact of its own, and look at
		// no file: saying they look at the folder would name what they never touch.
		return "Only show some text to the agent; nothing is changed", true
	}
	if len(told) == 0 {
		where := "this folder"
		if dir != "" {
			where = quote(dir)
		}
		for _, a := range acts {
			if len(a.names) == 1 {
				where = quote(a.names[0])
			}
		}
		return "Look at the files in " + where, true
	}
	// Acts of one kind in a row are said together: six renames are "Rename 6 files".
	type group struct {
		kind kind
		acts []act
	}
	var groups []group
	for _, a := range told {
		if n := len(groups); n > 0 && sameGroup(groups[n-1].kind, a.kind) {
			groups[n-1].acts = append(groups[n-1].acts, a)
			if a.kind == move {
				groups[n-1].kind = move
			}
			continue
		}
		groups = append(groups, group{a.kind, []act{a}})
	}
	if len(groups) > 3 {
		return "", false
	}
	parts := make([]string, len(groups))
	for i, g := range groups {
		p, ok := phrase(g.kind, g.acts, dir)
		if !ok {
			return "", false
		}
		if i > 0 {
			p = lowerFirst(p)
		}
		parts[i] = p
	}
	s := strings.Join(parts, ", then ")
	if len(parts) == 2 {
		s = parts[0] + " and " + parts[1]
	}
	return s, true
}

func sameGroup(a, b kind) bool {
	if a == b {
		return true
	}
	return (a == rename || a == move) && (b == rename || b == move)
}

// phrase says what a group of acts of one kind does.
func phrase(k kind, acts []act, dir string) (string, bool) {
	var names []string
	for _, a := range acts {
		names = append(names, a.names...)
	}
	in := ""
	if dir != "" {
		in = " in " + quote(dir)
	}
	switch k {
	case read:
		return "Read " + things(names, "file") + in, true
	case search:
		if len(names) == 0 {
			return "Search the text of files" + in, true
		}
		return "Search the text of " + things(names, "file") + in, true
	case fetch:
		return "Read a page from " + hosts(acts), true
	case download:
		to := ""
		if len(acts) == 1 && acts[0].to != "" {
			to = " to " + quote(acts[0].to)
		}
		return "Download a file from " + hosts(acts) + to, true
	case send:
		var files []string
		filed := false
		for _, a := range acts {
			files, filed = append(files, a.files...), filed || a.filed
		}
		switch {
		case filed && len(files) == 0:
			return "Send a file from your Mac to " + hosts(acts), true
		case filed:
			return "Send " + countOr(files, "the file ", "files") + " and more from your Mac to " + hosts(acts), true
		case len(files) > 0:
			return "Send " + countOr(files, "the file ", "files") + " from your Mac to " + hosts(acts), true
		}
		return "Send a request to " + hosts(acts), true
	case makeDir:
		return "Make " + countOr(names, "a folder ", "folders") + in, true
	case makeFile:
		return "Make " + countOr(names, "an empty file ", "empty files") + in, true
	case makeDoc:
		if len(names) != 1 {
			return "", false
		}
		what := "workbook "
		if strings.EqualFold(path.Ext(names[0]), ".docx") {
			what = "Word document "
		}
		return "Make a new, empty " + what + quote(names[0]) + in, true
	case write:
		return "Write " + things(names, "file") + in, true
	case appendTo:
		return "Add to " + things(names, "file") + in, true
	case copyTo:
		if len(acts) == 1 {
			return "Copy " + things(acts[0].names, "file") + " to " + quote(acts[0].to) + in, true
		}
		return fmt.Sprintf("Copy %d files%s", len(names), in), true
	case rename:
		if len(acts) == 1 {
			return "Rename " + quote(acts[0].names[0]) + " to " + quote(path.Base(acts[0].to)) + in, true
		}
		where := in
		if d := commonDir(acts); d != "" && d != "." {
			where = " in " + quote(d)
		}
		return fmt.Sprintf("Rename %d files%s", len(acts), where), true
	case move:
		to := acts[0].to
		for _, a := range acts {
			if a.to != to {
				return fmt.Sprintf("Move or rename %d files%s", len(names), in), true
			}
		}
		return "Move " + things(names, "file") + " to " + quote(to) + in, true
	case remove:
		return "Delete " + things(names, "file") + in + " for good, not to the Trash", true
	}
	return "", false
}

// commonDir is the folder every rename is in, or "".
func commonDir(acts []act) string {
	d := ""
	for i, a := range acts {
		x := path.Dir(path.Clean(a.names[0]))
		if i == 0 {
			d = x
		} else if x != d {
			return ""
		}
	}
	return d
}

func hosts(acts []act) string {
	var hs []string
	for _, a := range acts {
		if !contains(hs, a.host) {
			hs = append(hs, a.host)
		}
	}
	return joinAnd(hs)
}

// things names one thing, or counts many.
func things(names []string, noun string) string {
	switch len(names) {
	case 0:
		return noun + "s"
	case 1:
		return quote(names[0])
	}
	return fmt.Sprintf("%d %ss", len(names), noun)
}

func countOr(names []string, one, many string) string {
	if len(names) == 1 {
		return one + quote(names[0])
	}
	return fmt.Sprintf("%d %s", len(names), many)
}

func joinAnd(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func letters(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func allPlain(names []string) bool {
	for _, n := range names {
		if !plainName(n) {
			return false
		}
	}
	return true
}

// hasExt says a name ends in an extension, as a file's name does: "a.jpg", not "Sorted".
func hasExt(name string) bool {
	b := path.Base(name)
	i := strings.LastIndex(b, ".")
	return i > 0 && i < len(b)-1
}

// only says f is one or more flag letters, each of allowed.
func only(f, allowed string) bool {
	if f == "" || !letters(f) {
		return false
	}
	for _, r := range f {
		if !strings.ContainsRune(allowed, r) {
			return false
		}
	}
	return true
}
