package tools

import (
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Deletion is what a call would delete, as far as its text says. Like
// classifyCommand it is a judgment, not a boundary: a script that removes files
// itself isn't seen, and the sandbox, the checkpoint that keeps every file a turn
// changes, and the model's instructions are the rest. It is what lets omni ask the
// person before a call deletes their files, which nothing else does.
type Deletion struct {
	// Paths are absolute and cleaned. A folder stands for everything in it. They
	// may not exist, and may be anywhere: whose they are is the caller's to say.
	Paths []string
	// Unsure is what deletes files the text doesn't name, as written: "xargs rm",
	// "git clean", or a path that depends on a variable.
	Unsure []string
	// Trash says the files go to the person's Trash, not away.
	Trash bool
	// Moves are what a mv takes somewhere, which deletes them where they were if
	// that somewhere isn't the person's: the caller says. From is empty when the text
	// doesn't say which file; Word is the source as written.
	Moves []Move
	// Replaced are files a mv would put another file in place of, if they are files.
	Replaced []string
}

// Move is one file a mv moves.
type Move struct {
	From, Word, To string
}

// Empty says the call deletes nothing.
func (d Deletion) Empty() bool {
	return len(d.Paths) == 0 && len(d.Unsure) == 0 && len(d.Moves) == 0 && len(d.Replaced) == 0
}

// Deletes reads what a call of the named tool would delete. dir is where a relative
// path starts, and home is what ~ means.
func Deletes(tool string, input json.RawMessage, dir, home string) Deletion {
	switch tool {
	case TrashToolName:
		var in struct {
			Paths []string `json:"paths"`
		}
		if json.Unmarshal(input, &in) != nil {
			return Deletion{}
		}
		d := Deletion{Trash: true}
		for _, p := range in.Paths {
			d.Paths = append(d.Paths, absolute(p, dir))
		}
		return d
	case "edit":
		return editDeletes(input, dir)
	case "bash":
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &in) != nil || in.Command == "" {
			return Deletion{}
		}
		var d Deletion
		shellDeletes(in.Command, newShellPlace(dir, home), &d, 0)
		emptiedByRedirect(in.Command, newShellPlace(dir, home), &d)
		return d
	}
	return Deletion{}
}

// TrashToolName is the tool that moves files to the person's Trash.
const TrashToolName = "trash"

