package record

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// redactedValue replaces a credential header's value in recorded output. The
// header key is preserved so a captured session still shows which auth shape
// was used (x-api-key vs Authorization: Bearer) without leaking the secret.
const redactedValue = "[REDACTED]"

// IsCredentialHeader reports whether name carries a credential, per
// internal-docs/05-constraints.md §6: "Redact Authorization, x-api-key, and
// *-api-key in the recorder by default." Cookies are credentials by another
// name, and chatgpt-account-id identifies the account a ChatGPT login belongs
// to, which no recording or third-party backend has any use for.
//
// Beyond those it goes by family rather than by list, because a provider's
// next header won't be on a list: it splits the name into words, treating _
// and - alike, and looks for a word that only a credential uses. "token" counts
// only as the last word, and only in the singular. The plural is the rate limit
// family (anthropic-ratelimit-tokens-remaining), and a bare "key" doesn't count
// at all: idempotency-key and sec-websocket-key are not secrets, and a backend
// needs them.
//
// Exported because the recorder is not the only thing that needs the
// definition: the routing middleware must strip exactly these before
// forwarding to another backend. One predicate, two call sites — if the set
// omni redacts on disk ever drifted from the set it refuses to forward, one
// of the two would be wrong, and the forwarding side is the one that leaks.
func IsCredentialHeader(name string) bool {
	n := strings.ReplaceAll(strings.ToLower(name), "_", "-")
	switch n {
	case "cookie", "set-cookie", "chatgpt-account-id":
		return true
	}
	if strings.HasSuffix(n, "api-key") || strings.HasSuffix(n, "-token") || n == "token" {
		return true
	}
	for word := range strings.SplitSeq(n, "-") {
		switch word {
		case "authorization", "authentication", "auth", "apikey", "secret", "password", "credential", "credentials":
			return true
		}
	}
	return false
}

// IsCredentialParam reports whether a query parameter carries a credential.
// It is the header rule plus the names that are only secrets in a URL: Google
// puts its API key in ?key=, a signed URL its signature in ?sig=, and an OAuth
// redirect its authorization code in ?code=.
func IsCredentialParam(name string) bool {
	if n, err := url.QueryUnescape(name); err == nil {
		name = n
	}
	switch strings.ToLower(name) {
	case "key", "sig", "signature", "code":
		return true
	}
	return IsCredentialHeader(name)
}

// StripCredentialParams removes the credential parameters from a raw query
// string. A query with none comes back unchanged, so an agent's own parameters
// keep their order and their encoding.
func StripCredentialParams(raw string) string {
	kept := ""
	found := false
	for _, p := range queryPairs(raw) {
		if name, _, _ := strings.Cut(p.text, "="); IsCredentialParam(name) {
			found = true
			continue
		}
		if kept != "" {
			kept += p.sep
		}
		kept += p.text
	}
	if !found {
		return raw
	}
	return kept
}

// redactURL replaces the values of a recorded URL's credential parameters,
// keeping their names for the reason redactHeader keeps a header's. Every other
// byte of the URL is left as it arrived.
func (r *Recorder) redactURL(rawURL string) string {
	path, query, ok := strings.Cut(rawURL, "?")
	if !r.redact || !ok {
		return rawURL
	}
	var b strings.Builder
	b.WriteString(path)
	b.WriteByte('?')
	for i, p := range queryPairs(query) {
		if i > 0 {
			b.WriteString(p.sep)
		}
		name, _, hasValue := strings.Cut(p.text, "=")
		if hasValue && IsCredentialParam(name) {
			b.WriteString(name + "=" + redactedValue)
			continue
		}
		b.WriteString(p.text)
	}
	return b.String()
}

// queryPair is one name=value of a raw query, with the separator before it.
type queryPair struct{ sep, text string }

