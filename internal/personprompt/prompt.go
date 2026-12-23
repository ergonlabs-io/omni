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
var ErrTooLong = errors.New("this step is too long for omni to show you whole in its dialog, so it can't be allowed here: reject it and ask the agent to split it into smaller steps")

// ErrHidden is a question with a character in it that draws as nothing, or that
// changes how what is near it draws. A prompt never drops one, as that would show
// something other than what is asked; whoever writes the question shows each one
// visibly (as the daemon does, \u{...}), and one left in isn't asked about.
var ErrHidden = errors.New("this has a character in it that wouldn't show in omni's dialog, so it can't be allowed here: reject it and ask the agent to do it another way")

// ErrTooFast is an Allow chosen within MinRead of omni asking for the dialog. It was most
// likely a click meant for something else, landing where the dialog came up, so it
// counts as no.
var ErrTooFast = errors.New("Allow was chosen within two seconds of omni asking for the dialog, so it counted as no: read the request, then ask again")

// ErrUnanswered is a prompt that gave up waiting: the person may not have seen it. It
// allows nothing, as a no does, and says so apart from one.
var ErrUnanswered = errors.New("omni's confirmation wasn't answered, so nothing was allowed")

// MinRead is how long after omni asks the system for the dialog an Allow has to come
// to count. It is timed from the request to show it, not from when it is drawn, which
// omni can't see; drawing takes a fraction of it.
const MinRead = 2 * time.Second

// How much a prompt shows: a question that would take more than MaxRows rows of
// Columns columns, by Rows' count, isn't asked (ErrTooLong). That count is a cheap
// check; on a Mac the dialog's script then lays the text out with the system's own
// text layout and refuses what wouldn't fit the screen. A row of Columns is about as
// many lowercase letters as a line of the Mac's dialog holds (its text is 520 points
// wide), and MaxRows such lines fit the screen of a 13-inch laptop at its default size
// (SmallScreen), so what Rows lets by is, but for wide letters and emoji, what the dialog
// shows. A question over MaxRows isn't refused outright: the daemon asks it again in its
// shorter words, which a web job's table of three rows of eleven cells needs.
const (
	MaxRows = 36
	Columns = 85
	// SmallScreen is the height, in points, of the room a dialog may count on: what is left
	// of a 13-inch MacBook Air's 1440 by 900 screen under the menu bar and a Dock of the
	// usual size. The dialog's own measure still looks at the screen it is really on.
	SmallScreen = 800
)

// Hidden says whether r draws as nothing, or changes how what is near it draws:
// controls (all but a line break), formatting characters such as zero widths, joiners
// and bidi controls, combining marks and variation selectors, line and paragraph
// separators, spaces other than the plain one, private-use and unpaired surrogate
// code points, tags, the letters and symbols that draw as blank, the other characters
// Unicode says to ignore when drawing, and code points with no character (unassigned
// ones and noncharacters), which a system may draw as nothing.
func Hidden(r rune) bool {
	switch {
	case r == '\n', r == ' ':
		return false
	case r < 0x20, r >= 0x7f && r <= 0x9f, r == utf8.RuneError:
		return true
	case r == 0x115f, r == 0x1160, r == 0x17b4, r == 0x17b5, r == 0x2800, r == 0x3164, r == 0xffa0, r == 0xfffc:
		return true
	}
	return unicode.In(r, unicode.Cf, unicode.Mn, unicode.Me, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp, unicode.Zs,
		unicode.Other_Default_Ignorable_Code_Point, unicode.Noncharacter_Code_Point) ||
		// Unassigned: in no category. Not unicode.C, whose table holds them too.
		!unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs)
}

// width is how much of a row r takes, in half columns, counted high: the dialog's
// font is proportional, so a wide letter (W, M, @) takes more than an i, a digit or
// a sign such as + more than a lowercase letter, and anything past ASCII, an emoji or a
// Chinese character among them, is counted as wide as the widest.
func width(r rune) int {
	switch {
	case strings.ContainsRune("WMmw@%&#QOGDHNU", r):
		return 4
	case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("$+<=>^~", r):
		return 3
	case r > 0x7e:
		return 4
	}
	return 2
}

// breaks are where a line may wrap besides a space: after each of them.
const breaks = " -/?|}!"

// Rows is how many rows text takes in a dialog, by laying it out as the dialog does:
// a line wraps after the last space, or one of breaks, that fits, and a piece longer
// than a row is broken. Each row is Columns columns, by width's count.
func Rows(text string) int {
	const room = 2 * Columns
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		rows++
		used := 0
		for _, piece := range pieces(line) {
			w := 0
			for _, r := range piece {
				w += width(r)
			}
			if used > 0 && used+w > room {
				rows++
				used = 0
			}
			for w > room {
				rows++
				w -= room
			}
			used += w
		}
	}
	return rows
}

// pieces splits a line after each of breaks, the way it may wrap.
func pieces(line string) []string {
	var out []string
	for line != "" {
		i := strings.IndexAny(line, breaks)
		if i < 0 {
			return append(out, line)
		}
		out = append(out, line[:i+1])
		line = line[i+1:]
	}
	return out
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
