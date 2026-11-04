package event

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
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

// ScrubJSON is ScrubURLs on every string in a JSON value, keys included, so an
// address that JSON escaped is found whole. What isn't JSON is scrubbed as text and
// kept as a JSON string.
func ScrubJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || !bytes.Contains(raw, []byte("://")) {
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
			out[ScrubURLs(k)] = scrubValue(val)
		}
		return out
	}
	return v
}
