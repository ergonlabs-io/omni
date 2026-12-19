package describe

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
)

// omni's own file tools are read here as their calls are written: exact keys, each
// given once, values of the right type. A call that reads two ways, or holds anything
// a tool would ignore or take otherwise, is one omni can't say, and is shown as it is.

// maxTrashNamed is how many files a Trash line names one by one. A longer list names
// the first trashShown and counts the rest; the input below it always holds them all.
const (
	maxTrashNamed = 5
	trashShown    = 3
)

// trash is a call of omni's Trash tool in plain words: every file by name.
func trash(command string) (string, bool) {
	args, ok := object(command)
	if !ok || len(args) != 1 {
		return "", false
	}
	var raws []json.RawMessage
	if json.Unmarshal(args["paths"], &raws) != nil || len(raws) == 0 {
		return "", false
	}
	paths := make([]string, len(raws))
	for i, raw := range raws {
		s, ok := str(raw)
		if !ok {
			return "", false
		}
		if paths[i], ok = filePath(s); !ok {
			return "", false
		}
	}
	names, ok := shortNames(paths)
	if !ok {
		return "", false
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = quote(n)
	}
	// A path from the top of the disk is named by its last part, which alone may not
	// say which one it is ("Documents"): the folder it is in is said too, where all of
	// them are in one.
	from := ""
	if dir, ok := oneParent(paths, names); ok {
		from = " from " + quote(dir)
	}
	// omni can't tell a folder from a file by its path, so more than one are items.
	switch n := len(quoted); {
	case n == 1:
		return "Move " + quoted[0] + from + " to the Trash", true
	case n <= maxTrashNamed:
		return fmt.Sprintf("Move %d items%s to the Trash: %s", n, from, strings.Join(quoted, ", ")), true
	default:
		return fmt.Sprintf("Move %d items%s to the Trash: %s and %d more", n, from, strings.Join(quoted[:trashShown], ", "), n-trashShown), true
	}
}

// oneParent is the name of the one folder every path is in, when each is from the top
// of the disk, named by its last part alone, and that folder's name reads plainly.
func oneParent(paths, names []string) (string, bool) {
	parent := ""
	for i, p := range paths {
		if !path.IsAbs(p) || names[i] != path.Base(p) {
			return "", false
		}
		d := path.Dir(p)
		if i > 0 && d != parent {
			return "", false
		}
		parent = d
	}
	base := path.Base(parent)
	return base, parent != "/" && fileName(base)
}

// filePath is a path as a tool takes it, without the "./" and closing "/" that change
// nothing. One that goes up or stands still ("..", ".", "~", "/") names something
// other than what its last part reads as, and isn't said.
func filePath(p string) (string, bool) {
	p = strings.TrimPrefix(strings.TrimSuffix(p, "/"), "./")
	// A path from "~" is the person's home folder only to a shell: omni's file tools
	// take it as a folder named "~" where they work, so it is never named as home.
	if p == "" || strings.HasPrefix(p, "~") {
		return "", false
	}
	for i, part := range strings.Split(p, "/") {
		if part == "." || part == ".." || (part == "" && i > 0) {
			return "", false
		}
	}
	return p, true
}

// shortNames is what each path is called in a line: a path in the folder as it is
// written, one from the top of the disk by its last part. Two that would read alike are
// given their folder too, and if they still would, none is said.
func shortNames(paths []string) ([]string, bool) {
	last := func(p string, parts int) string {
		all := strings.Split(strings.TrimPrefix(p, "/"), "/")
		return strings.Join(all[max(0, len(all)-parts):], "/")
	}
	names := make([]string, len(paths))
	count := map[string]int{}
	// A path in the folder and one from the top of the disk may be the same file given
	// two ways, which omni can't tell without the folder: such a pair isn't said.
	rel, abs := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		key := strings.ToLower(path.Base(p))
		if path.IsAbs(p) {
			abs[key] = true
		} else {
			rel[key] = true
		}
		if rel[key] && abs[key] {
			return nil, false
		}
	}
	for i, p := range paths {
		names[i] = p
		if path.IsAbs(p) {
			names[i] = last(p, 1)
		}
		count[strings.ToLower(names[i])]++
	}
	seen := map[string]bool{}
	for i, p := range paths {
		if path.IsAbs(p) && count[strings.ToLower(names[i])] > 1 {
			names[i] = last(p, 2)
		}
		key := strings.ToLower(names[i])
		if seen[key] || !fileName(names[i]) {
			return nil, false
		}
		seen[key] = true
	}
	return names, true
}

