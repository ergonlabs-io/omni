// Package approvalview shows a person what an approval would do, the same way
// wherever they are asked: in a terminal by omni approve, and in the dialog the
// daemon shows for the omni app.
package approvalview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// ReadCapture reads a capture a session's log names. gone says it is no longer kept.
type ReadCapture func(session event.SessionID, ref event.Capture) (data []byte, gone bool, err error)

// WholeEnds is how much of each end of a whole address is shown, in characters,
// unless all of it is asked for. Data can sit anywhere in a query, padded out to
// push it past a bound, so the cut is in the middle and said in omni's words.
const WholeEnds = 1000

func one(s string) string {
	s = strings.Join(strings.Fields(event.Clean(s)), " ")
	if s == "" {
		return "-"
	}
	return s
}

// Addresses shows the addresses a step goes to with their query and fragment, which
// the log leaves out and keeps for the person as a capture. Data a navigation carries
// out is in the query, so a person can't judge one without it. A typed text stays
// withheld, as a terminal's scrollback keeps what it is shown.
//
// An address is the model's words, and may be a page's: it is quoted with every
// character that isn't printable ASCII escaped (strconv.QuoteToASCII), so a control
// character or terminal escape never acts, a line of omni's can't start in it, and a
// character that draws as nothing, such as a variation selector, still shows.
//
// Where the consequence names an address and no whole one can be shown, it says so,
// so a person never takes the cut address for all of it. With all, nothing is cut.
// whole says whether every address the consequence names was shown, all of it.
func Addresses(w io.Writer, indent string, c event.Consequence, read ReadCapture, all bool) (whole bool) {
	expects := slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return v.Label == event.ValueAddress })
	whole = true
	if c.Detail == nil || read == nil {
		if expects {
			fmt.Fprintf(w, "%swhole address: isn't available to this client, so what its query sends isn't shown\n", indent)
		}
		return !expects
	}
	unread := func(why string) {
		whole = !expects
		if expects {
			fmt.Fprintf(w, "%swhole address: couldn't be read: %s, so what its query sends isn't shown\n", indent, why)
		}
	}
	if c.Detail.Session == "" {
		unread("the approval names no session that keeps it")
		return
	}
	data, gone, err := read(c.Detail.Session, *c.Detail)
	var kept struct {
		Values []event.ConsequenceValue `json:"values"`
	}
	switch {
	case err != nil:
		unread(one(err.Error()))
		return
	case gone:
		whole = !expects
		if expects {
			fmt.Fprintf(w, "%swhole address: no longer kept, so what its query sends isn't shown\n", indent)
		}
		return
	case json.Unmarshal(data, &kept) != nil:
		unread("what is kept isn't omni's list of values")
		return
	}
	shown := 0
	for _, v := range kept.Values {
		if v.Label != event.ValueAddress {
			continue
		}
		shown++
		chars := []rune(strings.ToValidUTF8(v.Value, string(utf8.RuneError)))
		if all || len(chars) <= 2*WholeEnds {
			fmt.Fprintf(w, "%swhole address: %s\n", indent, strconv.QuoteToASCII(string(chars)))
			continue
		}
		fmt.Fprintf(w, "%swhole address, start: %s\n", indent, strconv.QuoteToASCII(string(chars[:WholeEnds])))
		fmt.Fprintf(w, "%swhole address, end: %s\n", indent, strconv.QuoteToASCII(string(chars[len(chars)-WholeEnds:])))
		fmt.Fprintf(w, "%swhole address: %d characters between them are not shown, which may carry data; omni approve --whole shows them\n",
			indent, len(chars)-2*WholeEnds)
		whole = false
	}
	if shown == 0 {
		unread("what is kept holds no address")
	}
	return whole
}

// Withheld says, for a step whose typed text omni keeps from view, that it isn't
// shown, so a person never takes the placeholder for the text.
func Withheld(w io.Writer, indent string, c event.Consequence) {
	if slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return event.IsWithheld(v.Value) }) {
		fmt.Fprintf(w, "%swhat it types isn't shown: omni keeps typed text out of view\n", indent)
	}
}