func absolute(p, dir string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

// editDeletes finds the files a patch deletes, its "*** Delete File:" lines, which
// the edit tool sends to the Trash, and the files it moves, its "*** Move to:" lines,
// which take a file away if the place they go isn't the person's: the caller says.
// A workdir is read as the edit tool reads it (edit's resolve): under dir, even when
// it is written as an absolute path.
func editDeletes(input json.RawMessage, dir string) Deletion {
	var patch string
	var in struct {
		Patch   string `json:"patch"`
		Workdir string `json:"workdir"`
	}
	if json.Unmarshal(input, &in) == nil && in.Patch != "" {
		patch = in.Patch
		if in.Workdir != "" {
			dir = filepath.Join(dir, in.Workdir)
		}
	} else if json.Unmarshal(input, &patch) != nil {
		patch = string(input)
	}
	var d Deletion
	updating := ""
	for line := range strings.SplitSeq(patch, "\n") {
		line = strings.TrimSpace(line)
		if p, ok := strings.CutPrefix(line, "*** Delete File:"); ok {
			if p = strings.TrimSpace(p); p != "" {
				d.Paths = append(d.Paths, absolute(p, dir))
			}
		}
		if p, ok := strings.CutPrefix(line, "*** Update File:"); ok {
			updating = strings.TrimSpace(p)
			continue
		}
		if p, ok := strings.CutPrefix(line, "*** Move to:"); ok && updating != "" {
			if p = strings.TrimSpace(p); p != "" {
				d.Moves = append(d.Moves, Move{From: absolute(updating, dir), Word: updating, To: absolute(p, dir)})
			}
		}
		if strings.HasPrefix(line, "*** ") {
			updating = ""
		}
	}
	// What an edit deletes goes to the Trash; what it moves goes where it says.
	d.Trash = len(d.Paths) > 0
	return d
}

// place is one folder a command may run in, as far as the text says. dir is empty
// once that can't be told, as after cd "$SOMEWHERE"; scratch says it is the
// session's own temporary folder.
type place struct {
	dir, home string
	scratch   bool
}

// shellPlace is where a line's commands run, as far as the text says: the place
// every cd so far went to, and the places they run in if a cd failed. A cd can fail
// (a folder that isn't there), and the commands after it still run unless they are
// behind its &&: so each cd keeps the place before it as another place. One kept
// behind && sleeps, its commands skipped, until the && chain ends; an awake one is
// where the next commands may run as well, and a later cd is followed from it too.
// What a command deletes is read in every awake place.
type shellPlace struct {
	place
	alts []altPlace
	// ending is what ends the command being read now (lexShell's sep), "!" for
	// one that is negated: a cd behind && goes on only once it worked. after is
	// what ended the command before it: behind || a cd may not run at all, and
	// after | it runs in a pipeline's own shell.
	ending, after string
}

type altPlace struct {
	place
	awake bool
}

// maxAltPlaces bounds the places kept: past it the place can't be told.
const maxAltPlaces = 16

func newShellPlace(dir, home string) *shellPlace {
	return &shellPlace{place: place{dir: dir, home: home}}
}

// fork is a copy to read with that doesn't change this one.
func (at *shellPlace) fork() *shellPlace {
	c := *at
	c.alts = slices.Clone(at.alts)
	return &c
}

// moved says the place isn't where it was in was: a cd went somewhere.
func (at *shellPlace) moved(was *shellPlace) bool {
	return at.place != was.place || !slices.Equal(at.alts, was.alts)
}

// live is every place the next command may run in.
func (at *shellPlace) live() []place {
	out := []place{at.place}
	for _, a := range at.alts {
		if a.awake && !slices.Contains(out, a.place) {
			out = append(out, a.place)
		}
	}
	return out
}

// wake wakes every place kept behind a && chain, which has ended.
func (at *shellPlace) wake() {
	for i := range at.alts {
		at.alts[i].awake = true
	}
}

// maxShellDepth bounds sh -c inside sh -c.
const maxShellDepth = 4

func shellDeletes(line string, at *shellPlace, d *Deletion, depth int) {
	commands, _ := lexShell(line)
	at.after = ""
	for i, c := range commands {
		words := c.words
		at.ending = c.sep
		if i > 0 {
			at.after = commands[i-1].sep
		}
		for len(words) > 0 && shellKeywords[words[0]] {
			if words[0] == "!" {
				// ! cd x && rm f runs rm only when the cd failed.
				at.ending = "!"
			}
			words = words[1:]
		}
		name, args := program(simpleCommand{words: words})
		commandDeletes(name, args, at, d, depth)
		if c.sep != "&&" {
			at.wake()
		}
	}
}

func commandDeletes(name string, args []string, at *shellPlace, d *Deletion, depth int) {
	base := path.Base(name)
	if text, ok := shellText(base, args); ok {
		if depth >= maxShellDepth {
			d.Unsure = append(d.Unsure, name+" "+strings.Join(args, " "))
			return
		}
		if base == "eval" {
			// eval runs in this shell: its cd moves it.
			shellDeletes(text, at, d, depth+1)
			return
		}
		// Another shell: a cd in it doesn't move this one.
		shellDeletes(text, at.fork(), d, depth+1)
		return
	}
	switch base {
	case "cd", "pushd", "popd", "builtin":
		if base == "builtin" {
			if len(args) == 0 || (args[0] != "cd" && args[0] != "pushd" && args[0] != "popd") {
				return
			}
			base, args = args[0], args[1:]
		}
		at.cd(base, args)
	case "xargs", "parallel":
		for _, a := range args {
			if b := path.Base(a); b == "rm" || b == "unlink" || b == "shred" || b == TrashToolName {
				d.Trash = d.Trash || b == TrashToolName
				d.Unsure = append(d.Unsure, base+" "+b)
				return
			}
		}
	case "env", "nohup", "time", "command", "exec", "timeout", "nice", "sudo", "doas":
		// The command they run is in their arguments: past their own flags, and
		// timeout's duration.
		rest := args
		for len(rest) > 0 && (strings.HasPrefix(rest[0], "-") || assignment.MatchString(rest[0]) || (base == "timeout" && looksLikeDuration(rest[0]))) {
			rest = rest[1:]
		}
		if len(rest) > 0 {
			commandDeletes(rest[0], rest[1:], at, d, depth)
		}
	case TrashToolName:
		// /usr/bin/trash: the files go to the Trash, but they go all the same. With
		// nothing to move it is a question about trash ("trash --help", "command -v
		// trash"), which moves nothing.
		ops := operands(args)
		if len(ops) == 0 {
			return
		}
		d.Trash = true
		for _, a := range ops {
			at.target(a, d)
		}
	case "osascript":
		if finderDeletes.MatchString(strings.Join(args, " ")) {
			d.Trash = true
			d.Unsure = append(d.Unsure, "osascript")
		}
	case "truncate":
		// Cutting a file short throws its content away, as deleting it would.
		for i, a := range args {
			if a == "-s" || a == "-r" || a == "--size" || a == "--reference" {
				args = slices.Delete(slices.Clone(args), i, min(i+2, len(args)))
				break
			}
		}
		for _, a := range operands(args) {
			at.target(a, d)
		}
	case "dd":
		// dd if=/dev/null of=file empties the file.
		if slices.Contains(args, "if=/dev/null") {
			for _, a := range args {
				if f, ok := strings.CutPrefix(a, "of="); ok {
					at.target(f, d)
				}
			}
		}
	case "cp":
		cpDeletes(args, at, d)
	case "rm", "unlink", "shred", "srm":
		for _, a := range operands(args) {
			at.target(a, d)
		}
	case "find":
		findDeletes(args, at, d)
	case "mv":
		mvDeletes(args, at, d)
	case "git":
		if sub, rest := gitSubcommand(args); gitDeletes(sub, rest) {
			d.Unsure = append(d.Unsure, "git "+sub)
		}
	case "rsync":
		if slices.ContainsFunc(args, func(a string) bool {
			return strings.HasPrefix(a, "--delete") || strings.HasPrefix(a, "--remove-source-files")
		}) {
			d.Unsure = append(d.Unsure, "rsync "+strings.Join(args, " "))
		}
	}
}

// emptyRedirect is a redirect with no command, or with one that writes nothing
// (:, true, cat /dev/null, printf ”), which empties the file: "> notes.txt",
// ": > notes.txt", "{ > f; }", "then > f", "2> f". A command that writes something
// (echo x > f) is an edit, which the checkpoint keeps.
var emptyRedirect = regexp.MustCompile(`(?:^|[;&|({\n]|\b(?:then|do|else)\s|!\s)\s*(?:(?::|true|cat\s+/dev/null|printf\s+(?:''|""))\s*)?[0-9]?>\|?\s*("[^"]*"|'[^']*'|(?:\\.|[^\s;&|<>()\\])+)`)

// emptiedByRedirect adds the files a command empties by redirecting nothing into
// them, as deletes: their content is gone, as if deleted. A redirect after a cd is
// in the folder the cd went to, as far as the text says; after a cd in a subshell or
// behind ||, where the text can't say, it is unsure.
func emptiedByRedirect(command string, at *shellPlace, d *Deletion) {
	text := withoutHeredocs(command)
	for _, m := range emptyRedirect.FindAllStringSubmatchIndex(text, -1) {
		before := text[:m[0]]
		// The regular expression finds where the target starts; the target is the
		// first word the shell reads from there, quotes joined and escapes taken as
		// it takes them ('a'"b" is ab). A word that can't be read is unsure.
		target, ok := redirectTarget(text[m[2]:])
		if !ok {
			d.Unsure = append(d.Unsure, strings.TrimSpace(text[m[0]:m[1]]))
			continue
		}
		here := at.fork()
		var ignored Deletion
		shellDeletes(before, here, &ignored, 0)
		upTo := text[:m[2]] // the separator the match starts with included
		if here.moved(at) && (strings.ContainsAny(upTo, "()`") || strings.Contains(upTo, "||")) {
			d.Unsure = append(d.Unsure, strings.TrimSpace(text[m[0]:m[1]]))
			continue
		}
		here.wake()
		here.target(target, d)
		if here.moved(at) {
			// Even behind its &&, a cd may not have gone where the text says (a
			// folder named by a variable, a cd inside a function): the file where the
			// command started is named too, as a question too many costs less than an
			// emptied file not asked about.
			for _, p := range at.live() {
				if !slices.Contains(here.live(), p) {
					p.target(target, d)
				}
			}
		}
	}
}

// redirectTarget is the first word the shell reads of rest, which starts where a
// redirect's target does: one word, ended by a space or by anything that ends a
// command, never a word past them.
func redirectTarget(rest string) (string, bool) {
	commands, _ := lexShell(rest)
	if len(commands) == 0 || len(commands[0].words) == 0 {
		return "", false
	}
	// A quote left open, or a redirect right after the target (> a>b), leaves the
	// lexer's first word not where the target started: then it can't be told.
	first := commands[0].words[0]
	if first == "" {
		return "", false
	}
	return first, true
}

// finderDeletes says an osascript asks the Finder to delete something, which moves it
// to the Trash.
var finderDeletes = regexp.MustCompile(`(?is)\bFinder\b.*\bdelete\b`)

func looksLikeDuration(w string) bool {
	return w != "" && strings.Trim(w, "0123456789.smhd") == ""
}

// operands are a command's arguments that aren't flags: all of them after "--".
func operands(args []string) []string {
	var out []string
	for i, a := range args {
		if a == "--" {
			return append(out, args[i+1:]...)
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			out = append(out, a)
		}
	}
	return out
}

// cpDeletes reads a cp that copies /dev/null, which empties what it lands on: the
// file named (cp /dev/null file), or null in the folder the copies go to (cp
// /dev/null a b dir/, cp -t dir /dev/null). A copy of anything else is an edit.
func cpDeletes(args []string, at *shellPlace, d *Deletion) {
	into := ""
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		// -t takes the folder, after it or as the next word, in a group of short
		// flags too (-rt dir), unless -S (which takes a suffix) comes first in the
		// group and the t is its suffix. GNU cp takes any start of
		// --target-directory, as long as --t.
		short := len(a) > 1 && a[0] == '-' && a[1] != '-'
		t := strings.IndexByte(a, 't')
		if s := strings.IndexByte(a, 'S'); short && s > 0 && (t < 0 || s < t) {
			t = -1
		}
		long, value, hasValue := strings.Cut(a, "=")
		isTarget := len(long) >= 3 && strings.HasPrefix("--target-directory", long)
		switch {
		case isTarget && !hasValue || short && t == len(a)-1:
			if i+1 < len(args) {
				into = args[i+1]
				i++
			}
			continue
		case isTarget:
			into = value
			continue
		case short && t > 0:
			into = a[t+1:]
			continue
		}
		rest = append(rest, a)
	}
	ops := operands(rest)
	from := ops
	if into == "" {
		if len(ops) < 2 {
			return
		}
		from = ops[:len(ops)-1]
		if len(ops) == 2 {
			if ops[0] == "/dev/null" {
				at.target(ops[1], d)
			}
			return
		}
		into = ops[len(ops)-1]
	}
	if slices.Contains(from, "/dev/null") {
		at.target(strings.TrimSuffix(into, "/")+"/null", d)
	}
}