// fileName says whether a file's name can stand between quotes in a line. A file tool's
// path is no shell's, so the signs names often have are fine: "Tom's photo (1).jpg".
// What isn't: anything that could close the quotes early or read as if it did, start a
// line, hide, reorder, or pass for omni's own escapes, and a name too long to read.
func fileName(s string) bool {
	if s == "" || len([]rune(s)) > maxName || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") || strings.Contains(s, "  ") || !readsAsOne(s) {
		return false
	}
	trimmed := strings.TrimFunc(s, unicode.IsSpace)
	if trimmed != s {
		return false
	}
	for _, double := range []string{"''", "‘‘", "’’"} {
		if strings.Contains(s, double) {
			return false
		}
	}
	for _, r := range s {
		switch {
		case r == '"' || r == '`' || r == '\\' || r == 'ˮ' || r == '˝':
			return false
		case r >= ' ' && r < 0x7f:
		// The narrow space macOS puts before AM and PM in a screenshot's name, and the
		// curly apostrophe and dashes it types for people.
		case strings.ContainsRune(" ‘’–—", r):
		case r >= 0x7f && (unicode.IsLetter(r) || unicode.IsDigit(r)) && !unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point):
		default:
			return false
		}
	}
	return true
}

// edit is an edit call in plain words: one file, changed, added to or made, or what a
// patch does to each file it names.
func edit(command string) (string, bool) {
	args, ok := object(command)
	if !ok {
		return "", false
	}
	// A patch is said by what it does to each file, and may name the folder it works in.
	if _, ok := args["patch"]; ok {
		for k := range args {
			if k != "patch" && k != "workdir" {
				return "", false
			}
		}
		text, ok := str(args["patch"])
		if !ok {
			return "", false
		}
		dir := ""
		if _, given := args["workdir"]; given {
			if dir, ok = str(args["workdir"]); !ok {
				return "", false
			}
		}
		return patch(text, dir)
	}
	// A workdir moves the path somewhere the line wouldn't show, so only an empty one,
	// which the tool reads as none, is passed over.
	if _, given := args["workdir"]; given {
		if dir, ok := str(args["workdir"]); !ok || dir != "" {
			return "", false
		}
		delete(args, "workdir")
	}
	var keys []string
	for k := range args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	p, ok := text(args, "path")
	if !ok || strings.HasPrefix(p, "~") {
		return "", false
	}
	// The path as it is written, or only the file's name where that is too much to read.
	name := p
	if !fileName(name) {
		clean, ok := filePath(p)
		if !ok || !fileName(path.Base(clean)) {
			return "", false
		}
		name = path.Base(clean)
	}
	switch strings.Join(keys, " ") {
	case "create path":
		made, ok := str(args["create"])
		if !ok {
			return "", false
		}
		return makeLine(name, made), true
	case "edits path":
		var edits []json.RawMessage
		if json.Unmarshal(args["edits"], &edits) != nil || len(edits) == 0 {
			return "", false
		}
		return "Change the file " + quote(name), true
	case "new_str old_str path", "new_str old_str path replace_all":
		before, ok1 := str(args["old_str"])
		after, ok2 := str(args["new_str"])
		all := false
		if raw, given := args["replace_all"]; given {
			switch string(raw) {
			case "true":
				all = true
			case "false":
			default:
				return "", false
			}
		}
		if !ok1 || !ok2 {
			return "", false
		}
		if before == "" {
			return makeLine(name, after), true
		}
		if n := addedLines(before, after); n > 0 && !all {
			return fmt.Sprintf("Add %s to %s", lines(n), quote(name)), true
		}
		return "Change the file " + quote(name), true
	}
	return "", false
}

