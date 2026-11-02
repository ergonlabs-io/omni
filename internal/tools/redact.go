package tools

import (
	"bytes"
	"cmp"
	"os"
	"regexp"
	"slices"
	"strings"
)

const (
	redacted = "[redacted]"
	// minSecretValue is the shortest environment value worth looking for: anything
	// shorter turns up in ordinary output by chance.
	minSecretValue = 8
	// maxKeyLines is how far a private key can run, so that one with no end doesn't
	// take the rest of the output with it.
	maxKeyLines = 200
	// lineCutWindow is how far back lineCut looks.
	lineCutWindow = 4 << 10
)

var (
	// secretShape matches what a credential looks like, whoever issued it.
	secretShape = regexp.MustCompile(strings.Join([]string{
		`\bsk-[A-Za-z0-9_.*-]{8,}`,                                     // Anthropic, OpenAI and others
		`\bgh[pousr]_[A-Za-z0-9]{20,}`,                                 // GitHub
		`\bgithub_pat_[A-Za-z0-9_]{20,}`,                               //
		`\bglpat-[A-Za-z0-9_-]{16,}`,                                   // GitLab
		`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`,                                // AWS access key IDs
		`\bxox[abeoprs]-[A-Za-z0-9-]{10,}`,                             // Slack
		`\bAIza[0-9A-Za-z_-]{30,}`,                                     // Google
		`\bnpm_[A-Za-z0-9]{30,}`,                                       // npm
		`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`, // JWTs
	}, "|"))
	// secretScheme is a credential after the word that introduces it.
	secretScheme = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/-]{16,}=*`)
	// secretAssigned is a value given to something named like a secret.
	secretAssigned = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:password|passwd|secret|api[_-]?key|access[_-]?key|token)[a-z0-9_.-]*["']?\s*[:=]\s*["']?)[^\s"',;&]{8,}`)
	// secretInURL is the password of user:password@host.
	secretInURL = regexp.MustCompile(`(://[^/\s:@]+:)[^/\s@]+@`)
	// secretName is an environment variable whose value is worth looking for.
	secretName = regexp.MustCompile(`(?i)key|token|secret|password|passwd|credential|auth`)

	beginPrivateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	endPrivateKey   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)

	// shapeHints and wordHints are the fixed strings that the patterns above can't
	// match without: the case matters in the first, and not in the second, which is
	// written in lower case. They have to change with the patterns.
	shapeHints = []string{"sk-", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "AKIA", "ASIA", "xox", "AIza", "npm_", "eyJ"}
	wordHints  = []string{"bearer", "basic", "password", "passwd", "secret", "token", "apikey", "api_key", "api-key", "accesskey", "access_key", "access-key"}
)

// redactor takes secrets out of a process's output, a line at a time. It catches
// what a command printed by accident: the values it knows of and the shapes of the
// usual credentials. It knows nothing else: a credential of a shape not listed here
// that isn't in this daemon's environment, or one broken over two lines, gets through.
// A command that means to get something past it can, by encoding it or by writing it
// to a file that read returns as it is, so nothing may treat clean output as proof of
// anything. Keeping a secret from a command is the sandbox's work.
type redactor struct {
	values []string // longest first, so that no value is left half replaced
	inKey  int      // lines left of a private key, which spans several
}

func newRedactor(environ []string) *redactor {
	r := &redactor{}
	for _, kv := range environ {
		name, value, ok := strings.Cut(kv, "=")
		if ok && len(value) >= minSecretValue && secretName.MatchString(name) {
			r.values = append(r.values, value)
		}
	}
	slices.SortFunc(r.values, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	r.values = slices.Compact(r.values)
	return r
}

// line returns a line with its secrets taken out. It holds state, so every line of a
// stream goes through in order.
func (r *redactor) line(s string) string {
	switch {
	case r.inKey > 0:
		r.inKey--
		if endPrivateKey.MatchString(s) {
			r.inKey = 0
		}
		return ""
	case beginPrivateKey.MatchString(s):
		if !endPrivateKey.MatchString(s) {
			r.inKey = maxKeyLines
		}
		return redacted + " a private key\n"
	}
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, redacted)
	}
	if !mayHoldSecret(s) {
		return s
	}
	return r.patterns(s)
}

// patterns takes out everything that looks like a secret.
func (r *redactor) patterns(s string) string {
	s = secretShape.ReplaceAllString(s, redacted)
	s = secretScheme.ReplaceAllString(s, "$1 "+redacted)
	s = secretAssigned.ReplaceAllString(s, "${1}"+redacted)
	return secretInURL.ReplaceAllString(s, "${1}"+redacted+"@")
}

// mayHoldSecret says whether a line is worth the patterns, which cost far more than
// this does: a command's output is held back by whatever reads it. Saying yes wrongly
// costs time, and saying no wrongly lets a secret out.
func mayHoldSecret(s string) bool {
	// A long s matches s when case is ignored, and ToLower leaves it as it is.
	if strings.Contains(s, "\u017f") {
		return true
	}
	for _, hint := range shapeHints {
		if strings.Contains(s, hint) {
			return true
		}
	}
	if strings.Contains(s, "@") && strings.Contains(s, "://") {
		return true
	}
	lower := strings.ToLower(s)
	return slices.ContainsFunc(wordHints, func(hint string) bool { return strings.Contains(lower, hint) })
}

// lineCut says where to cut a line too long to wait for the end of. Anywhere could be
// in the middle of a secret, so it looks for where a value would end, and only cuts
// blind if a run of lineCutWindow bytes has no such place.
func lineCut(held []byte) int {
	start := max(len(held)-lineCutWindow, 0)
	if i := bytes.LastIndexAny(held[start:], " \t\r,;&"); i >= 0 {
		return start + i + 1
	}
	return len(held)
}

// environSecrets is what a redactor looks for in this daemon's own environment.
func environSecrets() []string { return os.Environ() }
