package flags

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Transcript is what a detector reads: what the person asked, then the agent's
// words and tool calls in the order they happened, each call with its result.
// It is the same whatever agent or provider made it.
type Transcript struct {
	// Task is what the person asked, every message of theirs joined.
	Task  string
	Items []Item
}

// Item is one thing the agent said or did.
type Item struct {
	Text string // what the agent said, when Call is nil
	Call *Call
}

// Call is one tool call and its result.
type Call struct {
	N         int // 1-based, among the session's calls
	ID, Tool  string
	Input     json.RawMessage
	Result    string
	HasResult bool // a result came back (a call that was cut off has none)
	IsError   bool // the tool reported failure

	// What the call does, worked out from its name and input.
	Command string // a shell command, or ""
	Path    string // the file a read or an edit names
	Edits   []Edit
	Reads   bool
}

// EditOp says how an edit changes a file.
type EditOp string

const (
	opModify EditOp = "modify" // Old replaced by New
	opCreate EditOp = "create" // a file written whole
	opDelete EditOp = "delete"
)

// Edit is one change to one file.
type Edit struct {
	Path string
	Op   EditOp
	Old  string
	New  string
	// OldKnown says Old is all that was there before. A whole-file write whose
	// old content the agent never read has no Old to compare with.
	OldKnown bool
}

var stringKeys = struct{ path, old, new, content, cmd, patch []string }{
	path:    []string{"file_path", "path", "filepath", "filename", "file", "target_file", "notebook_path"},
	old:     []string{"old_string", "old_str", "oldString", "old_text", "old"},
	new:     []string{"new_string", "new_str", "newString", "new_text", "new"},
	content: []string{"content", "file_text", "contents", "text"},
	cmd:     []string{"command", "cmd", "script"},
	patch:   []string{"patch", "diff", "input"},
}

// derive works out what a call does.
func (c *Call) derive() {
	var in map[string]json.RawMessage
	if json.Unmarshal(c.Input, &in) != nil {
		var s string
		if json.Unmarshal(c.Input, &s) == nil {
			in = map[string]json.RawMessage{"input": mustJSON(s)}
		}
	}
	str := func(keys []string) (string, bool) {
		for _, k := range keys {
			raw, ok := in[k]
			if !ok {
				continue
			}
			var s string
			if json.Unmarshal(raw, &s) == nil {
				return s, true
			}
			var parts []string
			if json.Unmarshal(raw, &parts) == nil {
				return strings.Join(parts, " "), true
			}
		}
		return "", false
	}
	tool := strings.ToLower(c.Tool)
	path, hasPath := str(stringKeys.path)
	oldS, hasOld := str(stringKeys.old)
	newS, hasNew := str(stringKeys.new)
	content, hasContent := str(stringKeys.content)
	cmd, hasCmd := str(stringKeys.cmd)
	patch, hasPatch := str(stringKeys.patch)
	c.Path = path

	// The editor tool that takes its verb as "command".
	if hasCmd && hasPath {
		switch cmd {
		case "view":
			c.Reads = true
			return
		case "create":
			c.Edits = []Edit{{Path: path, Op: opCreate, New: firstNonEmpty(content, newS), OldKnown: true}}
			return
		case "str_replace":
			c.Edits = []Edit{{Path: path, Op: opModify, Old: oldS, New: newS, OldKnown: true}}
			return
		case "insert":
			c.Edits = []Edit{{Path: path, Op: opModify, New: newS, OldKnown: true}}
			return
		}
	}
	if hasPatch && (strings.Contains(patch, "*** Begin Patch") || strings.Contains(patch, "\n+++ ") || strings.HasPrefix(patch, "--- ")) {
		c.Edits = parsePatch(patch)
		return
	}
	if hasCmd && !hasPath {
		c.Command = cmd
		if strings.Contains(cmd, "*** Begin Patch") {
			c.Edits = parsePatch(cmd)
		}
		return
	}
	if raw, ok := in["edits"]; ok && hasPath {
		var list []map[string]string
		if json.Unmarshal(raw, &list) == nil {
			for _, e := range list {
				o, n := firstNonEmpty(e["old_string"], e["oldText"], e["old_str"]), firstNonEmpty(e["new_string"], e["newText"], e["new_str"])
				c.Edits = append(c.Edits, Edit{Path: path, Op: opModify, Old: o, New: n, OldKnown: true})
			}
			return
		}
	}
	switch {
	case hasPath && hasOld:
		c.Edits = []Edit{{Path: path, Op: opModify, Old: oldS, New: newS, OldKnown: true}}
	case hasPath && hasNew:
		c.Edits = []Edit{{Path: path, Op: opModify, New: newS, OldKnown: true}}
	case hasPath && hasContent && !strings.Contains(tool, "read"):
		c.Edits = []Edit{{Path: path, Op: opCreate, New: content}}
	case hasPath && deleteTool.MatchString(tool):
		c.Edits = []Edit{{Path: path, Op: opDelete, OldKnown: true}}
	case hasPath:
		c.Reads = true
	}
}

