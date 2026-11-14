package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// A file is frontmatter and then the body:
//
//	---
//	id: build-quirks
//	title: "Build quirks"
//	hook: "make check needs Docker stopped"
//	type: project
//	state: active
//	writer: model
//	...
//	---
//	The body, in Markdown.
//
// A string value is JSON, so it has no way to run over a line, and a person may also
// write a plain one. Keys that aren't known are left alone and dropped on the next
// write: this is the whole format, and nothing in a file is run or followed.

var keyLine = regexp.MustCompile(`^([a-z_]+):[ \t]*(.*)$`)

func marshal(e Entry) []byte {
	var b strings.Builder
	line := func(key string, v any) {
		out, _ := json.Marshal(v)
		fmt.Fprintf(&b, "%s: %s\n", key, out)
	}
	b.WriteString("---\n")
	fmt.Fprintf(&b, "id: %s\n", e.ID)
	line("title", e.Title)
	line("hook", e.Hook)
	fmt.Fprintf(&b, "type: %s\nstate: %s\nwriter: %s\n", e.Type, e.State, e.Origin.Writer)
	if e.Origin.Session != "" {
		line("session", e.Origin.Session)
	}
	if e.Origin.Turn != "" {
		line("turn", e.Origin.Turn)
	}
	if e.Origin.Tainted {
		b.WriteString("tainted: true\n")
		line("taint", e.Origin.TaintKinds)
	}
	if e.Origin.AcceptedBy != "" {
		line("accepted_by", e.Origin.AcceptedBy)
	}
	fmt.Fprintf(&b, "created: %s\nupdated: %s\n---\n", e.Created.UTC().Format(time.RFC3339), e.Updated.UTC().Format(time.RFC3339))
	b.WriteString(e.Body)
	if !strings.HasSuffix(e.Body, "\n") {
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

func versionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

// unmarshal reads a file. id is the file's name, which the frontmatter must agree
// with. Anything that makes the file unfit to hand to a model is an error, so it is
// listed as a problem and never read as an entry.
func unmarshal(data []byte, id string, scope Scope) (Entry, error) {
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return Entry{}, errors.New("not text")
	}
	text := strings.ReplaceAll(strings.TrimPrefix(string(data), "\xef\xbb\xbf"), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if strings.TrimRight(lines[0], " \t") != "---" {
		return Entry{}, errors.New("no frontmatter")
	}
	end := -1
	for i, l := range lines[1:] {
		if strings.TrimRight(l, " \t") == "---" {
			end = i + 1
			break
		}
	}
	if end < 0 {
		return Entry{}, errors.New("its frontmatter doesn't end")
	}
	e := Entry{
		ID: id, Scope: scope, Type: "project", State: Active,
		Origin:  Provenance{Writer: WriterPerson},
		Body:    strings.TrimSuffix(strings.Join(lines[end+1:], "\n"), "\n"),
		Version: versionOf(data),
	}
	var tainted *bool
	for _, l := range lines[1:end] {
		m := keyLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		key, raw := m[1], strings.TrimSpace(m[2])
		str := func() (string, error) {
			if strings.HasPrefix(raw, `"`) {
				var s string
				if err := json.Unmarshal([]byte(raw), &s); err != nil {
					return "", fmt.Errorf("%s: %v", key, err)
				}
				return s, nil
			}
			return raw, nil
		}
		var err error
		switch key {
		case "id":
			var got string
			if got, err = str(); err == nil && got != id {
				err = fmt.Errorf("its id %q isn't its file's name", got)
			}
		case "title":
			e.Title, err = str()
		case "hook":
			e.Hook, err = str()
		case "type":
			e.Type, err = str()
		case "state":
			var s string
			s, err = str()
			e.State = State(s)
		case "writer":
			e.Origin.Writer, err = str()
		case "session":
			e.Origin.Session, err = str()
		case "turn":
			e.Origin.Turn, err = str()
		case "accepted_by":
			e.Origin.AcceptedBy, err = str()
		case "tainted":
			t := raw == "true"
			if raw != "true" && raw != "false" {
				err = errors.New("tainted: want true or false")
			}
			tainted = &t
		case "taint":
			if jerr := json.Unmarshal([]byte(raw), &e.Origin.TaintKinds); jerr != nil {
				err = fmt.Errorf("taint: %v", jerr)
			}
		case "created", "updated":
			var t time.Time
			if t, err = time.Parse(time.RFC3339, raw); err != nil {
				err = fmt.Errorf("%s: %v", key, err)
			}
			if key == "created" {
				e.Created = t
			} else {
				e.Updated = t
			}
		}
		if err != nil {
			return Entry{}, err
		}
	}
	e.Origin.Tainted = tainted != nil && *tainted
	if e.Updated.IsZero() {
		e.Updated = e.Created
	}
	// A hand-written file with a state of "active" that says it came from a tainted
	// session, and was never accepted, is what Put refuses: so it is here, as well.
	if err := e.check(); err != nil {
		return Entry{}, err
	}
	return e, nil
}
