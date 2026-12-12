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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Timeout is how long a prompt waits for an answer. No answer is a no.
const Timeout = 2 * time.Minute

// ErrUnavailable is a system with no prompt omni can show.
var ErrUnavailable = errors.New("omni can't ask you in a prompt of its own on this system: answer in a terminal of your own with omni approve")

// maxText is the most of a question a prompt shows, in characters.
const maxText = 2400

// Fit makes text right for a prompt: cleaned of anything that draws as nothing or
// moves what comes after it, and, if it is too long, its start and its end with a
// line between saying how much was left out, so the end of a long command is never
// out of view.
func Fit(text string) string {
	text = strings.ToValidUTF8(text, string(utf8.RuneError))
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case r < 0x20, r >= 0x7f && r <= 0x9f: // C0, DEL and C1, including ESC
			return -1
		case r >= 0x200b && r <= 0x200f, r >= 0x2028 && r <= 0x202e, r >= 0x2060 && r <= 0x2069, r == 0xfeff:
			return -1 // zero widths, line breaks, bidi controls
		}
		return r
	}, text)
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= maxText {
		return string(runes)
	}
	half := maxText / 2
	cut := len(runes) - 2*half
	return string(runes[:half]) + "\n[… " + strconv.Itoa(cut) + " characters not shown: see them in the omni app …]\n" + string(runes[len(runes)-half:])
}