// Typed shows the text a step types, and what was typed on the site before that a
// submit may send, whole and quoted, from the approval's capture. A page's script can
// read a field as it is typed, so typing is giving the text to the site, and a person
// can't judge that without reading it. It is for the daemon's own dialog, which only
// the person at this computer sees; a terminal keeps what it is shown, so omni
// approve says the text is withheld instead (Withheld).
// whole says whether every typed text the consequence names was shown.
func Typed(w io.Writer, indent string, c event.Consequence, read ReadCapture) (whole bool) {
	typed := func(l event.ValueLabel) bool { return l == event.ValueTyped || l == event.ValueTypedBefore }
	// A text already among the values is shown with them; one withheld there is in the
	// capture.
	withheld := func(v event.ConsequenceValue) bool { return typed(v.Label) && event.IsWithheld(v.Value) }
	expects := slices.ContainsFunc(c.Values, withheld)
	if !expects {
		return true
	}
	if c.Detail == nil || read == nil || c.Detail.Session == "" {
		fmt.Fprintf(w, "%swhat it types: isn't available here, so it isn't shown\n", indent)
		return false
	}
	data, gone, err := read(c.Detail.Session, *c.Detail)
	var kept struct {
		Values []event.ConsequenceValue `json:"values"`
	}
	switch {
	case err != nil:
		fmt.Fprintf(w, "%swhat it types: couldn't be read: %s\n", indent, one(err.Error()))
		return false
	case gone:
		fmt.Fprintf(w, "%swhat it types: no longer kept, so it isn't shown\n", indent)
		return false
	case json.Unmarshal(data, &kept) != nil:
		fmt.Fprintf(w, "%swhat it types: what is kept isn't omni's list of values\n", indent)
		return false
	}
	want := 0
	for _, v := range c.Values {
		if withheld(v) {
			want++
		}
	}
	shown := 0
	for _, v := range kept.Values {
		if !typed(v.Label) {
			continue
		}
		shown++
		label := "what it types, whole"
		if v.Label == event.ValueTypedBefore {
			label = "typed there before, whole, which this may send"
		}
		fmt.Fprintf(w, "%s%s: %s\n", indent, label, strconv.QuoteToASCII(strings.ToValidUTF8(v.Value, string(utf8.RuneError))))
	}
	if shown != want {
		fmt.Fprintf(w, "%swhat it types: what is kept doesn't match the request\n", indent)
		return false
	}
	return true
}

// Document shows what a document edit would change. The path, its source and each
// line of the patch are the document's own words, so each is quoted (Quote), whole,
// behind omni's "| ", where none can pass for a line of omni's or hide a character.
// whole says whether all of the change was shown.
func Document(w io.Writer, indent string, d event.DocumentPreview) (whole bool) {
	what := "edits " + Quote(d.Path)
	switch {
	case d.New && d.Source != "":
		what = "makes " + Quote(d.Path) + " from " + Quote(d.Source)
	case d.Source != "":
		what += " from " + Quote(d.Source)
	}
	fmt.Fprintf(w, "%sdocument: %s, %d %s\n", indent, what, d.Changes, map[bool]string{true: "change", false: "changes"}[d.Changes == 1])
	for _, line := range strings.Split(strings.TrimSuffix(d.Patch, "\n"), "\n") {
		fmt.Fprintf(w, "%s  | %s\n", indent, Quote(line))
	}
	switch {
	case d.Omitted > 0:
		fmt.Fprintf(w, "%sthe change shown is cut short: %d of %d changes are left out\n", indent, d.Omitted, d.Changes)
	case d.Cut:
		fmt.Fprintf(w, "%sthe change shown is cut short\n", indent)
	}
	return d.Omitted == 0 && !d.Cut
}

// Visible shows every character of s that would draw as nothing, or change how what
// is near it draws, as \u{...}, and each run of spaces within a line by its length, and
// leaves the rest, line breaks included. Nothing is dropped, so what is shown is all of
// what is there.
func Visible(s string) string {
	s = markSpaces(strings.ToValidUTF8(s, string(utf8.RuneError)))
	if !strings.ContainsFunc(s, personprompt.Hidden) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if personprompt.Hidden(r) {
			fmt.Fprintf(&b, "\\u{%x}", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Quote is a value of the model's or a page's, as a person is shown it: quoted, every
// character that isn't printable ASCII escaped, so none acts, hides, or starts a line,
// and a run of spaces shown by its length (\u{20*N}), so one long enough to wrap
// can't put what follows it at the start of a row of its own. A backslash in the value
// is shown doubled, so nothing in a value reads as one of these escapes.
func Quote(s string) string { return markSpaces(strconv.QuoteToASCII(s)) }

// markSpaces shows each run of two or more spaces that isn't at the start of a line
// as \u{20*N}, its end marked so that a digit after it reads as text.
func markSpaces(s string) string {
	if !strings.Contains(s, "  ") {
		return s
	}
	var b strings.Builder
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			b.WriteByte('\n')
		}
		lead := len(line) - len(strings.TrimLeft(line, " "))
		b.WriteString(line[:lead])
		rest := line[lead:]
		for rest != "" {
			j := strings.Index(rest, "  ")
			if j < 0 {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:j])
			n := len(rest[j:]) - len(strings.TrimLeft(rest[j:], " "))
			fmt.Fprintf(&b, "\\u{20*%d}", n)
			rest = rest[j+n:]
		}
	}
	return b.String()
}

