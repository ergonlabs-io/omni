package skillrec

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// What a trace may hold is page-authored labels and the person's own words, never a
// credential or personal data. Every text goes through the Secrets redactor (the
// shapes of credentials) and record's text redaction, and a PII scan: e-mail
// addresses, phone and account numbers, card numbers, IBANs and US social security
// numbers. A text that trips any of them is kept as Withheld.

var (
	piiEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	piiIBAN  = regexp.MustCompile(`\b[A-Z]{2}\d{2}[A-Z0-9]{11,30}\b`)
	piiSSN   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	// A run of digits that may be split by spaces, dots, dashes or brackets: a phone,
	// account or card number when it has enough digits in it.
	piiDigits = regexp.MustCompile(`\+?\d[\d\s().-]*\d`)
	// valueLike is an amount or a number standing alone, which is data on a page, not a
	// label of it.
	valueLike = regexp.MustCompile(`^[\s$€£¥₹+\-−(]*\d[\d.,'\s]*[)%]?\s*[A-Za-z]{0,3}$`)
)

// pii reports whether s holds what looks like personal data.
func pii(s string) bool {
	if piiEmail.MatchString(s) || piiIBAN.MatchString(s) || piiSSN.MatchString(s) {
		return true
	}
	for _, m := range piiDigits.FindAllString(s, -1) {
		n := 0
		run, longest := 0, 0
		for _, r := range m {
			if unicode.IsDigit(r) {
				n++
				run++
				longest = max(longest, run)
			} else {
				run = 0
			}
		}
		// Nine digits or more in one number, or eight together: a date has eight in
		// three groups, and stays.
		if n >= 9 || longest >= 8 {
			return true
		}
	}
	return false
}

// secretShaped reports whether a redactor would change s.
func secretShaped(s string) bool {
	return tools.RedactText(s) != s || record.RedactText(s) != s
}

// clean is a text as a trace may keep it: trimmed and bounded, or Withheld.
func clean(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 400 {
		s = s[:400]
	}
	if s == "" {
		return ""
	}
	if secretShaped(s) || pii(s) {
		return Withheld
	}
	return s
}

// isValue reports whether a name is a value on the page, such as a balance, which the
// trace keeps only as a capture.
func isValue(s string) bool {
	return valueLike.MatchString(strings.TrimSpace(s))
}

// longDigits reports a run of four digits or more: the digit scan a keyframe's
// allowed region gets.
func longDigits(s string) bool {
	run := 0
	for _, r := range s {
		if unicode.IsDigit(r) {
			run++
			if run >= 4 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// digitRun is a number as a page writes one: digits, perhaps grouped.
var digitRun = regexp.MustCompile(`\d+(?:[.,'\x{2009}\x{00a0} ]\d+)*`)

// maskDigits shows each number in a text as {n}.
func maskDigits(s string) string {
	if s == Withheld {
		return s
	}
	return digitRun.ReplaceAllString(s, "{n}")
}

var shortCode = regexp.MustCompile(`^\d{4,8}$`)

// sensitiveValue reports a typed value the trace keeps nothing of, not even an HMAC:
// credential-shaped, personal data, a card number, or a short code such as a PIN or a
// one-time code.
func sensitiveValue(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" {
		return false
	}
	return secretShaped(t) || pii(t) || luhn(t) || shortCode.MatchString(strings.Join(strings.Fields(t), ""))
}

// plainWord is one word as prose writes it: letters, perhaps joined by a hyphen, an
// apostrophe or a dot (O'Brien, Saint-Denis, St.).
var plainWord = regexp.MustCompile(`^\p{L}[\p{L}\p{M}]*(?:['’.\-]\p{L}[\p{L}\p{M}]*)*\.?$`)

// plainValue reports a typed value the trace may keep, as a capture and an HMAC: one
// that is known not to be a password. The browser's detection of secret fields is
// best-effort, and sensitiveValue finds only shaped values, so a value is kept only
// when it is plainly something else: a date, a number or an amount, one plain word, or
// text of two words or more. A single token that mixes letters with digits or symbols,
// as a person's password does (hunter2, Tr0ub4dor&3), is withheld. A password of
// plain words, such as one word or a passphrase, isn't told apart from text.
func plainValue(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" || sensitiveValue(t) {
		return false
	}
	if len(strings.Fields(t)) >= 2 {
		return true
	}
	return isoDate.MatchString(t) || usDate.MatchString(t) || valueLike.MatchString(t) || plainWord.MatchString(t)
}

// luhn reports a card number: 12 to 19 digits, spaces and dashes aside, that pass the
// Luhn check.
func luhn(s string) bool {
	var d []int
	for _, r := range s {
		switch {
		case unicode.IsDigit(r):
			d = append(d, int(r-'0'))
		case r == ' ' || r == '-':
		default:
			return false
		}
	}
	if len(d) < 12 || len(d) > 19 {
		return false
	}
	sum := 0
	for i := range d {
		v := d[len(d)-1-i]
		if i%2 == 1 {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
	}
	return sum%10 == 0
}
