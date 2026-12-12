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
	"unicode/utf8"
)

// Timeout is how long a prompt waits for an answer. No answer is a no.
const Timeout = 2 * time.Minute

// ErrUnavailable is a system with no prompt omni can show.
var ErrUnavailable = errors.New("omni can't ask you in a prompt of its own on this system: answer in a terminal of your own with omni approve")

// ErrTooLong is a question too long to show whole. Nothing is ever left out of what a
// person says yes to, so it isn't asked here at all.
var ErrTooLong = errors.New("this is too long to show whole in a dialog: answer it with omni approve in a terminal of your own, outside any session")

// The most a prompt shows. Past either, the question isn't asked (ErrTooLong).
const (
	maxText  = 3000
	maxLines = 40
)

// Clean takes out of text anything that draws as nothing or moves what comes after it:
// control characters, zero widths, joiners, bidi controls, variation selectors, tags,
// and the characters that are blank yet aren't spaces.
func Clean(text string) string {
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case r < 0x20, r >= 0x7f && r <= 0x9f: // C0, DEL and C1, including ESC
			return -1
		case r >= 0x200b && r <= 0x200f, r >= 0x2028 && r <= 0x202e, r >= 0x2060 && r <= 0x206f, r == 0xfeff:
			return -1 // zero widths, joiners, line breaks, bidi controls
		case r == 0x00ad, r == 0x034f, r == 0x061c, r == 0x115f, r == 0x1160, r == 0x17b4, r == 0x17b5,
			r == 0x180e, r == 0x2800, r == 0x3164, r == 0xffa0:
			return -1 // soft hyphen, combining grapheme joiner, Arabic letter mark, fillers, braille blank
		case r >= 0xfe00 && r <= 0xfe0f, r >= 0xe0000 && r <= 0xe0fff:
			return -1 // variation selectors, tags
		}
		return r
	}, text))
}

// Check says whether text, cleaned, can be shown whole: nil, or ErrTooLong.
func Check(text string) error {
	text = Clean(text)
	if utf8.RuneCountInString(text) > maxText || strings.Count(text, "\n")+1 > maxLines {
		return ErrTooLong
	}
	return nil
}