// toolName is a tool's name as shown: bare if it is plainly a name, quoted otherwise.
func toolName(tool string) string {
	if tool != "" && strings.Trim(tool, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.:-/") == "" {
		return tool
	}
	return Quote(tool)
}

// ErrUnclearCall is a call whose arguments can't be shown as what the tool would get:
// one named twice, or two named alike but for case, of which a tool may take either.
var ErrUnclearCall = errors.New("the call names an argument more than once, or two whose names differ only in case, so which one the tool takes can't be shown")

// Call shows what a tool would be run with, all of it. A call's arguments as a JSON
// object, as a session's are, get a line each, its command first, so a command reads as
// itself and nothing else it is given is out of view; anything else is shown whole.
// Each value is quoted to ASCII, and one that isn't a string is shown as exact JSON,
// to ASCII too.
func Call(w io.Writer, indent, tool, command string) error {
	args, err := callArgs(command)
	if err != nil {
		return err
	}
	if args == nil {
		_, err := fmt.Fprintf(w, "%s%s: %s\n", indent, toolName(tool), Quote(command))
		return err
	}
	for _, a := range args {
		v := a.raw
		if s, ok := a.str(); ok {
			v = Quote(s)
		}
		if _, err := fmt.Fprintf(w, "%s%s %s: %s\n", indent, toolName(tool), Quote(a.key), v); err != nil {
			return err
		}
	}
	return nil
}

type callArg struct {
	key, raw string
}

func (a callArg) str() (string, bool) {
	var s string
	if strings.HasPrefix(a.raw, `"`) && json.Unmarshal([]byte(a.raw), &s) == nil {
		return s, true
	}
	return "", false
}

// callArgs reads command as a JSON object's arguments, command first and the rest by
// name; nil if it isn't one.
func callArgs(command string) ([]callArg, error) {
	dec := json.NewDecoder(strings.NewReader(command))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil
	}
	var args []callArg
	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil
		}
		key, _ := t.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, nil
		}
		if seen[foldKey(key)] {
			return nil, ErrUnclearCall
		}
		seen[foldKey(key)] = true
		var b bytes.Buffer
		if json.Compact(&b, raw) != nil {
			return nil, nil
		}
		args = append(args, callArg{key, asciiJSON(b.String())})
	}
	if _, err := dec.Token(); err != nil || dec.More() || len(args) == 0 {
		return nil, nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, nil
	}
	slices.SortStableFunc(args, func(a, b callArg) int {
		switch {
		case a.key == b.key:
			return 0
		case a.key == "command":
			return -1
		case b.key == "command":
			return 1
		}
		return strings.Compare(a.key, b.key)
	})
	return args, nil
}

// foldKey is a key as encoding/json matches it to a field: two keys with the same one
// name the same argument, and the last wins. Lower case isn't enough, as the long s
// (U+017F) and the Kelvin sign fold to s and k there.
func foldKey(key string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				return next
			}
			r = next
		}
	}, key)
}

// asciiJSON is exact JSON with every character past ASCII, or a control, as a \u
// escape, which is the same JSON.
func asciiJSON(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 0x20 && r < 0x7f:
			b.WriteRune(r)
		case r > 0xffff:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&b, "\\u%04x\\u%04x", r1, r2)
		default:
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}