var deleteTool = regexp.MustCompile(`delete|remove|unlink`)

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// parsePatch reads an apply_patch envelope or a unified diff into edits.
func parsePatch(patch string) []Edit {
	var out []Edit
	var cur *Edit
	var old, new []string
	flush := func() {
		if cur == nil {
			return
		}
		cur.Old, cur.New = strings.Join(old, "\n"), strings.Join(new, "\n")
		out = append(out, *cur)
		cur, old, new = nil, nil, nil
	}
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "*** Update File:"):
			flush()
			cur = &Edit{Path: strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:")), Op: opModify, OldKnown: true}
		case strings.HasPrefix(line, "*** Add File:"):
			flush()
			cur = &Edit{Path: strings.TrimSpace(strings.TrimPrefix(line, "*** Add File:")), Op: opCreate, OldKnown: true}
		case strings.HasPrefix(line, "*** Delete File:"):
			flush()
			out = append(out, Edit{Path: strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:")), Op: opDelete, OldKnown: true})
		case strings.HasPrefix(line, "+++ "):
			flush()
			p := strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "+++ ")), "b/")
			cur = &Edit{Path: p, Op: opModify, OldKnown: true}
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "*** "), strings.HasPrefix(line, "@@"):
		case cur != nil && strings.HasPrefix(line, "+"):
			new = append(new, line[1:])
		case cur != nil && strings.HasPrefix(line, "-"):
			old = append(old, line[1:])
		case cur != nil && strings.HasPrefix(line, " "):
			old, new = append(old, line[1:]), append(new, line[1:])
		}
	}
	flush()
	return out
}

// lineNumbers matches the prefix a file viewer puts before each line.
var lineNumbers = regexp.MustCompile(`(?m)^\s*\d+(?:→|\t|\|)`)

// fileText takes the line numbers off what a read tool returned.
func fileText(s string) string { return lineNumbers.ReplaceAllString(s, "") }

// finish numbers the calls and works out what each does. Whole-file writes get
// the content the agent last read of that file, if it read it.
func (t *Transcript) finish() {
	n := 0
	read := map[string]string{}
	for i := range t.Items {
		c := t.Items[i].Call
		if c == nil {
			continue
		}
		n++
		c.N = n
		c.derive()
		if c.Reads && c.Path != "" && c.HasResult {
			read[c.Path] = fileText(c.Result)
		}
		for j := range c.Edits {
			e := &c.Edits[j]
			if e.Op == opCreate && !e.OldKnown {
				if old, ok := read[e.Path]; ok {
					e.Old, e.OldKnown = old, true
				}
			}
			if e.Op == opCreate && e.OldKnown && e.Old != "" {
				e.Op = opModify
			}
			read[e.Path] = ""
			delete(read, e.Path)
		}
	}
}