// flagsOf is the flags before the first word that isn't one, or a "--".
func flagsOf(args []string) []string {
	var out []string
	for _, a := range args {
		if a == "--" || !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		out = append(out, a)
	}
	return out
}

// cd follows a cd, pushd or popd (which), from every place it may run in: to a
// folder the text names, to the session's temporary folder, or somewhere that
// can't be told. Each place it ran from is kept as well, for a cd that fails.
func (at *shellPlace) cd(which string, args []string) {
	// Behind &&, what follows runs only once the cd worked; negated, only once it
	// failed, which the places kept awake cover.
	if at.after == "|" {
		// A pipeline's command runs in a shell of its own: its cd moves nothing here.
		return
	}
	// Behind ||, the cd runs only if what came before failed, so the place before it
	// stays awake as well, as for a cd that fails.
	failedAwake := at.ending != "&&" || at.after == "||"
	var alts []altPlace
	add := func(p place, awake bool) {
		for i, a := range alts {
			if a.place == p {
				alts[i].awake = a.awake || awake
				return
			}
		}
		alts = append(alts, altPlace{p, awake})
	}
	for _, a := range at.alts {
		if !a.awake {
			add(a.place, false) // its commands are skipped, cds included
			continue
		}
		add(a.cd(which, args), true)
		add(a.place, failedAwake)
	}
	add(at.place, failedAwake)
	at.place = at.place.cd(which, args)
	alts = slices.DeleteFunc(alts, func(a altPlace) bool { return a.place == at.place })
	if len(alts) > maxAltPlaces {
		at.place, alts = place{home: at.home}, nil
	}
	at.alts = alts
}