// AgentWords shows what the agent says of a request that isn't a browser step, each
// part quoted under omni's label: what it would grant, its title and its reason. A
// reason longer than most runes, when most is above 0, is cut there and says how
// much more there is.
func AgentWords(w io.Writer, indent string, r event.ApprovalRequest, most int) {
	if r.Subject.Escalation != "" {
		fmt.Fprintf(w, "%sit grants: %s\n", indent, Quote(string(r.Subject.Escalation)))
	}
	if r.Title != "" {
		fmt.Fprintf(w, "%sthe agent's title for it: %s\n", indent, Quote(r.Title))
	}
	if j := []rune(r.Justification); len(j) > 0 {
		said := Quote(string(j))
		if most > 0 && len(j) > most {
			said = Quote(string(j[:most])) + fmt.Sprintf(" and %d characters more", len(j)-most)
		}
		fmt.Fprintf(w, "%sthe agent says: %s\n", indent, said)
	}
}

// Mark is a value of the model's or a page's as the dialog shows it: between « and »,
// with every character that isn't printable ASCII escaped as Quote escapes it, and a
// run of spaces shown by its length. Only a plain " is left as it is, so a command
// reads as itself and not as a mass of \". « and » are past ASCII, so a value can't
// close its own quote, and a backslash is shown doubled, so nothing reads as an escape.
func Mark(s string) string { return markWith(s, nil) }

// MarkProse is Mark for words that no shell, parser or program reads: a text cell's
// value, the agent's reason, a session's first message. Web text is full of typographic
// dashes and quotes, and \u2019 in every other word is hard to read, so these few are
// drawn as themselves: none is a letter, none can close «», and none draws as nothing,
// so no word can pass for another and nothing is hidden. Anything else past ASCII,
// spaces other than the plain one included, is escaped as Mark escapes it.
//
// Two places stay as Mark shows them: an ellipsis at the end, which would read as omni
// cutting the value, and a dash before a digit at the start, which would read as a
// minus sign. Which values are prose is chosen where they are shown, never by looking
// at them; anything a command, path, address or page could read stays Mark.
func MarkProse(s string) string {
	if r, n := utf8.DecodeRuneInString(s); (r == '\u2013' || r == '\u2014') && len(s) > n && s[n] >= '0' && s[n] <= '9' {
		return Mark(s)
	}
	return markWith(s, func(r rune, last bool) bool { return proseMarks[r] && !(r == '\u2026' && last) })
}

// proseMarks are the characters MarkProse draws as themselves, each with the ASCII it
// reads as: en and em dash, curly single and double quotes, and the ellipsis.
var proseMarks = map[rune]bool{'\u2013': true, '\u2014': true, '\u2018': true, '\u2019': true, '\u201c': true, '\u201d': true, '\u2026': true}

// proseSwap says whether a change from before to after could change one of proseMarks
// for the ASCII it reads as, or the other way, anywhere in the value, alongside other
// changes or not: its marks and their look-alikes (- ' " .), in order, differ. MarkProse
// would draw such a swap as no change, so a person couldn't see it.
func proseSwap(before, after string) bool {
	if !strings.ContainsFunc(before, isProseMark) && !strings.ContainsFunc(after, isProseMark) {
		return false
	}
	return lookAlikes(before) != lookAlikes(after)
}

func isProseMark(r rune) bool { return proseMarks[r] }

func lookAlikes(s string) string {
	var b strings.Builder
	for _, r := range s {
		if proseMarks[r] || strings.ContainsRune(`-'".`, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// markWith is Mark, with the characters keep says drawn as themselves.
func markWith(s string, keep func(r rune, last bool) bool) string {
	var b strings.Builder
	b.WriteString("«")
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, s[0])
		case r == '"':
			b.WriteByte('"')
		case keep != nil && keep(r, n == len(s)):
			b.WriteRune(r)
		default:
			q := strconv.QuoteToASCII(s[:n])
			b.WriteString(q[1 : len(q)-1])
		}
		s = s[n:]
	}
	b.WriteString("»")
	return markSpaces(b.String())
}

// argWords are omni's labels for the arguments of a native call that aren't its
// command. Any other is shown by its own name, quoted.
var argWords = map[string]string{
	"background":    "runs in the background",
	"escalate":      "access it asks for",
	"justification": "the agent says",
	"timeout_ms":    "time limit in milliseconds",
	"tty":           "in a terminal",
	"description":   "the agent's note",
}

