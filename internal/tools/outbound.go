package tools

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/record"
)

// SecretFound is one kind of secret taken out of a message, and how many times.
// It never holds the secret.
type SecretFound struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Outbound kinds that come from rules other than secretShapes.
const (
	KindPrivateKey   = "private key"
	KindKnownSecret  = "known secret"
	KindAuthHeader   = "auth header"
	KindBearer       = "bearer token"
	KindBasic        = "basic credentials"
	KindAssigned     = "secret value"
	KindURLPassword  = "password in url"
	KindURLParameter = "credential in url"
)

// outboundMarker stands in for a secret taken out of a message. It names the kind, so
// the recipient knows something was there and what it was, and nothing more.
func outboundMarker(kind string) string { return "[redacted " + kind + "]" }

// outboundMarkerPrefix starts every marker, so that no rule takes a marker another
// rule left for a secret of its own.
const outboundMarkerPrefix = "[redacted"

var (
	// privateKeyBlock is a whole private key. One with no end takes the rest of the
	// text, as anything after its start could be some of it.
	privateKeyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----|\z)`)
	// headerLine is a line that reads as an HTTP header, as a person pastes one. Which
	// names carry a credential is the recorder's rule.
	headerLine = regexp.MustCompile(`(?im)^([ \t>*-]*["']?)([A-Za-z0-9_-]+)(["']?[ \t]*:[ \t]*["']?)((?:bearer|basic|token)[ \t]+)?([^\s"',;]{8,})`)
	// urlText is a URL in text, as far as it can run.
	urlText = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>()\[\]{}]+`)
)

// RedactOutbound takes the secrets out of text one session is sending another, and
// says what kinds it took out. It runs every rule the output redactor has for a
// command's output, plus the recorder's rules for credential headers and URL
// parameters. known is what the daemon
// knows by value; nil is its environment.
//
// Text with nothing to take out comes back as it was, byte for byte.
func RedactOutbound(text string, known *Secrets) (string, []SecretFound) {
	counts := map[string]int{}
	out := privateKeyBlock.ReplaceAllStringFunc(text, func(string) string {
		counts[KindPrivateKey]++
		return outboundMarker(KindPrivateKey)
	})
	out = replaceKnown(out, known.current(), counts)
	out = redactShapes(out, counts)
	out = redactHeaders(out, counts)
	out = redactURLs(out, counts)
	out = replaceCounted(out, secretScheme, counts, func(m []string) (string, string, bool) {
		kind := KindBearer
		if strings.EqualFold(m[1], "basic") {
			kind = KindBasic
		}
		return kind, m[1] + " " + outboundMarker(kind), true
	})
	out = replaceCounted(out, secretAssigned, counts, func(m []string) (string, string, bool) {
		if strings.HasPrefix(m[2], outboundMarkerPrefix) || isCode(m[1], m[2]) {
			return "", "", false
		}
		return KindAssigned, m[1] + outboundMarker(KindAssigned), true
	})
	if len(counts) == 0 {
		return text, nil
	}
	found := make([]SecretFound, 0, len(counts))
	for _, kind := range slices.Sorted(maps.Keys(counts)) {
		found = append(found, SecretFound{Kind: kind, Count: counts[kind]})
	}
	return out, found
}

// DescribeSecrets says what was taken out, in words a sender reads: kinds and counts.
func DescribeSecrets(found []SecretFound) string {
	parts := make([]string, len(found))
	for i, f := range found {
		parts[i] = fmt.Sprintf("%d %s", f.Count, f.Kind)
	}
	return strings.Join(parts, ", ")
}

// replaceKnown takes out the values the daemon knows to be secret, longest first, in
// each of the forms they take in JSON.
func replaceKnown(text string, known *Secrets, counts map[string]int) string {
	var forms []string
	for _, v := range known.values.Load().values {
		forms = append(forms, v)
		forms = append(forms, encodedForms(v)...)
	}
	slices.SortFunc(forms, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	for _, v := range slices.Compact(forms) {
		if n := strings.Count(text, v); n > 0 {
			counts[KindKnownSecret] += n
			text = strings.ReplaceAll(text, v, outboundMarker(KindKnownSecret))
		}
	}
	return text
}

// redactShapes takes out what looks like a credential, by the kind of its shape.
func redactShapes(text string, counts map[string]int) string {
	return secretShape.ReplaceAllStringFunc(text, func(match string) string {
		groups := secretShape.FindStringSubmatchIndex(match)
		kind := "secret"
		for i := range secretShapes {
			if groups[2*(i+1)] >= 0 {
				kind = secretShapes[i].kind
				break
			}
		}
		counts[kind]++
		return outboundMarker(kind)
	})
}

// redactHeaders takes the value out of a line written as a header that carries a
// credential, by the recorder's rule for which do.
func redactHeaders(text string, counts map[string]int) string {
	return replaceCounted(text, headerLine, counts, func(m []string) (string, string, bool) {
		if !record.IsCredentialHeader(m[2]) || strings.HasPrefix(m[5], outboundMarkerPrefix) {
			return "", "", false
		}
		return KindAuthHeader, m[1] + m[2] + m[3] + m[4] + outboundMarker(KindAuthHeader), true
	})
}

// redactURLs takes the password out of user:password@host, and the values of the
// query parameters the recorder counts as credentials.
func redactURLs(text string, counts map[string]int) string {
	return urlText.ReplaceAllStringFunc(text, func(u string) string {
		if m := secretInURL.FindStringSubmatchIndex(u); m != nil {
			counts[KindURLPassword]++
			u = u[:m[3]] + outboundMarker(KindURLPassword) + "@" + u[m[1]:]
		}
		path, query, ok := strings.Cut(u, "?")
		if !ok {
			return u
		}
		fragment := ""
		if i := strings.IndexByte(query, '#'); i >= 0 {
			query, fragment = query[:i], query[i:]
		}
		var b strings.Builder
		b.WriteString(path + "?")
		start := 0
		for i := 0; i <= len(query); i++ {
			if i < len(query) && query[i] != '&' && query[i] != ';' {
				continue
			}
			pair := query[start:i]
			name, value, hasValue := strings.Cut(pair, "=")
			if hasValue && value != "" && record.IsCredentialParam(name) {
				counts[KindURLParameter]++
				pair = name + "=" + outboundMarker(KindURLParameter)
			}
			b.WriteString(pair)
			if i < len(query) {
				b.WriteByte(query[i])
			}
			start = i + 1
		}
		return b.String() + fragment
	})
}

// replaceCounted replaces each match of re that decide takes, counting it by the kind
// decide gives.
func replaceCounted(text string, re *regexp.Regexp, counts map[string]int, decide func(groups []string) (kind, replacement string, ok bool)) string {
	return re.ReplaceAllStringFunc(text, func(match string) string {
		kind, replacement, ok := decide(re.FindStringSubmatch(match))
		if !ok {
			return match
		}
		counts[kind]++
		return replacement
	})
}

// secretDirs are directories whose contents are credentials, whatever their files are
// called.
var secretDirs = []string{".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure", ".gcloud", ".password-store"}

// SecretPath says whether a path names something no session should pass to another:
// a file named like one holding secrets, an SSH key (id_*), or anything under a
// directory that holds credentials.
func SecretPath(path string) bool {
	if secretFile(path) {
		return true
	}
	for part := range strings.SplitSeq(filepath.ToSlash(filepath.Clean(path)), "/") {
		lower := strings.ToLower(part)
		if slices.Contains(secretDirs, lower) || strings.HasPrefix(lower, "id_") {
			return true
		}
	}
	return false
}