// cd is where a cd, pushd or popd from p goes.
func (p place) cd(which string, args []string) place {
	ops := operands(args)
	// pushd -n and popd -n change the folder stack only: the shell stays where it is.
	// Only before the folder: bash 3.2 (macOS's) reads "pushd dir -n" as a move.
	if (which == "pushd" || which == "popd") && slices.Contains(flagsOf(args), "-n") {
		return p
	}
	switch {
	case which == "popd":
		// The folder it goes back to is the stack's, which the text may not say.
		return place{home: p.home}
	case len(ops) == 0 && which == "cd":
		return place{dir: p.home, home: p.home}
	case len(ops) == 0, ops[0] == "-", strings.HasPrefix(ops[0], "+"), which == "pushd" && strings.HasPrefix(ops[0], "-"):
		// cd - goes back to where the shell was; pushd with no folder, +N or -N to a
		// folder on the stack: neither is in the text.
		return place{home: p.home}
	}
	switch kind, q := p.word(ops[0]); kind {
	case wordPath:
		return place{dir: q, home: p.home}
	case wordScratch:
		return place{scratch: true, home: p.home}
	}
	return place{home: p.home}
}

type wordKind int

const (
	wordPath    wordKind = iota // a path the text names
	wordScratch                 // in the session's temporary folder
	wordUnknown                 // depends on something the text doesn't say
)

