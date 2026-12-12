// Package personprompt asks the person at this computer a yes-or-no question in a
// prompt of the system's own, outside every omni client.
//
// The daemon uses it when a client asks to say yes to something only a person may
// answer. Any process can ask the daemon to ask, but only the person's answer to the
// daemon's own prompt counts, and that answer comes back to the daemon alone, over a
// pipe no other process has. So a process can't approve by being, or looking like,
// some client: the person has to agree to the exact thing the daemon shows.
package personprompt

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Timeout is how long a prompt waits for an answer. No answer is a no.
const Timeout = 2 * time.Minute

// ErrUnavailable is a system with no prompt omni can show.
var ErrUnavailable = errors.New("omni can't ask you in a prompt of its own on this system: answer in a terminal of your own with omni approve")

// ErrTooLong is a question too long to show whole. Nothing is ever left out of what a
// person says yes to, so it isn't asked here at all.
var ErrTooLong = errors.New("this is too long to show whole in a dialog: answer it with omni approve in a terminal of your own, outside any session")

// ErrHidden is a question with a character in it that draws as nothing, or that
// changes how what is near it draws. A prompt never drops one, as that would show
// something other than what is asked; whoever writes the question shows each one
// visibly (as the daemon does, \u{...}), and one left in isn't asked about.
var ErrHidden = errors.New("this has a character in it that wouldn't show in a dialog: answer it with omni approve in a terminal of your own, outside any session")

// ErrTooFast is an Allow chosen within MinRead of the dialog appearing. It was most
// likely a click meant for something else, landing where the dialog came up, so it
// counts as no.
var ErrTooFast = errors.New("Allow was chosen too soon after the dialog appeared, so it counted as no: look at the request, then ask again")

// MinRead is how long the dialog has to be up before an Allow counts.
const MinRead = time.Second

// How much a prompt shows: a question that would take more than MaxRows rows, at
// about Columns characters a row, isn't asked (ErrTooLong). A wide character, as in
// Chinese or an emoji, takes two columns.
const (
	MaxRows = 30
	Columns = 50
)

// Hidden says whether r draws as nothing, or changes how what is near it draws:
// controls (all but a line break), formatting characters such as zero widths, joiners
// and bidi controls, combining marks and variation selectors, line and paragraph
// separators, spaces other than the plain one, private-use and unpaired surrogate
// code points, tags, and the letters and symbols that draw as blank.
func Hidden(r rune) bool {
	switch {
	case r == '\n', r == ' ':
		return false
	case r < 0x20, r >= 0x7f && r <= 0x9f, r == utf8.RuneError:
		return true
	case r == 0x115f, r == 0x1160, r == 0x17b4, r == 0x17b5, r == 0x2800, r == 0x3164, r == 0xffa0, r == 0xfffc:
		return true
	}
	return unicode.In(r, unicode.Cf, unicode.Mn, unicode.Me, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp, unicode.Zs)
}

// wide says whether r takes two columns.
func wide(r rune) bool {
	return r >= 0x1100 && r <= 0x115f || r >= 0x2e80 && r <= 0xa4cf || r >= 0xac00 && r <= 0xd7a3 ||
		r >= 0xf900 && r <= 0xfaff || r >= 0xfe30 && r <= 0xfe4f || r >= 0xff00 && r <= 0xff60 ||
		r >= 0xffe0 && r <= 0xffe6 || r >= 0x1f300 && r <= 0x1faff || r >= 0x20000 && r <= 0x3fffd
}

// Rows is about how many rows text takes in a dialog.
func Rows(text string) int {
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		cols := 0
		for _, r := range line {
			cols++
			if wide(r) {
				cols++
			}
		}
		rows += max(1, (cols+Columns-1)/Columns)
	}
	return rows
}

// Check says whether text can be shown as it is, whole: nil, ErrHidden or ErrTooLong.
// Nothing in a question is ever changed or left out to make it fit.
func Check(text string) error {
	if !utf8.ValidString(text) || strings.ContainsFunc(text, Hidden) {
		return ErrHidden
	}
	if Rows(text) > MaxRows {
		return ErrTooLong
	}
	return nil
}
