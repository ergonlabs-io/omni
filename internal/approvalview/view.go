// Package approvalview shows a person what an approval would do, the same way
// wherever they are asked: in a terminal by omni approve, and in the dialog the
// daemon shows for the omni app.
package approvalview

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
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
func Addresses(w io.Writer, indent string, c event.Consequence, read ReadCapture, all bool) {
	expects := slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return v.Label == event.ValueAddress })
	if c.Detail == nil || read == nil {
		if expects {
			fmt.Fprintf(w, "%swhole address: isn't available to this client, so what its query sends isn't shown\n", indent)
		}
		return
	}
	unread := func(why string) {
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
	}
	if shown == 0 {
		unread("what is kept holds no address")
	}
}

// Withheld says, for a step whose typed text omni keeps from view, that it isn't
// shown, so a person never takes the placeholder for the text.
func Withheld(w io.Writer, indent string, c event.Consequence) {
	if slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return event.IsWithheld(v.Value) }) {
		fmt.Fprintf(w, "%swhat it types isn't shown: omni keeps typed text out of view\n", indent)
	}
}

// Document shows what a document edit would change. The patch is the document's own
// words, so every line of it is fenced off behind "| ", where none can pass for a line
// of omni's.
func Document(w io.Writer, indent string, d event.DocumentPreview) {
	what := "edits " + strconv.Quote(event.Clean(d.Path))
	switch {
	case d.New && d.Source != "":
		what = "makes " + strconv.Quote(event.Clean(d.Path)) + " from " + strconv.Quote(event.Clean(d.Source))
	case d.Source != "":
		what += " from " + strconv.Quote(event.Clean(d.Source))
	}
	fmt.Fprintf(w, "%sdocument: %s, %d %s\n", indent, what, d.Changes, map[bool]string{true: "change", false: "changes"}[d.Changes == 1])
	for _, line := range strings.Split(strings.TrimRight(d.Patch, "\n"), "\n") {
		fmt.Fprintf(w, "%s  | %s\n", indent, event.Clean(line))
	}
	switch {
	case d.Omitted > 0:
		fmt.Fprintf(w, "%sthe change shown is cut short: %d of %d changes are left out\n", indent, d.Omitted, d.Changes)
	case d.Cut:
		fmt.Fprintf(w, "%sthe change shown is cut short\n", indent)
	}
}