func makeLine(name, content string) string {
	if content == "" {
		return "Make an empty file " + quote(name)
	}
	return fmt.Sprintf("Make the file %s with %s", quote(name), lines(lineCount(content)))
}

// addedLines is how many whole lines a replacement adds after the text it keeps as it
// was, and 0 where it does anything else or that can't be told. The tool matches
// old_str anywhere in a line, so only text put in after old_str's own line break, and
// ending in one, is sure to add lines and leave the others as they were.
func addedLines(before, after string) int {
	more, ok := strings.CutPrefix(after, before)
	if !ok || !strings.HasSuffix(before, "\n") || !strings.HasSuffix(more, "\n") {
		return 0
	}
	return lineCount(more)
}

func lineCount(s string) int {
	n := strings.Count(s, "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

func lines(n int) string {
	if n == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", n)
}

// str reads a value that is a string, not null and not anything else.
func str(raw json.RawMessage) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

// The lines of a patch omni's edit tool reads, as it reads them.
const (
	beginPatch = "*** Begin Patch"
	endPatch   = "*** End Patch"
	addFile    = "*** Add File:"
	deleteFile = "*** Delete File:"
	updateFile = "*** Update File:"
	moveTo     = "*** Move to:"
	endOfFile  = "*** End of File"
)

// patchOp is one file's part of a patch, as far as a line about it needs.
type patchOp struct {
	kind     byte // 'a' made, 'u' changed, 'd' deleted
	path, to string
	lines    int  // what a made file holds
	changes  bool // an update changes the text, not only the name
}

// patch is an edit call's patch in plain words. It is read more strictly than the edit
// tool reads it: the patch alone, with nothing around it, every line one the tool takes
// as what it is here, and every file named once. Anything else is a patch omni can't
// say. A file from the top of the disk is named by its whole path, as an edit's is, so
// it never reads as one in the folder. A folder it says it works in isn't said: the
// tool takes even one from the top of the disk as under the session's folder.
func patch(text, workdir string) (string, bool) {
	ops, ok := patchOps(strings.TrimSpace(text))
	if !ok {
		return "", false
	}
	if workdir != "" {
		return "", false
	}
	var names []string
	for _, o := range ops {
		for _, p := range []string{o.path, o.to} {
			if p == "" {
				continue
			}
			clean, ok := filePath(p)
			if !ok || clean != p {
				return "", false
			}
			names = append(names, p)
		}
	}
	// The checks the Trash line's names pass, though each is said whole here.
	if _, ok := shortNames(names); !ok {
		return "", false
	}
	var clauses []string
	n := 0
	for _, o := range ops {
		name := quote(names[n])
		n++
		switch o.kind {
		case 'a':
			if o.lines == 0 {
				clauses = append(clauses, "make an empty file "+name)
			} else {
				clauses = append(clauses, fmt.Sprintf("make the file %s with %s", name, lines(o.lines)))
			}
		case 'd':
			clauses = append(clauses, "delete the file "+name)
		case 'u':
			if o.to == "" {
				clauses = append(clauses, "change the file "+name)
				break
			}
			// A move to another folder could take the file anywhere, which a rename
			// line would hide: only one within its folder is said.
			if path.Dir(path.Clean(o.path)) != path.Dir(path.Clean(o.to)) {
				return "", false
			}
			c := "rename " + name + " to " + quote(names[n])
			n++
			if o.changes {
				c += " and change it"
			}
			clauses = append(clauses, c)
		}
	}
	if len(clauses) > 3 {
		return capitalize(patchCounts(ops)), true
	}
	return capitalize(joinAnd(clauses)), true
}

// patchCounts is a long patch by how many files it makes, changes, renames and deletes.
func patchCounts(ops []patchOp) string {
	var made, changed, renamed, deleted int
	for _, o := range ops {
		switch {
		case o.kind == 'a':
			made++
		case o.kind == 'd':
			deleted++
		case o.to != "":
			// A renamed file that is changed too is counted as both, so the count
			// never leaves its change unsaid.
			renamed++
			if o.changes {
				changed++
			}
		default:
			changed++
		}
	}
	var parts []string
	for _, c := range []struct {
		n    int
		verb string
	}{{made, "make"}, {changed, "change"}, {renamed, "rename"}, {deleted, "delete"}} {
		switch {
		case c.n == 1:
			parts = append(parts, c.verb+" 1 file")
		case c.n > 1:
			parts = append(parts, fmt.Sprintf("%s %d files", c.verb, c.n))
		}
	}
	return joinAnd(parts)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// headerPath is the path a header names, written as "<header> <path>" and nothing
// else, or "" for any other spelling the tool would also take.
func headerPath(line, header string) string {
	rest, ok := strings.CutPrefix(line, header+" ")
	if !ok || rest != strings.TrimSpace(rest) {
		return ""
	}
	return rest
}

// patchOps reads a patch's files. It refuses what the edit tool would take another
// way or refuse: a wrapper around the patch, a header it doesn't know, a line in an
// added file that isn't added text, a hunk line of no kind, a file given twice.
func patchOps(text string) ([]patchOp, bool) {
	// The tool reads a header by its trimmed line, and drops a line's closing "\r". A
	// line read here as a header is one only as it stands, so a header-like line with
	// anything around it, or any "\r", is a patch omni can't say.
	if strings.Contains(text, "\r") {
		return nil, false
	}
	all := strings.Split(text, "\n")
	if len(all) < 2 {
		return nil, false
	}
	for _, l := range all[1 : len(all)-1] {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "***") && t != l {
			return nil, false
		}
	}
	if len(all) < 2 || strings.TrimSpace(all[0]) != beginPatch || strings.TrimSpace(all[len(all)-1]) != endPatch {
		return nil, false
	}
	body := all[1 : len(all)-1]
	// onlyGap says nothing but blank lines come before the next header or the end.
	onlyGap := func(i int) bool {
		for _, l := range body[i:] {
			if strings.TrimSpace(l) != "" {
				return strings.HasPrefix(l, "***")
			}
		}
		return true
	}
	var ops []patchOp
	seen := map[string]bool{}
	for i := 0; i < len(body); {
		head := strings.TrimSpace(body[i])
		if head == "" {
			i++
			continue
		}
		var o patchOp
		switch {
		case strings.HasPrefix(head, addFile):
			o = patchOp{kind: 'a', path: headerPath(head, addFile)}
			for i++; i < len(body) && !strings.HasPrefix(body[i], "***"); i++ {
				switch {
				case strings.HasPrefix(body[i], "+"):
					o.lines++
				case strings.TrimSpace(body[i]) == "" && onlyGap(i):
				default:
					return nil, false
				}
			}
		case strings.HasPrefix(head, deleteFile):
			o = patchOp{kind: 'd', path: headerPath(head, deleteFile)}
			i++
		case strings.HasPrefix(head, updateFile):
			o = patchOp{kind: 'u', path: headerPath(head, updateFile)}
			i++
			if i < len(body) && strings.HasPrefix(strings.TrimSpace(body[i]), moveTo) {
				if o.to = headerPath(body[i], moveTo); o.to == "" {
					return nil, false
				}
				i++
			}
			for ; i < len(body); i++ {
				l := body[i]
				if strings.HasPrefix(l, "***") {
					if strings.TrimSpace(l) == endOfFile {
						continue
					}
					if !strings.HasPrefix(l, addFile) && !strings.HasPrefix(l, deleteFile) && !strings.HasPrefix(l, updateFile) {
						return nil, false
					}
					break
				}
				switch {
				case l == "":
				case l == "@@" || strings.HasPrefix(l, "@@ ") && !strings.HasPrefix(l, "@@ -"):
				case l[0] == '-' || l[0] == '+':
					if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ ") {
						return nil, false
					}
					o.changes = true
				case l[0] == ' ':
				default:
					return nil, false
				}
			}
			if !o.changes && o.to == "" {
				return nil, false
			}
		default:
			return nil, false
		}
		if o.path == "" {
			return nil, false
		}
		for _, p := range []string{o.path, o.to} {
			key := strings.ToLower(path.Clean(p))
			if p == "" {
				continue
			}
			if seen[key] {
				return nil, false
			}
			seen[key] = true
		}
		ops = append(ops, o)
	}
	return ops, len(ops) > 0
}
