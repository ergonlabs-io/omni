package event

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ScrubbedQuery is what stands for a query string or a fragment that was taken out.
const ScrubbedQuery = "…"

// webAddress finds addresses a browser goes to in text. It stops at a quote, a
// bracket, white space or a backslash, so an address in escaped text ends early, which
// only ever leaves more out.
var webAddress = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>\\` + "`" + `]+`)

// ScrubURL takes out the parts of a web address that carry data rather than say
// where: the query string, the fragment and any user name or password. What is left
// says the site and the page. A query or fragment becomes "?…" or "#…", so whoever
// reads it can still tell the address carried something.
//
// Tokens, codes and search terms travel in queries, and a page's address is in
// everything omni writes about browsing, so what omni keeps (the log, what a client
// is sent, an error) holds addresses only this way.
func ScrubURL(u string) string {
	scheme, rest, ok := strings.Cut(u, "://")
	if !ok {
		return u
	}
	end := len(rest)
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		end = i
	}
	host, tail := rest[:end], rest[end:]
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	// A fragment comes after any query, and a "?" inside a fragment is the fragment's.
	tail, frag, hasFrag := strings.Cut(tail, "#")
	path, _, hasQuery := strings.Cut(tail, "?")
	out := scheme + "://" + host + path
	if hasQuery {
		out += "?" + ScrubbedQuery
	}
	if hasFrag && frag != "" {
		out += "#" + ScrubbedQuery
	}
	return out
}

// ScrubURLs is ScrubURL on every web address in text.
func ScrubURLs(text string) string {
	if !strings.Contains(text, "://") {
		return text
	}
	return webAddress.ReplaceAllStringFunc(text, ScrubURL)
}

// addressKeys are the names a browser call gives an address under. A string under one
// is an address whatever its spelling, so it is scrubbed as one even with no scheme
// ("bank.example/?token=x") or a scheme that isn't web's.
var addressKeys = map[string]bool{"url": true, "href": true}

// schemeSlashes is a scheme followed by "//" at the start of a string: the only place
// "://" makes a string a hierarchical address. Anywhere later it is a part of a path
// or a query, and the string is another kind of address.
var schemeSlashes = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://`)

