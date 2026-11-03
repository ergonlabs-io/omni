package gosearch

import (
	"os"
	"path"
	"path/filepath"
	"strings"
)

// A rule is one line of a .gitignore, or one --glob. The last rule that matches wins.
type rule struct {
	negate   bool
	dirOnly  bool
	anchored bool
	parts    []string
}

// ignoreFile is the rules of one directory, and the directory they speak for.
type ignoreFile struct {
	dir   string // absolute
	rules []*rule
}

const maxRules = 10_000

func parseRule(line string) *rule {
	line = strings.TrimRight(line, "\r")
	for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, `\ `) {
		line = strings.TrimSuffix(line, " ")
	}
	if line == "" || line[0] == '#' {
		return nil
	}
	r := &rule{}
	if line[0] == '!' {
		r.negate, line = true, line[1:]
	} else if strings.HasPrefix(line, `\!`) || strings.HasPrefix(line, `\#`) {
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		r.dirOnly, line = true, strings.TrimRight(line, "/")
	}
	r.anchored = strings.Contains(line, "/")
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return nil
	}
	r.parts = strings.Split(line, "/")
	return r
}

// parseRules reads a file of rules, in order.
func parseRules(data []byte) []*rule {
	var rules []*rule
	for line := range strings.SplitSeq(string(data), "\n") {
		if len(rules) >= maxRules {
			break
		}
		if r := parseRule(line); r != nil {
			rules = append(rules, r)
		}
	}
	return rules
}

// load reads the ignore files of one directory. A later file beats an earlier one:
// .gitignore, then .ignore, then .rgignore.
func load(dir string, repo bool) *ignoreFile {
	f := &ignoreFile{dir: dir}
	names := []string{".ignore", ".rgignore"}
	if repo {
		names = append([]string{".gitignore"}, names...)
	}
	for _, name := range names {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			f.rules = append(f.rules, parseRules(data)...)
		}
	}
	if len(f.rules) == 0 {
		return nil
	}
	return f
}

// exclude is a repository's .git/info/exclude, the weakest rules there are.
func exclude(dir string) []*rule {
	data, err := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if err != nil {
		return nil
	}
	return parseRules(data)
}

// inherited is what applies to a directory from the ones above it: their ignore files,
// outermost first, and the repository's .git/info/exclude. .gitignore files count from
// the top of the repository down. It also says whether dir is inside a repository. The
// user's global ignore file is not read, which keeps a search from depending on
// anything outside the workspace.
func inherited(dir string) ([]*ignoreFile, bool) {
	var above []string
	for d := filepath.Dir(dir); d != dir; d, dir = filepath.Dir(d), d {
		above = append(above, d)
	}
	top := -1 // index in above of the repository's top, counting from the nearest
	for i, d := range above {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			top = i
			break
		}
	}
	var stack []*ignoreFile
	for i := len(above) - 1; i >= 0; i-- {
		d := above[i]
		f := load(d, top >= 0 && i <= top)
		if i == top {
			if rules := exclude(d); len(rules) > 0 {
				if f == nil {
					f = &ignoreFile{dir: d}
				}
				f.rules = append(rules, f.rules...)
			}
		}
		if f != nil {
			stack = append(stack, f)
		}
	}
	return stack, top >= 0
}

// ignored applies a stack of ignore files, outermost first. It isn't asked about what
// is inside a directory that was ignored.
func ignored(stack []*ignoreFile, abs string, dir bool) bool {
	out := false
	for _, f := range stack {
		within, under := strings.CutPrefix(abs, f.dir+string(filepath.Separator))
		if !under {
			continue
		}
		within = filepath.ToSlash(within)
		for _, r := range f.rules {
			if r.matches(within, dir) {
				out = !r.negate
			}
		}
	}
	return out
}

func (r *rule) matches(rel string, dir bool) bool {
	if r.dirOnly && !dir {
		return false
	}
	if !r.anchored {
		return matchName(r.parts[0], path.Base(rel))
	}
	return matchParts(r.parts, strings.Split(rel, "/"))
}

// matchParts matches a pattern's segments against a path's. ** is any number of
// segments. Going back only as far as the latest ** is enough, and it keeps this to
// the product of the two lengths, whatever a file holds.
func matchParts(parts, names []string) bool {
	p, n := 0, 0
	star, resume := -1, 0
	for n < len(names) {
		switch {
		case p < len(parts) && parts[p] == "**":
			star, resume = p, n
			p++
		case p < len(parts) && matchName(parts[p], names[n]):
			p++
			n++
		case star >= 0:
			resume++
			p, n = star+1, resume
		default:
			return false
		}
	}
	for p < len(parts) && parts[p] == "**" {
		p++
	}
	return p == len(parts)
}

func matchName(pattern, name string) bool {
	ok, _ := path.Match(pattern, name)
	return ok
}
