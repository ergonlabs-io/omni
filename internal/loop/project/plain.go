package project

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// plain is a tool's output as a version with rules.plain sends it: the log's JSON
// read out as text, so a file or a command's output reaches the model as it is,
// not escaped inside a string. Short fields are a header, a line each; a string
// with a line break is a body after them. The log keeps the JSON, so this is a
// pure function of it, and keeps the fields in the order the tool wrote them.
//
// Fields the model can't use are left out: an edit's file hashes, a command's
// wall time, and its output size when all the output is shown. A read's place in
// the file is one line.
//
// What a tool brings back is untrusted, so it must not be able to forge the
// framing. A header value or key with a control character in it is written
// JSON-quoted, so it stays on its line. A body ends only where the next one's
// label starts, so a result whose bodies hold a line that reads as a label is
// sent as JSON, as an earlier version sends it.
func plain(tool string, raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var s string
	if raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	fields, ok := objectFields(raw)
	if !ok {
		return string(raw)
	}
	var head []string
	var bodies []field
	switch tool {
	case "read":
		if line, rest, ok := readPlace(fields); ok {
			head, fields = append(head, line), rest
		}
	case "bash":
		fields = bashFields(fields)
	case "edit":
		fields = editFields(fields)
	}
	head, bodies = flatten("", fields, head, bodies)
	named := len(bodies) > 1 || (len(bodies) == 1 && !primary[bodies[0].key])
	if named && forgesALabel(bodies) {
		return string(wire(raw))
	}
	// A blank line ends the header and each body.
	out := strings.Join(head, "\n")
	for _, f := range bodies {
		var text string
		_ = json.Unmarshal(f.value, &text)
		switch {
		case out == "":
		case strings.HasSuffix(out, "\n"):
			out += "\n"
		default:
			out += "\n\n"
		}
		if named {
			out += label(f.key) + "\n"
		}
		out += text
	}
	return out
}

// flatten sorts fields into header lines and bodies. A nested object's fields
// go by their path, as in error.message, so its text is as plain as the rest.
func flatten(prefix string, fields []field, head []string, bodies []field) ([]string, []field) {
	for _, f := range fields {
		key := prefix + f.key
		switch f.value[0] {
		case '"':
			var text string
			_ = json.Unmarshal(f.value, &text)
			switch {
			case text == "":
			case strings.Contains(text, "\n"):
				bodies = append(bodies, field{key, f.value})
			default:
				head = append(head, safe(key)+": "+safe(text))
			}
		case '{':
			if inner, ok := objectFields(f.value); ok {
				head, bodies = flatten(key+".", inner, head, bodies)
				continue
			}
			head = append(head, safe(key)+": "+string(f.value))
		default:
			if string(f.value) != "null" {
				head = append(head, safe(key)+": "+string(f.value))
			}
		}
	}
	return head, bodies
}

// safe is text for one line of the header: as it is, or JSON-quoted if it holds
// anything that could end the line or look as if it did.
func safe(text string) string {
	if !strings.ContainsFunc(text, breaks) {
		return text
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(text)
	return strings.TrimSuffix(b.String(), "\n")
}

// breaks is a character a line of text shouldn't hold: a control character, or
// one of Unicode's line and paragraph separators.
func breaks(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}

func label(key string) string { return safe(key) + ":" }

// forgesALabel reports whether a body holds a line that reads as some body's
// label, so that where one body ends and the next starts would be in doubt.
func forgesALabel(bodies []field) bool {
	labels := map[string]bool{}
	for _, f := range bodies {
		labels[label(f.key)] = true
	}
	for _, f := range bodies {
		var text string
		_ = json.Unmarshal(f.value, &text)
		for line := range strings.Lines(text) {
			if labels[strings.TrimRightFunc(line, unicode.IsSpace)] {
				return true
			}
		}
	}
	return false
}

// primary names the fields that are what a tool brought back, so that one alone
// needs no name: a file, a command's output, the lines a search found.
var primary = map[string]bool{"content": true, "output": true, "matches": true}

type field struct {
	key   string
	value json.RawMessage
}

// objectFields reads a JSON object's fields in order. Values stay as they are,
// compacted, so a nested one reads as it was logged.
func objectFields(raw []byte) ([]field, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	var out []field
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := t.(string)
		if !ok {
			return nil, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		out = append(out, field{key, wire(value)})
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err == nil {
		return nil, false // something after the object
	}
	return out, true
}

func lookup(fields []field, key string) (json.RawMessage, bool) {
	for _, f := range fields {
		if f.key == key {
			return f.value, true
		}
	}
	return nil, false
}

func without(fields []field, keys ...string) []field {
	out := make([]field, 0, len(fields))
	for _, f := range fields {
		drop := false
		for _, k := range keys {
			drop = drop || f.key == k
		}
		if !drop {
			out = append(out, f)
		}
	}
	return out
}

// readPlace is a read's path and lines as one line, "a.go, lines 1-40 of 40".
func readPlace(fields []field) (string, []field, bool) {
	var path string
	var start, end int
	pathRaw, ok1 := lookup(fields, "path")
	startRaw, ok2 := lookup(fields, "startLine")
	endRaw, ok3 := lookup(fields, "endLine")
	if !ok1 || !ok2 || !ok3 || json.Unmarshal(pathRaw, &path) != nil ||
		json.Unmarshal(startRaw, &start) != nil || json.Unmarshal(endRaw, &end) != nil || start < 1 || end < start {
		return "", fields, false
	}
	line := fmt.Sprintf("%s, lines %d-%d", safe(path), start, end)
	if totalRaw, ok := lookup(fields, "totalLines"); ok {
		var total int
		if json.Unmarshal(totalRaw, &total) != nil {
			return "", fields, false
		}
		line += fmt.Sprintf(" of %d", total)
	}
	return line, without(fields, "path", "startLine", "endLine", "totalLines"), true
}

// bashFields drops a command's wall time, and its output size unless the output
// shown isn't all of it.
func bashFields(fields []field) []field {
	fields = without(fields, "wallMs")
	sizeRaw, ok := lookup(fields, "outputBytes")
	if !ok {
		return fields
	}
	var size int64
	var output string
	if outRaw, ok := lookup(fields, "output"); ok {
		_ = json.Unmarshal(outRaw, &output)
	}
	if json.Unmarshal(sizeRaw, &size) == nil && size == int64(len(output)) {
		return without(fields, "outputBytes")
	}
	return fields
}

// editFields drops the hash of each file an edit wrote. The ledger keeps those;
// the model never handles them.
func editFields(fields []field) []field {
	for i, f := range fields {
		if f.key != "files" {
			continue
		}
		var files []json.RawMessage
		if json.Unmarshal(f.value, &files) != nil {
			return fields
		}
		for j, file := range files {
			inner, ok := objectFields(file)
			if !ok {
				return fields
			}
			files[j] = joinObject(without(inner, "hash"))
		}
		out := slices.Clone(fields)
		out[i].value = wire(joinArray(files))
		return out
	}
	return fields
}

func joinObject(fields []field) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(f.key)
		b.Write(key)
		b.WriteByte(':')
		b.Write(f.value)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func joinArray(items []json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(item)
	}
	b.WriteByte(']')
	return b.Bytes()
}