// Command shows what a call would run, all of it: a command a line at a time, each
// line marked (Mark) behind omni's "| ", where no line of it can pass for omni's, and
// each other argument of a call on a line of its own under omni's label for it, but
// for a text argument skip says is shown elsewhere in the same dialog. A call that
// names an argument twice is refused (ErrUnclearCall), as Call refuses it.
func Command(w io.Writer, indent, command string, skip func(key, value string) bool) error {
	args, err := callArgs(command)
	if err != nil {
		return err
	}
	lines := func(s string) {
		for _, line := range strings.Split(s, "\n") {
			fmt.Fprintf(w, "%s| %s\n", indent, Mark(line))
		}
	}
	if args == nil {
		lines(command)
		return nil
	}
	for _, a := range args {
		s, isText := a.str()
		if a.key == "command" && isText {
			lines(s)
			continue
		}
		if isText && skip != nil && skip(a.key, s) {
			continue
		}
		label, ok := argWords[a.key]
		if !ok {
			label = Mark(a.key)
		}
		v := a.raw
		if isText {
			v = Mark(s)
		}
		fmt.Fprintf(w, "%s%s: %s\n", indent, label, v)
	}
	return nil
}

// FileEdit shows a call of the edit tool that replaces text in one file, or makes one,
// in plain words: the file, what is taken out and what is put in, each a line at a time
// as Command shows a command, a last line break included. Every value is marked (Mark):
// a file can be code, where a curly quote or a dash drawn as itself misleads. It says
// false, and shows nothing, for a call of any other shape or with a value of another
// type, which Command then shows as it is.
func FileEdit(w io.Writer, call string) (bool, error) {
	args, err := callArgs(call)
	if err != nil {
		return false, err
	}
	text, all := map[string]string{}, false
	for _, a := range args {
		switch a.key {
		case "path", "old_str", "new_str":
			s, ok := a.str()
			if !ok {
				return false, nil
			}
			text[a.key] = s
		case "replace_all":
			if a.raw != "true" && a.raw != "false" {
				return false, nil
			}
			all = a.raw == "true"
		default:
			return false, nil
		}
	}
	if len(text) != 3 {
		return false, nil
	}
	lines := func(label, s string) {
		if s == "" {
			fmt.Fprintf(w, "%s nothing\n", label)
			return
		}
		fmt.Fprintln(w, label)
		for _, line := range strings.Split(s, "\n") {
			fmt.Fprintf(w, "| %s\n", Mark(line))
		}
	}
	if text["old_str"] == "" {
		// With nothing to replace, the tool makes the file, and refuses one that is there.
		fmt.Fprintf(w, "makes the new file: %s\n", Mark(text["path"]))
		lines("puts in:", text["new_str"])
		return true, nil
	}
	fmt.Fprintf(w, "the file: %s\n", Mark(text["path"]))
	if all {
		lines("takes out, everywhere it is in the file:", text["old_str"])
	} else {
		lines("takes out:", text["old_str"])
	}
	lines("puts in:", text["new_str"])
	return true, nil
}

// DocumentDialog shows a document edit in the daemon's dialog. A change that is all
// cells' values (DocumentPreview.Cells) is shown as a table: a line for each row of a
// sheet, each cell by its column and its value, marked (Mark), and cells side by side
// filled in with one value as a run of columns (cellRows), so a whole table fits
// where the patch, a block for every cell, wouldn't. Every value is there, whole, and
// so is every cell: nothing is cut to fit, and a change that wouldn't fit isn't asked.
// Any other change is the patch, as Document shows it. whole says all of it was shown.
func DocumentDialog(w io.Writer, d event.DocumentPreview) (whole bool) {
	rows, ok := cellRows(d.Cells)
	if !ok || d.Omitted > 0 || d.Cut || len(d.Cells) != d.Changes {
		return Document(w, "", d)
	}
	added, changed, cleared := 0, 0, 0
	for _, c := range d.Cells {
		switch {
		case c.Before == nil:
			added++
		case c.After == nil:
			cleared++
		default:
			changed++
		}
	}
	var counts []string
	for _, n := range []struct {
		n    int
		what string
	}{{added, "filled in"}, {changed, "changed"}, {cleared, "emptied"}} {
		if n.n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s %s", n.n, plural(n.n, "cell", "cells"), n.what))
		}
	}
	what := "edits " + Mark(d.Path)
	switch {
	case d.New && d.Source != "":
		what = "makes " + Mark(d.Path) + " from " + Mark(d.Source)
	case d.Source != "":
		what += " from " + Mark(d.Source)
	}
	fmt.Fprintf(w, "document: %s, %s\n", what, strings.Join(counts, ", "))
	sheet := ""
	for _, r := range rows {
		if r.sheet != sheet || sheet == "" {
			sheet = r.sheet
			fmt.Fprintf(w, "in the sheet %s:\n", Mark(sheet))
		}
		said := make([]string, len(r.cells))
		for i, c := range r.cells {
			said[i] = c.String()
		}
		fmt.Fprintf(w, "row %s: %s\n", r.row, strings.Join(said, ", "))
	}
	return true
}