// schemeLead is a URI scheme and its colon at the start of a string.
var schemeLead = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:`)

// ScrubAddress is ScrubURL for a string known to be an address. What has "://" is
// scrubbed as a web address is. A scheme with no authority (javascript:, data:,
// mailto:) has no site and nothing in it that says where, so it keeps only its scheme.
// What has no scheme at all, or a host and port with none, loses its query and
// fragment as an address does.
func ScrubAddress(a string) string {
	if schemeSlashes.MatchString(a) {
		return ScrubURL(a)
	}
	if lead := schemeLead.FindString(a); lead != "" && !hostPort(a[len(lead):]) {
		return lead + ScrubbedQuery
	}
	tail, frag, hasFrag := strings.Cut(a, "#")
	path, _, hasQuery := strings.Cut(tail, "?")
	out := path
	if hasQuery {
		out += "?" + ScrubbedQuery
	}
	if hasFrag && frag != "" {
		out += "#" + ScrubbedQuery
	}
	return out
}

// hostPort says whether rest, what follows a colon, is a port: "localhost:3000/x".
func hostPort(rest string) bool {
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	return i > 0 && (i == len(rest) || strings.ContainsRune("/?#", rune(rest[i])))
}

// ScrubJSON is ScrubURLs on every string in a JSON value, keys included, so an
// address that JSON escaped is found whole, and ScrubAddress on a string under an
// address key. It always decodes first: JSON may spell "/" as "\/", which a search
// of the raw bytes for "://" doesn't find, and the driver reads as the same address.
// What isn't JSON is scrubbed as text and kept as a JSON string. Input that
// has nothing to scrub is returned as it came, not written again.
func ScrubJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		out, _ := json.Marshal(ScrubURLs(string(raw)))
		return out
	}
	v, changed := scrubValue(v)
	if !changed {
		return raw
	}
	out, err := Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

// scrubValue is v with its strings scrubbed, and whether any changed.
func scrubValue(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		// Arguments some providers keep as a string of JSON are scrubbed as the JSON
		// they are: an address under "url" there has no scheme to find in the text, or
		// spells "/" as "\/".
		if t := strings.TrimSpace(x); (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && json.Valid([]byte(t)) {
			if out := string(ScrubJSON(json.RawMessage(t))); out != t {
				return out, true
			}
			return x, false
		}
		out := ScrubURLs(x)
		return out, out != x
	case []any:
		changed := false
		for i := range x {
			var c bool
			x[i], c = scrubValue(x[i])
			changed = changed || c
		}
		return x, changed
	case map[string]any:
		out := make(map[string]any, len(x))
		changed := false
		for k, val := range x {
			nk := ScrubURLs(k)
			var nv any
			var c bool
			if str, ok := val.(string); ok && addressKeys[strings.ToLower(k)] && looksLikeAddress(str) {
				nv = ScrubAddress(ScrubURLs(str))
				c = nv != val
			} else {
				nv, c = scrubValue(val)
			}
			out[nk] = nv
			changed = changed || c || nk != k
		}
		return out, changed
	}
	return v, false
}

// looksLikeAddress says a string under an address key may be one: it has no white
// space, or it has a scheme such as data: that may hold some. A sentence under "href"
// is left as it is.
func looksLikeAddress(s string) bool {
	if lead := schemeLead.FindString(s); lead != "" && !hostPort(s[len(lead):]) {
		return true
	}
	return s != "" && !strings.ContainsAny(s, " \t\r\n")
}

// TypedTool is the browser tool that types text into a page.
const TypedTool = "browser_type"

// Withheld says a typed text was kept out, and how long it was: enough to tell a
// short entry from a long one, and nothing of what it said.
func Withheld(text string) string { return WithheldLen(utf8.RuneCountInString(text)) }

// WithheldLen is Withheld for a text of n characters.
func WithheldLen(n int) string {
	return fmt.Sprintf("[typed text withheld: %d characters]", n)
}

// EarlierTexts says how many texts typed on a site earlier omni no longer keeps, so
// a question about a send that may carry them doesn't list fewer without saying so.
func EarlierTexts(n int) string {
	if n == 1 {
		return "[1 text typed here earlier isn't kept, so it isn't shown]"
	}
	return fmt.Sprintf("[%d texts typed here earlier aren't kept, so they aren't shown]", n)
}

// withheldPrefix starts every placeholder Withheld makes.
const withheldPrefix = "[typed text withheld: "

// IsWithheld says a string is a placeholder Withheld made, not a text.
func IsWithheld(s string) bool { return isWithheld(s) }

// isWithheld says a string is a placeholder already, so it isn't counted as a text.
func isWithheld(s string) bool {
	return strings.HasPrefix(s, withheldPrefix) && strings.HasSuffix(s, " characters]")
}

// withholdKeys takes the text out of every key of an object that is "text" in any
// case, as the decoder reads a field: encoding/json matches names without case. ok is
// false if raw isn't an object.
func withholdKeys(raw json.RawMessage) (json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return raw, false
	}
	changed := false
	for k, v := range m {
		if !strings.EqualFold(k, "text") {
			continue
		}
		var text string
		if json.Unmarshal(v, &text) == nil && isWithheld(text) {
			continue
		}
		if json.Unmarshal(v, &text) != nil {
			text = string(v) // not a string: still not logged
		}
		m[k], _ = Marshal(Withheld(text))
		changed = true
	}
	if !changed {
		return raw, true
	}
	out, err := Marshal(m)
	if err != nil {
		return raw, true
	}
	return out, true
}

// WithholdTypedArguments takes the text out of a browser_type call's arguments.
// A person who types a password into a page, or a model that does for them, must not
// find it in a log that clients read. Arguments are an object that may hold "text" in
// any case, or a JSON string that holds one: anything else can't be told apart from a
// text, so it is withheld whole.
func WithholdTypedArguments(args json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(args)
	switch {
	case len(t) == 0 || string(t) == "null":
		return args
	case t[0] == '{':
		out, _ := withholdKeys(args)
		return out
	case t[0] == '"':
		var inner string
		if json.Unmarshal(t, &inner) == nil {
			if isWithheld(inner) {
				return args
			}
			if out, ok := withholdKeys(json.RawMessage(inner)); ok {
				quoted, _ := Marshal(string(out))
				return quoted
			}
		}
	}
	out, _ := Marshal(Withheld(string(args)))
	return out
}

// WithholdTypedCall is WithholdTypedArguments on the arguments of an mcp call's input
// ({"server":…,"tool":"browser_type","arguments":{…}}), its field names read as the
// mcp tool reads them, without case. Doing it again changes nothing.
func WithholdTypedCall(input json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(input, &m) != nil || m == nil {
		return input
	}
	typed := false
	for k, v := range m {
		var tool string
		if strings.EqualFold(k, "tool") && json.Unmarshal(v, &tool) == nil && tool == TypedTool {
			typed = true
		}
	}
	if !typed {
		return input
	}
	changed := false
	for k, v := range m {
		if strings.EqualFold(k, "arguments") {
			if w := WithholdTypedArguments(v); string(w) != string(v) {
				m[k], changed = w, true
			}
		}
	}
	if !changed {
		return input
	}
	out, err := Marshal(m)
	if err != nil {
		return input
	}
	return out
}

// WithholdTypedDeep is WithholdTypedCall on every object in a JSON value that is such
// a call, wherever it is: a log entry holds the model's own copy of a response, which
// has the call in it, and a provider may hold it as a JSON string inside. Anything
// that has none is returned as it came.
func WithholdTypedDeep(raw json.RawMessage) json.RawMessage {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return raw
	}
	v, changed := withholdIn(v)
	if !changed {
		return raw
	}
	out, err := Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

func withholdIn(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		if t := strings.TrimSpace(x); strings.HasPrefix(t, "{") && strings.Contains(x, TypedTool) {
			if out := WithholdTypedDeep(json.RawMessage(t)); string(out) != t {
				return string(out), true
			}
		}
	case []any:
		changed := false
		for i := range x {
			var c bool
			x[i], c = withholdIn(x[i])
			changed = changed || c
		}
		return x, changed
	case map[string]any:
		if raw, err := Marshal(x); err == nil {
			if out := WithholdTypedCall(raw); string(out) != string(raw) {
				var m map[string]any
				d := json.NewDecoder(bytes.NewReader(out))
				d.UseNumber()
				if d.Decode(&m) == nil {
					return m, true
				}
			}
		}
		changed := false
		for k, val := range x {
			var c bool
			x[k], c = withholdIn(val)
			changed = changed || c
		}
		return x, changed
	}
	return v, false
}
