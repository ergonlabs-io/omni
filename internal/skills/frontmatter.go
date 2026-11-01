package skills

import (
	"errors"
	"regexp"
	"strings"
)

// frontmatter is the keys that say what a skill is, and these are all that's read. A
// full YAML parser would hand over the rest, and the rest is what a skill must not
// have any effect through. Skills in the wild also carry text that YAML refuses, a
// description with a colon in it being the usual one, and Claude Code takes those.
type frontmatter struct {
	name        string
	description string
	whenToUse   string
	hidden      bool // disable-model-invocation: the model isn't to use it by itself
}

var (
	keyLine    = regexp.MustCompile(`^([A-Za-z0-9_-]+):(?:[ \t]+(.*))?$`)
	blockStyle = regexp.MustCompile(`^[|>][-+0-9]*(?:[ \t]+#.*)?$`)
)

// parse splits a file's start into frontmatter and what follows it. A file with none
// is a skill all the same, named after its folder. Frontmatter that never ends is an
// error, as what follows can't be told from it.
func parse(head []byte) (frontmatter, string, error) {
	text := strings.ReplaceAll(strings.TrimPrefix(string(head), "\xef\xbb\xbf"), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if strings.TrimRight(lines[0], " \t") != "---" {
		return frontmatter{}, text, nil
	}
	end := -1
	for i, line := range lines[1:] {
		if strings.TrimRight(line, " \t") == "---" {
			end = i + 1
			break
		}
	}
	if end < 0 {
		return frontmatter{}, "", errors.New("its frontmatter doesn't end")
	}

	var f frontmatter
	block := lines[1:end]
	for i := 0; i < len(block); i++ {
		m := keyLine.FindStringSubmatch(block[i])
		if m == nil {
			continue
		}
		start := i + 1
		for i+1 < len(block) && continues(block[i+1]) {
			i++
		}
		value := scalar(strings.TrimSpace(m[2]), block[start:i+1])
		switch m[1] {
		case "name":
			f.name = value
		case "description":
			f.description = value
		case "when_to_use":
			f.whenToUse = value
		case "disable-model-invocation":
			// A spelling that isn't known keeps a skill listed, so these are all of them.
			switch strings.ToLower(value) {
			case "true", "yes", "on":
				f.hidden = true
			}
		}
	}
	return f, strings.Join(lines[end+1:], "\n"), nil
}

// continues says a line belongs to the key above it. Lines that aren't indented and
// aren't keys are left for the loop to pass over.
func continues(line string) bool {
	return strings.TrimSpace(line) == "" || line[0] == ' ' || line[0] == '\t'
}

// scalar is a key's value as text. Whatever its style, it ends up on one line.
func scalar(first string, more []string) string {
	rest := strings.Join(more, "\n")
	switch {
	case blockStyle.MatchString(first):
		return oneLine(rest)
	case strings.HasPrefix(first, `"`):
		return oneLine(doubleQuoted(first[1:] + "\n" + rest))
	case strings.HasPrefix(first, `'`):
		return oneLine(singleQuoted(first[1:] + "\n" + rest))
	}
	if i := strings.Index(" "+first, " #"); i >= 0 {
		first = first[:max(i-1, 0)]
	}
	plain := oneLine(first + "\n" + rest)
	if plain == "~" || plain == "null" {
		return ""
	}
	return plain
}

func doubleQuoted(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			return out.String()
		case c == '\\' && i+1 < len(s):
			i++
			switch s[i] {
			case 'n', 't', 'r':
				out.WriteByte(' ')
			default:
				out.WriteByte(s[i])
			}
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func singleQuoted(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\'' {
			out.WriteByte(s[i])
			continue
		}
		if i+1 == len(s) || s[i+1] != '\'' {
			break
		}
		i++
		out.WriteByte('\'')
	}
	return out.String()
}

// describe is what the model is told about the skill. Claude Code adds when_to_use to
// the description, and takes the first paragraph of the body if there is neither.
func (f frontmatter) describe(body string) string {
	text := strings.TrimSpace(f.description + " " + f.whenToUse)
	if text == "" {
		text = firstParagraph(body)
	}
	return clip(oneLine(text))
}

func firstParagraph(body string) string {
	var out []string
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		switch {
		case line == "" && len(out) > 0:
			return strings.Join(out, " ")
		case line == "" || strings.HasPrefix(line, "#") && len(out) == 0:
		default:
			out = append(out, line)
		}
	}
	return strings.Join(out, " ")
}
