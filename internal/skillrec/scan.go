package skillrec

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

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

// plainValue reports a typed value the trace may keep, as a capture and an HMAC: one
// that is known not to be a password, a code or a key. The browser's detection of
// secret fields is best-effort, and sensitiveValue finds only shaped values, so a
// value is kept only when every word of it is plainly something else (plainToken): a
// word of prose, a date, or an amount with its currency or unit. A bare number is
// withheld, as it may be a security code or a PIN, and so is anything with a token
// that mixes letters with digits or symbols, as a person's password does (hunter2,
// Tr0ub4dor&3). When unsure it withholds: a harmless literal lost costs a person one
// more thing to fill in. A password of plain words, such as one dictionary word or a
// passphrase, isn't told apart from text.
func plainValue(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" || sensitiveValue(t) {
		return false
	}
	if amount.MatchString(t) {
		return true
	}
	for _, tok := range strings.Fields(t) {
		if !plainToken(tok) {
			return false
		}
	}
	return true
}

var (
	// amount is a sum with its currency symbol in front, or a number with a unit or
	// currency after a space, or a percentage: never a bare number.
	amount = regexp.MustCompile(`^(?:[$€£¥₹] ?` + number + `|` + number + `(?: (?:USD|EUR|GBP|JPY|INR|CAD|AUD|CHF|kg|g|lb|lbs|km|mi|m|cm|mm|ml|l)|%))$`)
	// plainSegment is a run of letters, as one part of a word.
	plainSegment = regexp.MustCompile(`^\p{L}+$`)
	latinOnly    = regexp.MustCompile(`^[A-Za-z]+$`)
	hexOnly      = regexp.MustCompile(`^[A-Fa-f]+$`)
	vowel        = regexp.MustCompile(`[AEIOUYaeiouy]`)
)

// number is digits, perhaps grouped by thousands, with at most two decimals.
const number = `(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d{1,2})?`

// plainToken reports one whitespace-separated token of a typed value that is plainly
// not a secret: a date, an amount, or a word as prose writes it. A word may end in
// punctuation and may join up to three parts with a hyphen, an apostrophe or a dot
// (O'Brien, Saint-Denis, St.), each part a run of letters cased as words are (all
// lower, all upper up to six letters, or capitalised), no longer than 20 letters, and
// not a run of hex digits or, in Latin letters, one of five or more with no vowel.
func plainToken(tok string) bool {
	if isoDate.MatchString(tok) || usDate.MatchString(tok) || amount.MatchString(tok) {
		return true
	}
	tok = strings.TrimRight(tok, ",.!?;:")
	if tok == "" {
		return false
	}
	parts := strings.FieldsFunc(tok, func(r rune) bool { return r == '-' || r == '\'' || r == '’' || r == '.' })
	if len(parts) == 0 || len(parts) > 3 || strings.ContainsAny(tok[:1]+tok[len(tok)-1:], "-'.") {
		return false
	}
	// A joiner on its own between parts, never two together.
	if strings.Contains(tok, "--") || strings.Contains(tok, "..") || strings.Contains(tok, "''") {
		return false
	}
	for _, part := range parts {
		if !plainSegment.MatchString(part) || utf8.RuneCountInString(part) > 20 || !wordCased(part) {
			return false
		}
		if len(part) >= 8 && hexOnly.MatchString(part) {
			return false
		}
		if len(part) >= 5 && latinOnly.MatchString(part) && !vowel.MatchString(part) {
			return false
		}
	}
	return true
}

// wordCased says a run of letters is cased as a word is: all lower case, all upper
// case up to six letters (an acronym, a ticker), or a capital and then lower case.
func wordCased(s string) bool {
	switch {
	case strings.ToLower(s) == s:
		return true
	case strings.ToUpper(s) == s:
		return utf8.RuneCountInString(s) <= 6
	}
	r, n := utf8.DecodeRuneInString(s)
	return unicode.IsUpper(r) && strings.ToLower(s[n:]) == s[n:]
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
