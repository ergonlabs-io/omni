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
	switch n := len(quoted); {
	case n == 1:
		return "Move " + quoted[0] + " to the Trash", true
	case n <= maxTrashNamed:
		return fmt.Sprintf("Move %d files to the Trash: %s", n, strings.Join(quoted, ", ")), true
	default:
		return fmt.Sprintf("Move %d files to the Trash: %s and %d more", n, strings.Join(quoted[:trashShown], ", "), n-trashShown), true
	}
}

// filePath is a path as a tool takes it, without the "./" and closing "/" that change
// nothing. One that goes up or stands still ("..", ".", "~", "/") names something
// other than what its last part reads as, and isn't said.
func filePath(p string) (string, bool) {
	p = strings.TrimPrefix(strings.TrimSuffix(p, "/"), "./")
	if p == "" || p == "~" {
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
	if s == "" || len([]rune(s)) > maxName || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") || strings.Contains(s, "  ") {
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

// edit is an edit call in plain words: one file, changed, added to or made. Only the
// replace and line-anchor forms are read; a patch is not.
func edit(command string) (string, bool) {
	args, ok := object(command)
	if !ok {
		return "", false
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
	if !ok {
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
