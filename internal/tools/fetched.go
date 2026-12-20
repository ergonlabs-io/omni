package tools

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
)

// maxFetchedMarks is how many files one command's fetches may mark.
const maxFetchedMarks = 256

// fetches is what a command fetches with curl or wget, as its text says: the files
// it names as outputs and the folders a file it doesn't name lands in. After the
// command ends, each of those files it changed gets the download mark a browser
// would leave, so that Finder asks before opening it and whatever reads it later is
// taken as outside content (downloadmark).
//
// It is a best effort that follows the common forms (-o, -O, -J, --output-dir,
// wget's -O and -P, its default name, > and tee): a command can always fetch in a
// way its text doesn't show, and then what it wrote stays unmarked, as before.
type fetches struct {
	started time.Time
	root    string   // the session's folder: a folder's files are marked only inside it
	files   []string // outputs named, as absolute paths
	folders []string // folders an unnamed output lands in
	origin  string   // the one address fetched, for the freedesktop mark
	program string   // curl or wget, as the quarantine mark's agent
}

// fetchesOf reads a command's text for what it fetches, from dir. Nil if it runs no
// curl or wget.
func fetchesOf(dir, command string) *fetches {
	text := strings.ReplaceAll(command, "\\\n", "")
	commands, _ := lexShell(text)
	f := &fetches{started: changeClockNow(), root: filepath.Clean(dir)}
	cwd := filepath.Clean(dir)
	var origins []string
	fetched, rerouted := false, false
	for _, c := range commands {
		// A proxy, or a curlrc or wgetrc of the line's choosing, set in the line.
		rerouted = rerouted || slices.ContainsFunc(c.words, rerouteAssignment.MatchString)
		words := withoutPrefixes(c.words)
		if len(words) == 0 {
			continue
		}
		at := func(p string) string {
			p = expandHome(p)
			if filepath.IsAbs(p) {
				return filepath.Clean(p)
			}
			return filepath.Join(cwd, p)
		}
		switch filepath.Base(words[0]) {
		case "cd":
			// A cd that can't be followed leaves the folder as it was: what it
			// fetches after that goes unmarked, as for any form this doesn't read.
			if len(words) == 2 && !unfollowable(words[1]) {
				cwd = at(words[1])
			}
		case "curl":
			fetched = true
			f.program = "curl"
			rerouted = rerouted || reroutes(words[1:], curlReroutes, "xKH", false)
			files, folder, urls := curlOutputs(words[1:])
			for _, o := range files {
				f.files = append(f.files, at(o))
			}
			if folder != "" {
				f.folders = append(f.folders, at(folder))
			}
			origins = append(origins, urls...)
		case "wget":
			fetched = true
			f.program = "wget"
			rerouted = rerouted || reroutes(words[1:], wgetReroutes, "ei", true)
			files, folder, urls := wgetOutputs(words[1:])
			for _, o := range files {
				f.files = append(f.files, at(o))
			}
			if folder != "" {
				f.folders = append(f.folders, at(folder))
			}
			origins = append(origins, urls...)
		case "tee":
			for _, w := range words[1:] {
				if !strings.HasPrefix(w, "-") {
					f.files = append(f.files, at(w))
				}
			}
		}
	}
	if !fetched {
		return nil
	}
	// What the line writes with > is taken as in the folder it ends in, which is
	// right for the usual curl url > file, after a cd or not. Anything else the line
	// writes that way is marked too: a mark on a file that wasn't fetched only makes
	// what reads it count as outside content.
	f.redirects(text, cwd)
	// The origin says where the bytes came from, so it is left off when the line
	// says they came some other way than from the address it names.
	if len(origins) == 1 && !rerouted {
		f.origin = origins[0]
	}
	return f
}

// curlReroutes and wgetReroutes are the long options with which what is fetched
// comes from somewhere other than the address on the line: another host, proxy, name
// server, socket or interface, a Host header, or options and addresses read from a
// file. A ~/.curlrc, ~/.wgetrc or proxy variable set by an earlier command isn't
// seen: the origin is a hint for the person, and quarantine is written regardless.
var (
	curlReroutes = []string{
		"--connect-to", "--resolve", "--proxy", "--proxy1.0", "--preproxy", "--socks4", "--socks4a", "--socks5", "--socks5-hostname",
		"--config", "--header", "--next", "--unix-socket", "--abstract-unix-socket", "--doh-url", "--dns-servers", "--interface",
	}
	wgetReroutes = []string{"--execute", "--config", "--input-file", "--header", "--base"}
)

// rerouteAssignment is a variable that sends a fetch elsewhere, or reads its options
// from a file, set on the line or exported in it.
var rerouteAssignment = regexp.MustCompile(`(?i)^[a-z_]*(proxy|curl_home|wgetrc)[a-z_]*=`)

