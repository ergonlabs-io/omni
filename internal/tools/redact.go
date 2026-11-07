package tools

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	// RedactedText stands in for what a redactor took out. The edit tool looks for it,
	// so it is the same everywhere.
	RedactedText = "[redacted]"
	redacted     = RedactedText
	// maxKeyLines is how far a private key can run, so that one with no end doesn't
	// take the rest of the output with it.
	maxKeyLines = 200
	// lineCutWindow is how far back lineCut looks.
	lineCutWindow = 4 << 10
)

var (
	// secretShapes are what credentials look like, whoever issued them, each with the
	// kind of secret it is, which is what a message says it took out.
	secretShapes = []struct{ kind, pattern string }{
		{"api key", `\bsk-[A-Za-z0-9_.*-]{8,}`},                                 // Anthropic, OpenAI and others
		{"github token", `\bgh[pousr]_[A-Za-z0-9]{20,}`},                        // GitHub
		{"github token", `\bgithub_pat_[A-Za-z0-9_]{20,}`},                      //
		{"gitlab token", `\bglpat-[A-Za-z0-9_-]{16,}`},                          // GitLab
		{"aws access key", `\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`},                     // AWS access key IDs
		{"slack token", `\bxox[abeoprs]-[A-Za-z0-9-]{10,}`},                     // Slack
		{"google api key", `\bAIza[0-9A-Za-z_-]{30,}`},                          // Google
		{"npm token", `\bnpm_[A-Za-z0-9]{30,}`},                                 // npm
		{"jwt", `\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`}, // JWTs
	}
	// secretShape matches any of secretShapes, each in a group of its own, in order.
	secretShape = regexp.MustCompile(shapeGroups())
	// secretScheme is a credential after the word that introduces it.
	secretScheme = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/-]{16,}=*`)
	// secretAssigned is a value given to something named like a secret.
	secretAssigned = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:password|passwd|secret|api[_-]?key|access[_-]?key|token)[a-z0-9_.-]*["']?\s*[:=]\s*["']?)([^\s"',;&]{8,})`)
	// codeValue is what follows an assignment in code and not in a config file: a
	// number, a field, a call, a variable closing a call, or a reference to something
	// else. A word with a digit in it isn't one of these, as a password could be that.
	codeValue = regexp.MustCompile(`^(?:` + strings.Join([]string{
		`[0-9_.]+`,
		`[A-Za-z_$]+(?:(?:\.|->|::)[A-Za-z_$]+)+[)\]]*`,
		`[A-Za-z_$][A-Za-z_$.]*(?:->|::)?[A-Za-z_$.]*[(\[<{].*`,
		`[A-Za-z_$]+[)\]]+`,
		`\$[A-Za-z_]+`,
		`\$\{.*`,
		`\{\{.*`,
		`%\(.*`,
	}, "|") + `)$`)
	// secretInURL is the password of user:password@host.
	secretInURL = regexp.MustCompile(`(://[^/\s:@]+:)[^/\s@]+@`)
	// secretName is an environment variable whose value is worth looking for. Auth has
	// to be a word of the name, or GIT_AUTHOR_NAME and XAUTHORITY would be one.
	secretName = regexp.MustCompile(`(?i)key|token|secret|password|passwd|credential|authorization|(?:^|_)o?auth(?:_|$)`)
	// secretWhere is such a name for where something is, like SSH_AUTH_SOCK.
	secretWhere = regexp.MustCompile(`(?i)_(?:sock|path|file|dir)$`)

	beginPrivateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)
	endPrivateKey   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)

	// shapeHints and wordHints are the fixed strings that the patterns above can't
	// match without: the case matters in the first, and not in the second, which is
	// written in lower case. They have to change with the patterns.
	shapeHints = []string{"sk-", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "AKIA", "ASIA", "xox", "AIza", "npm_", "eyJ"}
	wordHints  = []string{"bearer", "basic", "password", "passwd", "secret", "token", "apikey", "api_key", "api-key", "accesskey", "access_key", "access-key"}
)

// shapeGroups is secretShapes as one pattern, a group to each.
func shapeGroups() string {
	groups := make([]string, len(secretShapes))
	for i, shape := range secretShapes {
		groups[i] = "(" + shape.pattern + ")"
	}
	return strings.Join(groups, "|")
}

// redactor takes secrets out of text, a line at a time. It catches what a command
// printed or a file held by accident: the values it knows of and the shapes of the
// usual credentials. It knows nothing else: a credential of a shape not listed here
// that isn't among those values, or one broken over two lines, gets through. A command
// that means to get something past it can, by encoding it, so nothing may treat clean
// output as proof of anything. Keeping a secret from a command is the sandbox's work.
type redactor struct {
	known *Secrets
	// exact leaves out the patterns that code can match, for text a model goes on to
	// edit: there a line changed by mistake costs more than it does in output.
	exact bool
	inKey int // lines left of a private key, which spans several
}

func newRedactor(environ []string) *redactor { return NewSecrets(environ).output() }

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
	s = r.known.replace(s)
	if !mayHoldSecret(s) {
		return s
	}
	return r.patterns(s)
}

// patterns takes out everything that looks like a secret.
func (r *redactor) patterns(s string) string {
	s = secretShape.ReplaceAllString(s, redacted)
	if r.exact {
		return s
	}
	s = secretScheme.ReplaceAllString(s, "$1 "+redacted)
	s = secretAssigned.ReplaceAllStringFunc(s, func(match string) string {
		found := secretAssigned.FindStringSubmatch(match)
		if isCode(found[1], found[2]) {
			return match
		}
		return found[1] + redacted
	})
	return secretInURL.ReplaceAllString(s, "${1}"+redacted+"@")
}

// isCode says whether a value given to something named like a secret is code and not
// a secret. Anything in quotes is a literal, whatever it looks like. A value that only
// repeats its name, as in api_key=api_key, is a variable.
func isCode(name, value string) bool {
	if strings.HasSuffix(name, `"`) || strings.HasSuffix(name, "'") {
		return false
	}
	return codeValue.MatchString(value) || strings.EqualFold(strings.TrimRight(name, " \t:="), value)
}

// fileLine is line for a line of a file, which comes without its ending and leaves the
// same way. A private key's lines each stay a line, so that numbers still mean something.
func (r *redactor) fileLine(s string) string {
	out := r.line(s)
	if out == "" && s != "" {
		return redacted
	}
	return strings.TrimSuffix(out, "\n")
}

// secretFile says whether a file's name says what it holds is secret. Its text gets
// every pattern, as a line changed by mistake costs little there.
func secretFile(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	switch name {
	case ".envrc", ".netrc", ".npmrc", ".pypirc", ".pgpass", ".git-credentials",
		"credentials", "credentials.json", "secrets.json", "secrets.yaml", "secrets.yml", "secrets.toml":
		return true
	}
	return name == ".env" || strings.HasPrefix(name, ".env.") ||
		slices.Contains([]string{".env", ".pem", ".key", ".tfvars"}, filepath.Ext(name))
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

// RedactText takes secrets out of text that is shown outside a session, such as an
// excerpt in a report, the way a command's output is redacted: the shapes of the
// usual credentials, and values assigned to names like secrets. It knows no
// environment, so it can't find a value that has no such shape.
func RedactText(s string) string {
	r := newRedactor(nil)
	var b strings.Builder
	for _, line := range strings.SplitAfter(s, "\n") {
		b.WriteString(r.line(line))
	}
	return b.String()
}
