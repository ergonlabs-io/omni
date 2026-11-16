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