// reroutes says whether args hold one of the long options, alone or with =value, or
// a cluster of one-letter options with one of short in it. With abbreviated, a long
// option may be cut short, as wget takes --exec for --execute; curl refuses that.
func reroutes(args, long []string, short string, abbreviated bool) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if strings.HasPrefix(a, "--") {
			name, _, _ := strings.Cut(a, "=")
			if slices.Contains(long, name) {
				return true
			}
			if abbreviated && len(name) > 3 && slices.ContainsFunc(long, func(l string) bool { return strings.HasPrefix(l, name) }) {
				return true
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 && strings.ContainsAny(a[1:], short) {
			return true
		}
	}
	return false
}

// redirect is a > or >> to a file, or &>, as a shell reads it: not 2>, which is
// the fetcher's own messages, nor >&1. The target may be quoted.
var redirect = regexp.MustCompile(`(?:^|[^0-9&<>])(?:1?>>?|&>>?)\s*("[^"]+"|'[^']+'|[^\s;&|<>()'"]+)`)

func (f *fetches) redirects(text, cwd string) {
	for _, m := range redirect.FindAllStringSubmatch(text, -1) {
		target := strings.Trim(m[1], `"'`)
		if target == "" || strings.HasPrefix(target, "&") || strings.HasPrefix(target, "/dev/") {
			continue
		}
		target = expandHome(target)
		if !filepath.IsAbs(target) {
			target = filepath.Join(cwd, target)
		}
		f.files = append(f.files, filepath.Clean(target))
	}
}

// withoutPrefixes drops what runs a command rather than being it: assignments and
// command, exec, nohup, time, env and builtin with no options.
func withoutPrefixes(words []string) []string {
	for len(words) > 0 {
		w := words[0]
		switch {
		case strings.Contains(w, "=") && !strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "="):
		case w == "command" || w == "exec" || w == "nohup" || w == "time" || w == "env" || w == "builtin":
		default:
			return words
		}
		words = words[1:]
	}
	return words
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return home + p[1:]
		}
	}
	return p
}

// curlShortValued are curl's one-letter options that take a value, so that the
// rest of a cluster such as -sSLo file is read right.
const curlShortValued = "AbcCdDeEFHKmoPQrTuUwxXyYzt"

// curlOutputs is what curl's arguments write: the files named with -o, and the
// folder a remote name (-O, -J, --remote-name-all) lands in, which is its
// --output-dir or the folder it runs in. A - is the terminal, not a file.
func curlOutputs(args []string) (files []string, folder string, urls []string) {
	remote := false
	outputDir := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "--":
			urls = append(urls, args[i+1:]...)
			i = len(args)
		case a == "--output":
			files = append(files, next())
		case strings.HasPrefix(a, "--output="):
			files = append(files, strings.TrimPrefix(a, "--output="))
		case a == "--output-dir":
			outputDir = next()
		case strings.HasPrefix(a, "--output-dir="):
			outputDir = strings.TrimPrefix(a, "--output-dir=")
		case a == "--remote-name" || a == "--remote-name-all" || a == "--remote-header-name":
			remote = true
		case strings.HasPrefix(a, "--"):
			// Long options other than these take a value only as --name=value or as
			// the next word; a word taken for a URL here is harmless.
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				c := a[j]
				if c == 'O' || c == 'J' {
					remote = true
					continue
				}
				if strings.IndexByte(curlShortValued, c) < 0 {
					continue
				}
				value := a[j+1:]
				if value == "" {
					value = next()
				}
				if c == 'o' {
					files = append(files, value)
				}
				break
			}
		default:
			urls = append(urls, a)
		}
	}
	files = without(files, "-", "")
	if remote {
		folder = outputDir
		if folder == "" {
			folder = "."
		}
	}
	return files, folder, urls
}

// wgetShortValued are wget's one-letter options that take a value.
const wgetShortValued = "oaOPiDABeIQTtUwXl"

// wgetOutputs is what wget's arguments write: the file named with -O, or else the
// folder its own name lands in, its -P or the folder it runs in.
func wgetOutputs(args []string) (files []string, folder string, urls []string) {
	prefix := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "--output-document":
			files = append(files, next())
		case strings.HasPrefix(a, "--output-document="):
			files = append(files, strings.TrimPrefix(a, "--output-document="))
		case a == "--directory-prefix":
			prefix = next()
		case strings.HasPrefix(a, "--directory-prefix="):
			prefix = strings.TrimPrefix(a, "--directory-prefix=")
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				c := a[j]
				if strings.IndexByte(wgetShortValued, c) < 0 {
					continue
				}
				value := a[j+1:]
				if value == "" {
					value = next()
				}
				switch c {
				case 'O':
					files = append(files, value)
				case 'P':
					prefix = value
				}
				break
			}
		default:
			urls = append(urls, a)
		}
	}
	files = without(files, "-", "")
	if len(files) == 0 {
		folder = prefix
		if folder == "" {
			folder = "."
		}
	}
	return files, folder, urls
}

func without(words []string, drop ...string) []string {
	var out []string
	for _, w := range words {
		keep := true
		for _, d := range drop {
			if w == d {
				keep = false
			}
		}
		if keep {
			out = append(out, w)
		}
	}
	return out
}

