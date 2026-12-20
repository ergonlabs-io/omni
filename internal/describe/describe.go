// Package describe says in one plain line what an approval would do, for a person who
// doesn't read commands: "Rename 6 files in “Holiday”", "Read a page from example.com".
//
// A line here is omni's, worked out from what a request holds: a command is read by
// omni itself, word by word, and never from a title or a reason, which are the model's.
// It says only what it is sure of. A command it doesn't follow all of, every word and
// every flag, isn't summed up in part: the line says plainly that omni can't say what
// it does, and the exact command, which is always shown below it, is the answer.
//
// Names in a line are the command's, so the model's: they are quoted, and one with a
// character that isn't plainly part of a name makes the command one omni can't say.
package describe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// Unknown is the line for a step omni can't put in plain words.
const Unknown = "omni can't say in plain words what this does. The exact command is below."

// maxName is the longest name a line quotes. A longer one is more than a person reads
// at a glance, and could push what matters out of view.
const maxName = 80

// Step is one plain line of what r would do, and whether omni could say. With false,
// the line is Unknown, or empty for a kind of request that needs none (a question).
func Step(r event.ApprovalRequest) (string, bool) {
	s := r.Subject
	switch {
	case s.Type == "ask":
		return "", false
	case s.Consequence != nil:
		// policy.Prompt words it from the step's Action alone.
		return s.Consequence.Summary, s.Consequence.Summary != ""
	case s.Document != nil:
		if !plainName(s.Document.Path) {
			return Unknown, false
		}
		if s.Document.New {
			return "Make the document " + quote(s.Document.Path), true
		}
		if line, ok := cells(*s.Document); ok {
			return line, true
		}
		return "Change the document " + quote(s.Document.Path), true
	case s.Schedule != nil:
		return schedule(*s.Schedule), true
	case onlyHosts(s):
		sites, ok := siteNames(s.Hosts)
		if !ok {
			return Unknown, false
		}
		return "Let commands you allow reach " + sites + " from now on", true
	}
	if s.Wrapped && ownTool(s.Tool) {
		// A wrapped agent's tool of the same name is its own, and does what it does.
		return Unknown, false
	}
	switch s.Tool {
	case "browser_request_takeover":
		if s.Type == "tool" && s.Source == "" {
			return "Take over the browser, then hand it back", true
		}
		return Unknown, false
	case "bash":
		line, ok := bash(s.Command)
		if !ok {
			return Unknown, false
		}
		return line + reach(s), true
	case "trash":
		// Only omni's own tool: nothing from a server or with more to it than files.
		if s.Type == "tool" && s.Source == "" && s.Escalation == "" && len(s.Hosts) == 0 {
			if line, ok := trash(s.Command); ok {
				return line, true
			}
		}
		return Unknown, false
	case "edit":
		if line, ok := edit(s.Command); ok {
			return line, true
		}
		return "omni can't say in plain words what this change does. The exact change is below.", false
	}
	if server, ok := strings.CutPrefix(s.Source, "mcp:"); ok && plainName(server) {
		return "Use the connected app " + quote(server), true
	}
	if s.Tool == "mcp" || s.Tool == "mcp_script" {
		if args, ok := object(s.Command); ok {
			if server, ok := text(args, "server"); ok && plainName(server) {
				return "Use the connected app " + quote(server), true
			}
		}
	}
	return Unknown, false
}

// Fill puts omni's question and line on r, over anything a caller put there.
func Fill(r *event.ApprovalRequest) {
	r.Question = Question(*r)
	r.Summary, r.Described = Step(*r)
}

// reach is what a yes opens besides the command, for a command that names hosts.
func reach(s event.Subject) string {
	if len(s.Hosts) == 0 {
		return ""
	}
	sites, ok := siteNames(s.Hosts)
	if !ok {
		sites = "the sites named below"
	}
	return ", and let commands you allow reach " + sites + " from now on"
}