// queryPairs splits a raw query without decoding it. Both & and ; count as
// separators: Go's own parser refuses ;, but a server behind the proxy might
// not.
func queryPairs(raw string) []queryPair {
	var out []queryPair
	sep := ""
	for raw != "" {
		i := strings.IndexAny(raw, "&;")
		if i < 0 {
			return append(out, queryPair{sep, raw})
		}
		out = append(out, queryPair{sep, raw[:i]})
		sep, raw = raw[i:i+1], raw[i+1:]
	}
	return out
}

// tokenBodyLimit bounds the bodies withholdBody looks inside. A token exchange
// is a few hundred bytes, and count_tokens repeats a whole conversation.
const tokenBodyLimit = 64 << 10

// tokenFields are the fields of an OAuth token request. Any one of them means
// the body, and the response to it, hold a credential.
var tokenFields = map[string]bool{
	"grant_type":    true,
	"refresh_token": true,
	"access_token":  true,
	"id_token":      true,
	"client_secret": true,
	"code_verifier": true,
}

// withholdBody reports whether an exchange's bodies must stay off disk: it
// isn't a model call, and it logs in. Headers can't cover this traffic, because
// an OAuth token travels in the body, and a refresh token outlives the session.
//
// A model call is never withheld, however it reads. Its bodies are what the
// byte-exact guarantee is about, and a prompt may mention any of these words.
func (r *Recorder) withholdBody(provider, rawURL string, body []byte) bool {
	return r.redact && provider == "" && (isTokenPath(rawURL) || hasTokenField(body))
}

// isTokenPath reports whether a URL's path is an OAuth endpoint. Going by the
// path is what catches a token in a response to a request that held none.
func isTokenPath(rawURL string) bool {
	path, _, _ := strings.Cut(rawURL, "?")
	for segment := range strings.SplitSeq(strings.ToLower(path), "/") {
		if segment == "token" || strings.Contains(segment, "oauth") {
			return true
		}
	}
	return false
}

// hasTokenField reports whether body is JSON or a form with a top-level OAuth
// token field.
func hasTokenField(body []byte) bool {
	if len(body) == 0 || len(body) > tokenBodyLimit {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) == nil {
		for k := range obj {
			if tokenFields[k] {
				return true
			}
		}
		return false
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return false
	}
	for k := range form {
		if tokenFields[k] {
			return true
		}
	}
	return false
}

// redactHeader returns a copy of h suitable for writing to disk: credential
// headers have their values replaced, unless the Recorder was explicitly
// constructed with WithRedaction(false). Every other header is copied
// verbatim, except that a device or person identifier inside its value is
// replaced (Codex puts installation_id in the JSON of X-Codex-Turn-Metadata).
func (r *Recorder) redactHeader(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, v := range h {
		if r.redact && IsCredentialHeader(k) {
			out[k] = []string{redactedValue}
			continue
		}
		cp := make([]string, len(v))
		for i, s := range v {
			cp[i] = s
			if r.redact {
				cp[i] = string(redactIdentifiers([]byte(s)))
			}
		}
		out[k] = cp
	}
	return out
}

// identifierRE matches a string-valued field that names a device or a person,
// in plain JSON or in JSON nested inside a string (where the quotes are
// escaped). Group 1 is everything up to the value, which is replaced.
//
// These are the fields a recording has no use for and a person would not want
// committed: Codex's installation_id (a stable per-install id), and the ids
// Claude Code and Codex put in request metadata. metadata.user_id on Claude
// Code is user_<device hash>_account_<account uuid>_session_<uuid>, which names
// the device and the account in one string, so it goes whole.
//
// Kept on purpose, because threading, replay and the ledger read them: session
// ids and prompt_cache_key (a conversation, not a person), window, thread and
// agent ids, turn ids, and request ids.
var identifierRE = regexp.MustCompile(`(\\?"(?:installation_id|device_id|machine_id|user_id|account_id|account_uuid|organization_id|organization_uuid|email)\\?"\s*:\s*\\?")[^"\\]*`)