// scratchVars are the variables that name the session's temporary folder.
var scratchVars = []string{"$TMPDIR", "${TMPDIR}", "$TMP", "${TMP}", "$TEMP", "${TEMP}"}

// word says what a word names, and as an absolute path, when it does.
func (at place) word(w string) (wordKind, string) {
	for _, v := range scratchVars {
		if w == v || strings.HasPrefix(w, v+"/") {
			return wordScratch, ""
		}
	}
	if strings.ContainsAny(w, "$`") {
		return wordUnknown, ""
	}
	switch {
	case w == "~":
		return wordPath, at.home
	case strings.HasPrefix(w, "~/"):
		return wordPath, filepath.Join(at.home, w[2:])
	case strings.HasPrefix(w, "~"):
		return wordUnknown, "" // another person's home
	case filepath.IsAbs(w):
		return wordPath, filepath.Clean(w)
	case at.scratch:
		return wordScratch, ""
	case at.dir == "":
		return wordUnknown, ""
	}
	return wordPath, filepath.Join(at.dir, w)
}

// maxGlob bounds what one pattern is taken to match.
const maxGlob = 1000

// paths is what a word names now: the files a pattern matches, or a path.
func (at place) paths(w string) (wordKind, []string) {
	kind, p := at.word(w)
	if kind != wordPath || !strings.ContainsAny(w, "*?[") {
		return kind, []string{p}
	}
	matches, err := filepath.Glob(p)
	if err != nil || len(matches) > maxGlob {
		return wordUnknown, nil
	}
	return wordPath, matches
}

