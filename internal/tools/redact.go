package tools

import (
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
)

// redactor takes secrets out of a process's output, a line at a time. It catches
// what a command printed by accident: the values it knows of and the shapes of the
// usual credentials. A command that means to get something past it can, by encoding
// it, so nothing may treat clean output as proof of anything.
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
	s = secretShape.ReplaceAllString(s, redacted)
	s = secretScheme.ReplaceAllString(s, "$1 "+redacted)
	s = secretAssigned.ReplaceAllString(s, "${1}"+redacted)
	return secretInURL.ReplaceAllString(s, "${1}"+redacted+"@")
}

// environSecrets is what a redactor looks for in this daemon's own environment.
func environSecrets() []string { return os.Environ() }