var identifierKeys = [][]byte{
	[]byte("installation_id"), []byte("device_id"), []byte("machine_id"), []byte("user_id"),
	[]byte("account_id"), []byte("account_uuid"), []byte("organization_id"), []byte("organization_uuid"),
	[]byte("email"),
}

// redactIdentifiers replaces the value of every identifier field in b.
func redactIdentifiers(b []byte) []byte {
	found := false
	for _, k := range identifierKeys {
		if bytes.Contains(b, k) {
			found = true
			break
		}
	}
	if !found {
		return b
	}
	return identifierRE.ReplaceAll(b, []byte("${1}"+redactedValue))
}

// metadataFields are the top-level request fields that hold client metadata.
// Identifiers are redacted inside these and nowhere else in a body: a prompt or
// a tool result may quote a field called user_id, and that is the user's text.
var metadataFields = map[string]bool{"metadata": true, "client_metadata": true}

// redactBody returns body with the identifiers in its top-level metadata
// objects replaced. Everything else is returned byte for byte, so a body with
// nothing to redact comes back as the same slice. The one place a model call's
// body is not stored as it came off the wire.
func (r *Recorder) redactBody(body []byte) []byte {
	if !r.redact || !bytes.Contains(body, []byte("metadata")) {
		return body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return body
	}
	var out []byte
	last := 0
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return body
		}
		var raw json.RawMessage
		start := int(dec.InputOffset())
		if err := dec.Decode(&raw); err != nil {
			return body
		}
		if !metadataFields[key] {
			continue
		}
		end := int(dec.InputOffset())
		value := body[start:end]
		if redacted := redactIdentifiers(value); !bytes.Equal(redacted, value) {
			if out == nil {
				out = make([]byte, 0, len(body))
			}
			out = append(out, body[last:start]...)
			out = append(out, redacted...)
			last = end
		}
	}
	if out == nil {
		return body
	}
	return append(out, body[last:]...)
}

// isEventStream reports whether a Content-Type value denotes an SSE stream.
func isEventStream(contentType string) bool {
	return strings.Contains(strings.ToLower(contentType), "text/event-stream")
}

var (
	textURL    = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>\\` + "`" + `]+`)
	textScheme = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	textHeader = regexp.MustCompile(`(?i)\b([A-Za-z][A-Za-z0-9_-]*)(\s*[:=]\s*)("?)([^\s",;&]{4,})`)
)

// RedactText applies the recorder's redaction rules to a string that is not an HTTP
// exchange, such as a field of an audit event: a URL loses the user name and password
// in it and the value of each credential parameter in its query, an Authorization
// scheme loses its token, and a name that IsCredentialHeader (api-key, password,
// x-api-key and so on) loses its value. Names and everything else stay, as they do in
// a recording.
func RedactText(s string) string {
	if s == "" {
		return s
	}
	s = textURL.ReplaceAllStringFunc(s, func(u string) string {
		scheme, rest, _ := strings.Cut(u, "://")
		end := len(rest)
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			end = i
		}
		host, tail := rest[:end], rest[end:]
		if at := strings.LastIndex(host, "@"); at >= 0 {
			host = host[at+1:]
		}
		r := &Recorder{redact: true}
		return scheme + "://" + host + r.redactURL(tail)
	})
	s = textScheme.ReplaceAllString(s, "$1 "+redactedValue)
	return textHeader.ReplaceAllStringFunc(s, func(m string) string {
		f := textHeader.FindStringSubmatch(m)
		if f[4] == redactedValue || !IsCredentialHeader(f[1]) {
			return m
		}
		return f[1] + f[2] + f[3] + redactedValue
	})
}

// RedactIdentifiers replaces the value of every identifier field in s, as the
// recorder does to a request's metadata, for text taken from a recording that is
// shown elsewhere.
func RedactIdentifiers(s string) string { return string(redactIdentifiers([]byte(s))) }