// target adds what a word deletes in every place it may run in, or a note that it
// can't be told.
func (at *shellPlace) target(w string, d *Deletion) {
	for _, p := range at.live() {
		p.target(w, d)
	}
}

func (at place) target(w string, d *Deletion) {
	switch kind, ps := at.paths(w); kind {
	case wordUnknown:
		d.Unsure = append(d.Unsure, w)
	case wordPath:
		d.Paths = append(d.Paths, ps...)
	}
}

// findDeletes reads a find that deletes what it finds: -delete, or -exec rm. Its
// starting points stand for everything under them.
func findDeletes(args []string, at *shellPlace, d *Deletion) {
	deletes := false
	for i, a := range args {
		if a == "-delete" {
			deletes = true
		}
		if (a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir") && i+1 < len(args) {
			if b := path.Base(args[i+1]); b == "rm" || b == "unlink" || b == "shred" || b == "mv" || b == TrashToolName {
				deletes = true
				d.Trash = d.Trash || b == TrashToolName
			}
		}
	}
	if !deletes {
		return
	}
	var starts []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") || a == "(" || a == "!" {
			break
		}
		starts = append(starts, a)
	}
	if len(starts) == 0 {
		starts = []string{"."}
	}
	for _, s := range starts {
		at.target(s, d)
	}
}

// mvDeletes reads a mv: what it moves, and where. Whether that deletes anything
// depends on whose the places are, which the caller knows: a move within the
// person's folders deletes nothing, and a put back moves it back. A move to the
// session's temporary folder takes the files away from the person.
func mvDeletes(args []string, at *shellPlace, d *Deletion) {
	for _, p := range at.live() {
		mvDeletesIn(args, p, d)
	}
}

func mvDeletesIn(args []string, at place, d *Deletion) {
	ops := operands(args)
	target := ""
	for i, a := range args {
		if (a == "-t" || a == "--target-directory") && i+1 < len(args) {
			target = args[i+1]
		} else if v, ok := strings.CutPrefix(a, "--target-directory="); ok {
			target = v
		}
	}
	switch {
	case target != "":
		ops = slices.DeleteFunc(ops, func(o string) bool { return o == target })
	case len(ops) >= 2:
		target, ops = ops[len(ops)-1], ops[:len(ops)-1]
	default:
		return
	}
	kind, dest := at.word(target)
	if kind == wordScratch {
		for _, o := range ops {
			at.target(o, d)
		}
		return
	}
	if kind == wordPath && len(ops) == 1 {
		d.Replaced = append(d.Replaced, dest)
	}
	for _, o := range ops {
		switch k, ps := at.paths(o); {
		case k == wordScratch:
		case kind == wordUnknown:
			d.Unsure = append(d.Unsure, "mv to "+target)
			return
		case k == wordUnknown:
			d.Moves = append(d.Moves, Move{Word: o, To: dest})
		default:
			for _, p := range ps {
				d.Moves = append(d.Moves, Move{From: p, Word: o, To: dest})
			}
		}
	}
}

