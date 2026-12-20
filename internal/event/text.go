package event

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Text renders the item for a terminal or a pipe. It is what the CLI prints,
// and any other plain-text client can rely on the same promises:
//
//   - It never fails and is never empty. A kind this build doesn't know gets a
//     generic row, so an older CLI keeps working.
//   - It is one row: a line starting in column 0, and maybe more lines, each
//     indented. So a line in column 0 always starts a row, and text from a
//     model, a tool or a peer can't pass itself off as one.
//   - It has no trailing newline and no styling. Colour, if it ever comes, is
//     the caller's job.
//   - Control characters are gone, so no text in a log can drive the terminal.
//
// Text renders one entry at a time. An update has the same Item.ID as what it
// updates, so a stream of entries shows a tool call once per status.
func (it Item) Text() string {
	if it.Body == nil {
		return "[no body]"
	}
	row := Clean(it.Body.text())
	if row == "" {
		row = Clean("[" + string(it.Kind()) + "]")
	}
	return strings.ReplaceAll(row, "\n", "\n  ")
}

// Clean removes what a terminal would act on rather than show. Anything from a
// log that reaches a terminal goes through it, as Text does for items.
func Clean(s string) string {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		switch {
		case r < 0x20, r >= 0x7f && r <= 0x9f: // C0, DEL and C1, including ESC and CSI
			return -1
		case r >= 0x2028 && r <= 0x202e, r >= 0x2066 && r <= 0x2069: // line breaks and bidi controls
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// Excerpt makes text fit a one-line label: cleaned, with every run of whitespace
// down to one space, and cut to at most limit characters, the last of them an
// ellipsis if anything was cut.
func Excerpt(text string, limit int) string {
	line := strings.Join(strings.Fields(Clean(text)), " ")
	if utf8.RuneCountInString(line) <= limit {
		return line
	}
	kept := []rune(line)[:max(limit-1, 0)]
	return strings.TrimRight(string(kept), " ") + "…"
}

func partsText(parts []Part) string {
	lines := make([]string, 0, len(parts))
	for _, p := range parts {
		switch {
		case p.Artifact != nil:
			lines = append(lines, "[attached "+p.Artifact.Name+"]")
		case p.Type == PartText:
			lines = append(lines, p.Text)
		default:
			lines = append(lines, "["+p.Type+"]")
		}
	}
	return strings.Join(lines, "\n")
}

func (m UserMessage) text() string {
	source := string(m.Source)
	if m.Source == SourceHuman {
		source = "you"
	}
	return source + ": " + partsText(m.Content)
}

func (m AssistantMessage) text() string { return partsText(m.Content) }

func (r Reasoning) text() string { return "thinking: " + r.Summary }

func (c ToolCall) text() string {
	title := c.Title
	if title == "" {
		title = c.Tool
	}
	return "[" + string(c.Status) + "] " + title
}

func (d Diff) text() string {
	var b strings.Builder
	b.WriteString("diff")
	for _, c := range d.Changes {
		fmt.Fprintf(&b, "\n%s %s", c.Change, c.Path)
		if c.From != "" {
			fmt.Fprintf(&b, " (from %s)", c.From)
		}
		if c.Added != 0 || c.Removed != 0 {
			fmt.Fprintf(&b, " +%d -%d", c.Added, c.Removed)
		}
		if c.Omitted > 0 {
			fmt.Fprintf(&b, " (%d changes omitted)", c.Omitted)
		}
	}
	return b.String()
}

func (t Todo) text() string {
	var b strings.Builder
	b.WriteString("todo")
	for _, s := range t.Steps {
		mark := "?"
		switch s.Status {
		case StepPending:
			mark = " "
		case StepInProgress:
			mark = "~"
		case StepCompleted:
			mark = "x"
		}
		fmt.Fprintf(&b, "\n[%s] %s", mark, s.Text)
		if s.TaskID != "" {
			fmt.Fprintf(&b, " (%s)", s.TaskID)
		}
	}
	return b.String()
}

func (a ApprovalRequest) text() string {
	if c := a.Subject.Consequence; c != nil {
		return c.text(a.ReasonCode)
	}
	row := "approval needed: "
	if a.Subject.Escalation != "" {
		row += "grants " + string(a.Subject.Escalation) + ": "
	}
	// One line, so that anything a title quotes can't start a line of omni's own.
	row += strings.Join(strings.Fields(a.Title), " ")
	if a.ReasonCode != "" {
		row += " (" + string(a.ReasonCode) + ")"
	}
	// Quoted, so it stays on its line and in the agent's mouth.
	if a.Justification != "" {
		row += "\nthe agent says: " + strconv.Quote(a.Justification)
	}
	return row
}

// valueWords are how a terminal labels a consequence's values.
var valueWords = map[ValueLabel]string{
	ValueTyped:       "it types",
	ValueAddress:     "address",
	ValueTypedBefore: "typed on this site before, which this may send",
	ValueControl:     "the page calls it",
	ValueSavedAs:     "saved in the task's folder (omni adds the file type) as",
}

// text is a step's question, a line for each part. omni's sentences come first and
// each on its own line, and a value is quoted under omni's label, so nothing in one
// can read as omni's, or come after what it says about undoing.
func (c Consequence) text(reason ApprovalReason) string {
	one := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	row := "approval needed: " + one(c.Summary)
	if reason != "" {
		row += " (" + string(reason) + ")"
	}
	row += "\nsite: " + one(c.Site)
	if c.Frame != "" {
		row += "\nfrom a link in a frame of: " + one(c.Frame)
	}
	if c.Inside != "" {
		row += "\ninside a page of: " + one(c.Inside)
	}
	if c.SendsTo != "" {
		row += "\nsends to: " + one(c.SendsTo)
	}
	if c.Unasked > 0 {
		row += fmt.Sprintf("\ntaken here without asking: %d steps", c.Unasked)
	}
	row += "\nbrowser: " + one(c.Browser)
	for _, v := range c.Values {
		label := valueWords[v.Label]
		if label == "" {
			label = "value"
		}
		// Escaped down to printable ASCII, as a character that draws as nothing, or
		// looks like another, could hide what a value holds. The mark for an
		// address's query left out is omni's own, and stays as it reads.
		quoted := strconv.QuoteToASCII(v.Value)
		if v.Label == ValueAddress {
			parts := strings.Split(v.Value, ScrubbedQuery)
			for i, p := range parts {
				q := strconv.QuoteToASCII(p)
				parts[i] = q[1 : len(q)-1]
			}
			quoted = `"` + strings.Join(parts, ScrubbedQuery) + `"`
		}
		if v.Cut > 0 {
			more := fmt.Sprintf("%d characters more aren't", v.Cut)
			if v.Cut == 1 {
				more = "1 character more isn't"
			}
			quoted += " (cut short: " + more + " shown)"
		}
		row += "\n" + label + ": " + quoted
	}
	if c.Data != "" {
		row += "\ndata: " + one(c.Data)
	}
	row += "\nundo: " + one(c.UndoText)
	if c.PersonOnly {
		row += "\nonly you can say yes to this, in the omni app or a terminal of your own"
	}
	return row
}

func (s Activity) text() string {
	return "browser: " + strings.Join(strings.Fields(s.Text), " ")
}

func (d DocumentCheck) text() string {
	one := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	var b strings.Builder
	b.WriteString("document check")
	for _, f := range d.Files {
		switch {
		case len(f.Findings) == 0:
			fmt.Fprintf(&b, "\n%s: no problems found", one(f.Path))
		default:
			fmt.Fprintf(&b, "\n%s:", one(f.Path))
			for _, x := range f.Findings {
				b.WriteString("\n  " + one(x.Text))
			}
		}
	}
	if len(d.Added) > 0 {
		names := make([]string, len(d.Added))
		for i, a := range d.Added {
			names[i] = one(a)
		}
		b.WriteString("\nnew files: " + strings.Join(names, ", "))
	}
	return b.String()
}

func (a ApprovalDecision) text() string {
	row := fmt.Sprintf("approval %s: %s by %s", a.ApprovalID, a.Decision, a.By)
	switch {
	case a.IsAutomatic && a.ReasonCode != "":
		row += fmt.Sprintf(" (automatic: %s)", a.ReasonCode)
	case a.IsAutomatic:
		row += " (automatic)"
	}
	return row
}

func (p PeerMessage) text() string {
	body := string(p.Body)
	var s string
	var envelope struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	if json.Unmarshal(p.Body, &s) == nil {
		body = s
	} else if json.Unmarshal(p.Body, &envelope) == nil && len(envelope.Parts) > 0 {
		body = envelope.Parts[0].Text
	}
	if f := p.Schedule; f != nil {
		who := "a person"
		if f.WrittenByAgent {
			who = "agent session " + f.WrittenBy
		}
		text := fmt.Sprintf("schedule %s fired, written by %s, approved by %s: %s", f.ID, who, cmp.Or(f.ApprovedBy, "nobody, as a short one-shot with a person there"), body)
		if f.Check != nil {
			text += fmt.Sprintf(" (its check exited %d)", f.Check.ExitCode)
		}
		return text
	}
	return fmt.Sprintf("peer %s (%s, %s): %s", p.From, p.Type, p.Authority, body)
}

func (t Task) text() string { return fmt.Sprintf("task %s (%s): %s", t.TaskID, t.TaskKind, t.State) }

func (c ChildSession) text() string { return fmt.Sprintf("child %s: %s", c.SessionID, c.State) }

func (r Result) text() string { return fmt.Sprintf("result (%s): %s", r.Status, r.Summary) }

func (m ModelCall) text() string {
	return fmt.Sprintf("model %s (%s thread %s)", m.Model, m.ThreadKind, m.ThreadID)
}

// count shows a number that may be unknown, which is not the same as zero.
func count(n *int64) string {
	if n == nil {
		return "?"
	}
	return strconv.FormatInt(*n, 10)
}

func (u Usage) text() string {
	var fields []string
	for _, m := range u.Models {
		fields = append(fields, fmt.Sprintf("%s %s in %s out", m.Model, count(m.InputTokens), count(m.OutputTokens)))
	}
	if u.Context != nil {
		fields = append(fields, fmt.Sprintf("context %s/%s", count(u.Context.Used), count(u.Context.Size)))
	}
	if u.Cost != nil {
		fields = append(fields, fmt.Sprintf("%g %s (%s)", u.Cost.Amount, u.Cost.Currency, u.Cost.Basis))
	}
	for _, schema := range u.Schemas {
		fields = append(fields, fmt.Sprintf("%s %d tools %d bytes, %d loaded", schema.Source, schema.Tools, schema.CatalogBytes, schema.LoadedBytes))
	}
	return "usage (" + u.Scope + "): " + strings.Join(fields, ", ")
}

func (c Compaction) text() string {
	return fmt.Sprintf("compacted %d-%d: %s", c.Summarises.From, c.Summarises.To, c.Summary)
}

// A taint's reason names what was read, a file name among it, and a file name can
// hold a line break: on its own line, the rest of it would read as a row of its own.
// So the mark is one row, its line breaks written out.
func (t Taint) text() string {
	reason, source := oneRow(t.Reason), oneRow(t.Source)
	if t.By == "" {
		return fmt.Sprintf("tainted: %s (%s)", reason, source)
	}
	return fmt.Sprintf("tainted by a %s: %s (%s)", t.By, reason, source)
}

// oneRow writes out what would start a new row or column, and doubles a backslash, so
// a name that holds a backslash and an n reads apart from one with a line break. Any
// other control character, and what moves or turns text on a terminal without being
// seen (a line or paragraph separator, a direction mark or override), is written out
// as \u{XXXX}, so a name can't make a row look like something else.
func oneRow(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsControl(r), unseen(r):
			fmt.Fprintf(&b, `\u{%04X}`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// unseen are the format characters that move or turn text without showing: the line
// and paragraph separators, and the direction marks, embeddings, overrides and
// isolates.
func unseen(r rune) bool {
	switch {
	case r == 0x2028, r == 0x2029, r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

func (n Notice) text() string { return fmt.Sprintf("%s %s: %s", n.Level, n.Code, n.Text) }

func (g FolderGrant) text() string { return fmt.Sprintf("granted %s: %s", g.Access, g.Path) }

func (g NetworkGrant) text() string { return "network " + onOff(g.Allow) }

func (g GitWriteGrant) text() string { return "git config writes " + onOff(g.Allow) }

func onOff(on bool) string {
	if on {
		return "granted"
	}
	return "withdrawn"
}

func (s MCPSignIn) text() string {
	row := fmt.Sprintf("mcp %s %s (%s)", s.Server, s.Text, s.URL)
	switch s.Remedy {
	case RemedySignIn:
		row += ": omni mcp login"
	case RemedyToken:
		row += ": omni mcp token"
	}
	return row
}

func (s MCPServer) text() string { return fmt.Sprintf("mcp server %s %s", s.Server, s.State) }

func (p ContextPrefix) text() string {
	row := fmt.Sprintf("context prefix: %s, %d tools", p.Model, len(p.Tools))
	if p.Reason != "" {
		row += " (" + p.Reason + ")"
	}
	return row
}

func (o ModelOutput) text() string {
	return fmt.Sprintf("model output: %s, %d items", o.Family, len(o.Items))
}

func (t Tombstone) text() string {
	if t.Of == "" {
		return "removed"
	}
	return "removed " + string(t.Of)
}

func (u Unknown) text() string {
	if u.Malformed != "" {
		return "[" + string(u.Type) + ", which this omni can't read]"
	}
	return "[" + string(u.Type) + "]"
}
