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
// is sent, an error) holds addresses only this way (BR-15).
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
// ("bank.example/?token=x") or a scheme that isn't web's (BR-43).
var addressKeys = map[string]bool{"url": true, "href": true}

// schemeLead is a URI scheme and its colon at the start of a string.
var schemeLead = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:`)

// ScrubAddress is ScrubURL for a string known to be an address. What has "://" is
// scrubbed as a web address is. A scheme with no authority (javascript:, data:,
// mailto:) has no site and nothing in it that says where, so it keeps only its scheme.
// What has no scheme at all, or a host and port with none, loses its query and
// fragment as an address does.
func ScrubAddress(a string) string {
	if strings.Contains(a, "://") {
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
// of the raw bytes for "://" doesn't find, and the driver reads as the same address
// (BR-43). What isn't JSON is scrubbed as text and kept as a JSON string.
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
	out, err := Marshal(scrubValue(v))
	if err != nil {
		return raw
	}
	return out
}

func scrubValue(v any) any {
	switch x := v.(type) {
	case string:
		return ScrubURLs(x)
	case []any:
		for i := range x {
			x[i] = scrubValue(x[i])
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if s, ok := val.(string); ok && addressKeys[strings.ToLower(k)] {
				out[ScrubURLs(k)] = ScrubAddress(ScrubURLs(s))
				continue
			}
			out[ScrubURLs(k)] = scrubValue(val)
		}
		return out
	}
	return v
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

// WithholdTyped takes the text out of a browser_type call's arguments, an object that
// may hold it under "text". A person who types a password into a page, or a model that
// does for them, must not find it in a log that clients read (BR-44). Anything that
// isn't such an object is returned as it was.
func WithholdTyped(args json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(args, &m) != nil || m == nil {
		return args
	}
	raw, ok := m["text"]
	if !ok {
		return args
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = string(raw) // not a string: still not logged
	}
	m["text"], _ = Marshal(Withheld(text))
	out, err := Marshal(m)
	if err != nil {
		return args
	}
	return out
}

// WithholdTypedCall is WithholdTyped on the arguments of an mcp call's input
// ({"server":…,"tool":"browser_type","arguments":{…}}).
func WithholdTypedCall(input json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(input, &m) != nil || m == nil {
		return input
	}
	var tool string
	if json.Unmarshal(m["tool"], &tool) != nil || tool != TypedTool || len(m["arguments"]) == 0 {
		return input
	}
	m["arguments"] = WithholdTyped(m["arguments"])
	out, err := Marshal(m)
	if err != nil {
		return input
	}
	return out
}