type cellRow struct {
	sheet, row string
	cells      []cellRun
	// first and past are where the row's cells are in the change's.
	first, past int
}

// cellRun is a cell as a row of the table says it, or a run of cells beside each other
// that are all filled in with the same value, which is then said once.
type cellRun struct {
	from, to string
	words    string
	// filled is the value the run's cells are filled in with; nil for a cell that
	// had one before, or is emptied, which is always said by itself.
	filled *event.CellValue
}

func (c cellRun) String() string {
	if c.from == c.to {
		return c.from + " " + c.words
	}
	return c.from + " to " + c.to + " each " + c.words
}

// cellRows groups cells, in the order given, by sheet and row, each cell said as
// its column and its value; false for a cell whose name isn't a plain column and row.
// A week of the same opening hours is one run, "C to F each «10:00»": every cell is
// still named, and its value is there whole.
func cellRows(cells []event.DocumentCell) ([]cellRow, bool) {
	if len(cells) == 0 {
		return nil, false
	}
	var rows []cellRow
	for i, c := range cells {
		col, row, ok := splitCell(c.Cell)
		if !ok {
			return nil, false
		}
		said := cellRun{from: col, to: col}
		switch {
		case c.Before == nil:
			said.words, said.filled = cellWords(c.After, true), c.After
		case c.After == nil:
			said.words = cellWords(c.Before, true) + " → empty"
		default:
			// A dash, quote or ellipsis swapped for its ASCII look-alike, or back, would
			// look unchanged with them drawn as themselves, so both sides are then shown
			// as Mark shows them.
			prose := !proseSwap(c.Before.Value, c.After.Value)
			said.words = cellWords(c.Before, prose) + " → " + cellWords(c.After, prose)
		}
		if n := len(rows); n == 0 || rows[n-1].sheet != c.Sheet || rows[n-1].row != row {
			rows = append(rows, cellRow{sheet: c.Sheet, row: row, first: i})
		}
		r := &rows[len(rows)-1]
		r.past = i + 1
		if n := len(r.cells); n > 0 {
			last := &r.cells[n-1]
			if last.filled != nil && said.filled != nil && *last.filled == *said.filled && colNumber(col) == colNumber(last.to)+1 {
				last.to = col
				continue
			}
		}
		r.cells = append(r.cells, said)
	}
	return rows, true
}

// colNumber is a column's number, A being 1.
func colNumber(col string) int {
	n := 0
	for _, c := range col {
		n = n*26 + int(c-'A') + 1
	}
	return n
}

// splitCell is a cell's name, such as AB12, as its column and its row.
func splitCell(name string) (col, row string, ok bool) {
	i := 0
	for i < len(name) && name[i] >= 'A' && name[i] <= 'Z' {
		i++
	}
	if i == 0 || i > 3 || i == len(name) || len(name)-i > 7 || name[i] == '0' {
		return "", "", false
	}
	for _, c := range name[i:] {
		if c < '0' || c > '9' {
			return "", "", false
		}
	}
	return name[:i], name[i:], true
}

// cellWords is a cell's value, marked, with its kind in omni's words when it isn't
// text, so a text that reads as a number or a formula is never taken for one. A text
// is prose (MarkProse) when prose says so, unless it starts as a spreadsheet reads a
// formula (= + - @): such a text can turn into one when the file is opened elsewhere.
func cellWords(v *event.CellValue, prose bool) string {
	if v == nil {
		return "empty"
	}
	switch v.Kind {
	case event.CellText:
		if prose && (v.Value == "" || !strings.ContainsRune("=+-@", rune(v.Value[0]))) {
			return MarkProse(v.Value)
		}
		return Mark(v.Value)
	case event.CellNumber, event.CellFormula:
		return "the " + v.Kind + " " + Mark(v.Value)
	case event.CellBool:
		return "the true-or-false " + Mark(v.Value)
	}
	return Mark(v.Value) + " (" + Mark(v.Kind) + ")"
}