// mark puts the download mark on each file the command changed since it started:
// the outputs it named, and the files in its folders that are inside the session's
// folder. A file is opened without following a link at its name, and marked through
// that handle. One already marked keeps its own mark, and a Mach-O program is left
// unmarked, as macOS would refuse to run it. A script is marked, executable or not:
// the shell runs a marked one, and a chmod +x on the same line takes no mark away.
// It returns how many it marked.
func (f *fetches) mark() int {
	if f == nil {
		return 0
	}
	marks := f.marks()
	if len(marks) == 0 {
		return 0
	}
	seen := map[string]bool{}
	var paths []string
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, p := range f.files {
		add(p)
	}
	for _, folder := range f.folders {
		// A folder the command names is marked in only as far as it is the
		// session's: one that is a link out of it, or an --output-dir elsewhere,
		// holds files the person changes too, and what changed there meanwhile isn't
		// what was fetched.
		folder, ok := f.inside(folder)
		if !ok {
			continue
		}
		entries, err := os.ReadDir(folder)
		if err != nil || len(entries) > maxListedNames {
			continue
		}
		for _, e := range entries {
			if e.Type().IsRegular() {
				add(filepath.Join(folder, e.Name()))
			}
		}
	}
	marked := 0
	for _, p := range paths {
		if marked >= maxFetchedMarks {
			break
		}
		if markFetched(p, f.started, marks) {
			marked++
		}
	}
	return marked
}

// inside is folder with its links resolved, if that is in the session's folder.
func (f *fetches) inside(folder string) (string, bool) {
	if f.root == "" || f.root == "." {
		return "", false
	}
	root, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		return "", false
	}
	real, err := filepath.EvalSymlinks(folder)
	if err != nil || !within(root, real) {
		return "", false
	}
	return real, true
}

// marks are the marks a browser leaves, as for the browser's own downloads:
// macOS's quarantine with its download bit, and the freedesktop origin when the
// command fetched one address.
func (f *fetches) marks() []downloadmark.Mark {
	var marks []downloadmark.Mark
	if f.origin != "" {
		if u, err := url.Parse(f.origin); err == nil && u.Scheme != "" && u.Host != "" {
			u.RawQuery, u.Fragment, u.User = "", "", nil
			marks = append(marks, downloadmark.Mark{Name: "user.xdg.origin.url", Value: []byte(u.String())})
		}
	}
	if runtime.GOOS == "darwin" {
		marks = append(marks, downloadmark.Mark{Name: "com.apple.quarantine", Value: fmt.Appendf(nil, "0083;%x;%s;", time.Now().Unix(), f.program)})
	}
	return marks
}

// markFetched marks one file, if it is a regular file the command changed.
func markFetched(path string, started time.Time, marks []downloadmark.Mark) bool {
	file, err := openUnfollowed(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	// The change time is the system's, which no command can set back: a file the
	// command didn't touch, or one fetched with its server's date (-R), is told
	// apart by it.
	changed, ok := changeTime(file)
	if !ok || !changedSince(changed, started) {
		return false
	}
	if machOImage(file) {
		return false
	}
	if has, err := downloadmark.File(file); err != nil || has {
		return false
	}
	return downloadmark.Write(file, marks) == nil
}

// coarsestChangeStep is the longest step a file system keeps change times in: FAT's
// two seconds. HFS+ keeps whole seconds.
const coarsestChangeStep = 2 * time.Second

// changedSince says a file whose inode changed at changed may have been changed by a
// command that started at started. A file system with whole-second or two-second
// steps floors the time, so a file the command wrote can read as changed up to a
// step before the start. A time with no part of a second, within a step of the start,
// may be such a floor, and counts: it marks a file changed just before the command
// at worst, never leaves one it fetched unmarked. On a file system with finer times a
// change that falls exactly on a second is rare enough not to matter.
func changedSince(changed, started time.Time) bool {
	if !changed.Before(started) {
		return true
	}
	return changed.Nanosecond() == 0 && !changed.Before(started.Add(-coarsestChangeStep))
}

// machO are the first bytes of a Mach-O image or a universal binary, either way
// round.
var machO = [][]byte{
	{0xfe, 0xed, 0xfa, 0xce}, {0xce, 0xfa, 0xed, 0xfe},
	{0xfe, 0xed, 0xfa, 0xcf}, {0xcf, 0xfa, 0xed, 0xfe},
	{0xca, 0xfe, 0xba, 0xbe}, {0xbe, 0xba, 0xfe, 0xca},
}

// machOImage says a file starts as a Mach-O program does. Marked, it would be stopped
// by Gatekeeper once made executable, as a downloaded curl or tool would be.
func machOImage(f *os.File) bool {
	head := make([]byte, 4)
	if _, err := io.ReadFull(f, head); err != nil {
		return false
	}
	for _, m := range machO {
		if bytes.Equal(head, m) {
			return true
		}
	}
	return false
}
