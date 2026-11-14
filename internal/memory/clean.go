package memory

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/event"
)

// escapes are the terminal sequences whose ESC event.Clean would take out and leave the
// rest of in the text. A note has no use for either, and CSI has a one-byte form.
var escapes = regexp.MustCompile("(\x1b\\[|\u009b)[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)?|\x1b[@-_]")

// Clean takes out of text a session wants kept what a person reading the same note
// wouldn't see: terminal sequences, control characters, and the invisible format
// characters that hide text from one reader and not another, such as Unicode tags. It
// also scrubs the query strings and fragments of web addresses, which is where what
// shouldn't be stored tends to be. Line breaks and tabs stay in a body, and a one-line
// field is joined onto one line.
func Clean(text string, oneLine bool) string {
	text = event.ScrubURLs(event.Clean(escapes.ReplaceAllString(text, "")))
	text = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return -1
		}
		return r
	}, text)
	if oneLine {
		text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	}
	return text
}