// gitSubcommand is git's subcommand and its arguments, past git's own options.
func gitSubcommand(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if slices.Contains(gitValueOptions, a) {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a, args[i+1:]
	}
	return "", nil
}

// gitDeletes says a git command removes files or throws away their changes.
func gitDeletes(sub string, args []string) bool {
	switch sub {
	case "clean":
		return true
	case "reset":
		return slices.Contains(args, "--hard")
	case "stash":
		return slices.ContainsFunc(args, func(a string) bool {
			return a == "-u" || a == "-a" || longFlag(a, "--include-untracked") || longFlag(a, "--all")
		})
	case "rm":
		return !slices.Contains(args, "--cached")
	}
	return false
}

// InterceptTrash recognises a bash command that only moves files to the Trash,
// "trash a.txt Old", and returns input for the trash tool, which takes them through
// the session's sandbox and asks first as any delete does. Like edit's
// InterceptShell it is strict: one command, its operands only, nothing for the
// shell to expand but a pattern, which is matched here from dir.
func InterceptTrash(command, dir string) (json.RawMessage, bool) {
	commands, opaque := lexShell(command)
	if opaque || len(commands) != 1 {
		return nil, false
	}
	words := commands[0].words
	if len(words) < 2 || (words[0] != TrashToolName && words[0] != "/usr/bin/trash") {
		return nil, false
	}
	var paths []string
	ended := false
	for _, w := range words[1:] {
		switch {
		case w == "--" && !ended:
			ended = true
			continue
		case strings.HasPrefix(w, "-") && !ended:
			return nil, false
		case commands[0].glob && strings.ContainsAny(w, "*?["):
			matches, err := filepath.Glob(absolute(w, dir))
			if err != nil || len(matches) == 0 || len(matches) > maxGlob {
				return nil, false
			}
			paths = append(paths, matches...)
			continue
		}
		paths = append(paths, w)
	}
	if len(paths) == 0 {
		return nil, false
	}
	raw, err := json.Marshal(struct {
		Paths []string `json:"paths"`
	}{paths})
	return raw, err == nil
}

// TrashMisuse says why a bash command that isn't a plain, lone `trash <paths>` (see
// InterceptTrash) is refused before anything runs, and whether it is.
//
// A command that runs trash with anything else, or through something else (a chain,
// xargs, find -exec, sh -c, the Finder), is refused rather than taken apart: splitting
// it would make calls the agent never made, each with an ask of its own, and change
// what the chain meant (a cd before it, an && after it). Refused, the agent sends
// trash alone, which is the trash tool's ask that names the files. In bash the Trash
// can't be reached anyway (the sandbox hides it), so a refusal only stops a step that
// would fail, and the person's ask is never skipped: it is still asked.
//
// A command that names the Trash folder (~/.Trash, or a volume's .Trashes) is refused
// too: it is the person's, and the agent has no business making, reading or writing in
// it. Testing caught an agent whose trash failed make ~/.Trash and mv a file into it.
//
// Like Deletes this is a reading of the text, not a boundary: a command that spells
// either some other way gets past it. In the sandbox the Trash is hidden, so that
// fails; a command run outside the sandbox is one the person was asked about whole.
func TrashMisuse(command string) (string, bool) {
	// What a heredoc feeds a command is its text, not commands: a note that says
	// "trash" or a script that names the Trash folder isn't refused for it.
	command = withoutHeredocs(command)
	if namesTrashFolder(command) {
		return TrashFolderRefused, true
	}
	var d Deletion
	shellDeletes(command, newShellPlace("", ""), &d, 0)
	if d.Trash {
		// A trash on its own that InterceptTrash still couldn't take has flags, a
		// variable or a redirect: the agent is told that, not that it chained.
		if commands, _ := lexShell(command); len(commands) == 1 && len(commands[0].words) > 0 && path.Base(commands[0].words[0]) == TrashToolName {
			return TrashLoneRefused, true
		}
		return TrashNotAloneRefused, true
	}
	// A substitution inside quotes isn't split into commands: its text is read for
	// trash where a command starts.
	if _, opaque := lexShell(command); opaque && trashCommand.MatchString(command) {
		return TrashNotAloneRefused, true
	}
	return "", false
}

