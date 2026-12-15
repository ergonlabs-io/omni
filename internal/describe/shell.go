package describe

import (
	"strings"
)

// A command is read as a list of simple commands joined by &&, ; and |, each a list of
// words. Anything this reader doesn't follow exactly makes the whole command unknown:
// a summary of part of a command would tell the person less than it does.

// segment is one simple command: its words, any file its output goes to, and how it
// joins the one before it ("" for the first, "&&", ";" or "|").
type segment struct {
	join   string
	words  []string
	out    string // a file the output is written to, with > or >>
	append bool   // >> rather than >
}

// split reads command into segments, or says it can't. It follows plain words, single
// and double quotes, the joins above, an
// output redirect to a file and the throwaway redirects 2>/dev/null and 2>&1. Every
// substitution, expansion of a variable, here-document, input redirect, subshell, group,
// background job, || and comment is refused, as are a backslash, a glob, ~ and ! outside
// quotes, and a line break inside a word.
func split(command string) ([]segment, bool) {
	var segs []segment
	cur := segment{}
	var word strings.Builder
	inWord := false
	redirect := "" // ">" or ">>" waiting for its file
	endWord := func() bool {
		if !inWord {
			return true
		}
		w := word.String()
		word.Reset()
		inWord = false
		if redirect != "" {
			if cur.out != "" || w == "" {
				return false
			}
			cur.out, cur.append, redirect = w, redirect == ">>", ""
			return true
		}
		cur.words = append(cur.words, w)
		return true
	}
	endSeg := func(join string) bool {
		if !endWord() || redirect != "" || len(cur.words) == 0 {
			return false
		}
		segs = append(segs, cur)
		cur = segment{join: join}
		return true
	}
	rs := []rune(command)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				if rs[j] == '\n' {
					return nil, false
				}
				j++
			}
			if j == len(rs) {
				return nil, false
			}
			word.WriteString(string(rs[i+1 : j]))
			inWord = true
			i = j
		case r == '"':
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				switch rs[j] {
				case '$', '`', '\\', '\n', '!':
					return nil, false
				}
			}
			if j == len(rs) {
				return nil, false
			}
			word.WriteString(string(rs[i+1 : j]))
			inWord = true
			i = j
		case r == ' ' || r == '\t':
			if !endWord() {
				return nil, false
			}
		case r == '\n':
			// A line break between commands is a ;, but only between whole ones.
			if !endWord() {
				return nil, false
			}
			if len(cur.words) > 0 {
				if !endSeg(";") {
					return nil, false
				}
			}
		case r == '&':
			if i+1 < len(rs) && rs[i+1] == '&' {
				if !endSeg("&&") {
					return nil, false
				}
				i++
				continue
			}
			return nil, false
		case r == ';':
			if !endSeg(";") {
				return nil, false
			}
		case r == '|':
			if i+1 < len(rs) && rs[i+1] == '|' {
				return nil, false
			}
			if !endSeg("|") {
				return nil, false
			}
		case r == '>':
			if !endWord() || redirect != "" {
				return nil, false
			}
			redirect = ">"
			if i+1 < len(rs) && rs[i+1] == '>' {
				redirect = ">>"
				i++
			}
		case r == '2' && !inWord && i+1 < len(rs) && rs[i+1] == '>':
			// 2>/dev/null and 2>&1 throw away or merge error output, nothing more.
			rest := string(rs[i:])
			switch {
			case strings.HasPrefix(rest, "2>/dev/null"):
				i += len("2>/dev/null") - 1
			case strings.HasPrefix(rest, "2>&1"):
				i += len("2>&1") - 1
			default:
				return nil, false
			}
			if i+1 < len(rs) && !strings.ContainsRune(" \t\n;|&", rs[i+1]) {
				return nil, false
			}
		case strings.ContainsRune("$`<(){}#\\~*?[]!", r):
			// '#' is a comment only at a word's start, but nothing here needs either.
			return nil, false
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if !endWord() || redirect != "" {
		return nil, false
	}
	if len(cur.words) > 0 {
		segs = append(segs, cur)
	} else if cur.join == "&&" || cur.join == "|" {
		return nil, false
	}
	return segs, len(segs) > 0
}