// onlyHosts says a request's yes would let commands reach its hosts and do nothing
// else: the question omni asks after a command found a site shut, which names the
// command, a line of shell, only as what found it. A call asking to leave the sandbox
// names its call's arguments, a JSON object, and its yes runs the command as well.
// Anything that reads as arguments is taken for the second, however its keys are
// spelled, so the lighter words are never said of a yes that runs something.
func onlyHosts(s event.Subject) bool {
	if len(s.Hosts) == 0 {
		return false
	}
	return s.Escalation == "" || !strings.HasPrefix(strings.TrimSpace(s.Command), "{")
}

// siteNames are hosts as a person reads them: the site, with its port only when it
// isn't the web's own. Each must be a host:port as omni's egress proxy names one, or
// none is said.
func siteNames(hosts []string) (string, bool) {
	var said []string
	for _, h := range hosts {
		host, port, err := net.SplitHostPort(h)
		if err != nil {
			return "", false
		}
		if got, ok := HostPort("https://" + h); !ok || got != h {
			return "", false
		}
		if port == "443" || port == "80" {
			said = append(said, host)
		} else {
			said = append(said, h)
		}
	}
	return joinAnd(said), len(said) > 0
}

// ownTool says a tool's name is one of omni's own that it words by what the call does.
func ownTool(tool string) bool { return tool == "bash" || tool == "trash" || tool == "edit" }

// plainTool is a tool's name a question can say as it is.
func plainTool(tool string) bool {
	for _, c := range tool {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return tool != "" && len(tool) <= 40
}

// Question is what a person is asked: a question, worded by kind.
func Question(r event.ApprovalRequest) string {
	s := r.Subject
	switch {
	case s.Type == "ask":
		return "Answer omni's question?"
	case s.Consequence != nil:
		return "Allow omni to do this?"
	case s.Document != nil:
		return "Allow omni to change this document?"
	case s.Schedule != nil:
		return "Allow omni to set up this task?"
	case onlyHosts(s):
		if sites, ok := siteNames(s.Hosts); ok {
			return "Allow omni's commands to reach " + sites + "?"
		}
		return "Allow omni's commands to reach these sites?"
	case s.Escalation == "network":
		return "Allow omni to run this command with internet access?"
	case s.Escalation == "full":
		return "Allow omni to run this command with full access to your Mac?"
	case strings.HasPrefix(s.Source, "mcp:"):
		return policy.TaintGateTitle("mcp")
	case s.Wrapped && ownTool(s.Tool):
		return "Allow omni to use this tool?"
	case plainTool(s.Tool):
		return policy.TaintGateTitle(s.Tool)
	case s.Tool != "":
		return "Allow omni to use this tool?"
	}
	return "Allow omni to do this?"
}

// bash is a bash call's command in plain words. The command is the call's arguments as
// the session has them, a JSON object, or the command itself.
func bash(command string) (string, bool) {
	args, ok := object(command)
	if !ok {
		return shellCommand(command)
	}
	cmd, ok := text(args, "command")
	if !ok {
		return "", false
	}
	background := false
	for k, v := range args {
		switch k {
		case "command", "timeout_ms", "escalate", "justification", "tty", "description":
		case "background":
			background = string(v) == "true"
		default:
			// stdin to a task, a signal, a watch: not what this reads.
			return "", false
		}
	}
	line, ok := shellCommand(cmd)
	if ok && background {
		line += ", in the background"
	}
	return line, ok
}

// object reads command as one JSON object, refusing a key given twice or two that
// differ only in case, of which a tool may take either.
func object(command string) (map[string]json.RawMessage, bool) {
	if !strings.HasPrefix(strings.TrimSpace(command), "{") {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(command)))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		k, _ := t.(string)
		var v json.RawMessage
		if dec.Decode(&v) != nil || seen[strings.ToLower(k)] {
			return nil, false
		}
		seen[strings.ToLower(k)] = true
		out[k] = v
	}
	if _, err := dec.Token(); err != nil || dec.More() {
		return nil, false
	}
	return out, true
}