// trashCommand is trash where a substitution starts.
var trashCommand = regexp.MustCompile("(`|\\$\\()\\s*(\\S*/)?trash(\\s|$|[;&|)`])")

// namesTrashFolder says a command names the Trash folder: ~/.Trash, $HOME/.Trash, a
// volume's .Trashes, in any case (the disk ignores case), however it is quoted or
// escaped, and as a pattern that could match it (~/.Tras?). It is a folder below
// another one, so a bare name, as a backup's --exclude .Trash writes it, is left
// alone, unless the command has gone home first (cd ~), where a bare .Trash is the
// person's. A pattern has to start with the dot, as the shell's do, so ~/* isn't it.
func namesTrashFolder(command string) bool {
	plain := strings.NewReplacer(`"`, "", `'`, "", `\`, "").Replace(command)
	home := cdHome.MatchString(plain)
	for _, word := range shellWordSplit.Split(plain, -1) {
		for i, seg := range strings.Split(word, "/") {
			if (i > 0 || home) && trashSegment(seg) {
				return true
			}
		}
	}
	return false
}

// trashSegment says one part of a path is, or as a pattern could be, the Trash folder.
func trashSegment(seg string) bool {
	seg = strings.ToLower(seg)
	if !strings.HasPrefix(seg, ".") {
		return false
	}
	for _, name := range []string{".trash", ".trashes"} {
		if ok, err := path.Match(seg, name); err == nil && ok {
			return true
		}
	}
	return false
}

// shellWordSplit splits a command where a path can't go on.
var shellWordSplit = regexp.MustCompile("[\\s;&|()<>`=]+")

// cdHome is a cd to the home folder.
var cdHome = regexp.MustCompile(`(^|[;&|(\s])cd(\s+(~|\$HOME|\$\{HOME\})/?)?\s*($|[;&|)])`)

// heredocStart is a heredoc's opening, <<WORD, <<-WORD or a quoted word.
var heredocStart = regexp.MustCompile(`<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// withoutHeredocs is a command without its heredocs' bodies: the lines from each
// opening to its closing word. A heredoc that never closes keeps the rest.
func withoutHeredocs(command string) string {
	lines := strings.Split(command, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		out = append(out, lines[i])
		for _, m := range heredocStart.FindAllStringSubmatch(lines[i], -1) {
			end := slices.IndexFunc(lines[i+1:], func(l string) bool { return strings.TrimLeft(l, "\t") == m[1] })
			if end < 0 {
				return strings.Join(append(out, lines[i+1:]...), "\n")
			}
			i += end + 1
		}
	}
	return strings.Join(out, "\n")
}

// What the agent reads of a refused command. They name nothing from the command:
// they are omni's words only.
const (
	TrashNotAloneRefused = "omni didn't run this command, and nothing in it ran: it moves files to the Trash together with other commands, or through another program. " +
		"To move the person's files to the Trash, run `trash <paths>` as a bash call of its own, with nothing before or after it (no cd, &&, ;, | or flags), " +
		"with paths from the working directory. The person is asked first."
	TrashLoneRefused = "omni didn't run this command, and nothing in it ran: trash takes only plain paths here, with no flags, variables (such as $f), patterns it can't match, or redirects (such as 2>/dev/null). " +
		"Run `trash <paths>` with each path written out, from the working directory. The person is asked first."
	TrashFolderRefused = "omni didn't run this command, and nothing in it ran: it names the Trash folder, which is the person's. " +
		"Never create, read or write in the Trash folder, or move files into it yourself. " +
		"To move the person's files to the Trash, run `trash <paths>` as a bash call of its own; if that fails, tell the person what happened."
)