func text(args map[string]json.RawMessage, key string) (string, bool) {
	var s string
	raw, ok := args[key]
	if !ok || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// plainName says whether s reads as a name and nothing else: letters and digits of any
// script, spaces, and the few signs names have. Quotes of any kind, brackets, signs a
// shell reads, controls and anything that draws as nothing make it not one, as does a
// name too long to read at a glance.
func plainName(s string) bool {
	if s == "" || len([]rune(s)) > maxName || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") || strings.Contains(s, "  ") {
		return false
	}
	if !readsAsOne(s) {
		return false
	}
	for _, r := range s {
		switch {
		case r < 0x7f && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'):
		case strings.ContainsRune("._-/ ,+@%:=", r):
		case r >= 0x7f && (unicode.IsLetter(r) || unicode.IsDigit(r)) && !unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		default:
			return false
		}
	}
	return true
}

// readsAsOne says a name draws as the one name it is, in a line that may name others:
// no two spaces of any kind in a row, which hide how many there are; no right-to-left
// letters, which reorder what is drawn around them; no letter that draws as a quote
// mark (ʼ, ʻ, ʺ); and no comma and space beside a single quote mark, which can make
// one name read as two ("a’, ‘b").
func readsAsOne(s string) bool {
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if space {
				return false
			}
			space = true
		} else {
			space = false
		}
		if rightToLeft(r) || strings.ContainsRune("ʹʺʻʼʽˈˊˋˮ˝ꞌ", r) {
			return false
		}
	}
	return !strings.Contains(s, ", ") || !strings.ContainsAny(s, "'‘’‛′")
}

// rightToLeft says r is drawn right to left: Hebrew, Arabic and the other scripts
// written that way, and their presentation forms.
func rightToLeft(r rune) bool {
	return r >= 0x0590 && r <= 0x08ff || r >= 0xfb1d && r <= 0xfdff || r >= 0xfe70 && r <= 0xfeff ||
		r >= 0x10800 && r <= 0x10fff || r >= 0x1e800 && r <= 0x1efff
}

// schedule is a schedule's ask in one line, in omni's words alone: when it runs and
// until when, and that a command runs first where one does. The name the agent gave it
// is shown apart from this line, as the agent's, so it can't speak in omni's voice.
func schedule(t event.ScheduleTerms) string {
	line := "Set up a task to run " + t.When
	if t.Check != "" {
		line += ", first running a command the agent wrote to see whether to go on"
	}
	return line
}

// quote is a name as a line shows it.
func quote(s string) string { return "“" + s + "”" }

// cells says what an edit that is all cells' values does to a workbook, by how many
// cells it fills in, changes and empties, and in how many rows: "Fill in 36 cells
// across 4 rows of “museum hours.xlsx”". It counts what omni's preview found, so it
// is omni's own; false where the preview has no cells.
func cells(d event.DocumentPreview) (string, bool) {
	if len(d.Cells) == 0 || len(d.Cells) != d.Changes || d.Omitted > 0 || d.Cut {
		return "", false
	}
	added, changed, emptied := 0, 0, 0
	rows := map[string]bool{}
	for _, c := range d.Cells {
		switch {
		case c.Before == nil:
			added++
		case c.After == nil:
			emptied++
		default:
			changed++
		}
		row := strings.TrimLeft(c.Cell, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
		rows[c.Sheet+"\x00"+row] = true
	}
	var parts []string
	for _, p := range []struct {
		n    int
		verb string
	}{{added, "fill in"}, {changed, "change"}, {emptied, "empty"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d %s", p.verb, p.n, map[bool]string{true: "cell", false: "cells"}[p.n == 1]))
		}
	}
	line := joinAnd(parts)
	line = strings.ToUpper(line[:1]) + line[1:]
	if n := len(rows); n > 1 {
		return fmt.Sprintf("%s across %d rows of %s", line, n, quote(d.Path)), true
	}
	return line + " in " + quote(d.Path), true
}
