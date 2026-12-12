package tools

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
)

// maxNamedFiles bounds how many files one command's words are checked for a download
// mark, globs expanded.
const maxNamedFiles = 256

// NamesDownload reports whether a shell command's words name a file with a download
// mark, taken as paths from dir, the folder it runs in: `cat statement.csv`, `python3
// sum.py --in=statement.csv`, `wc -l < statement.csv`, or a glob such as `*.csv`
// that matches one. It is the part of what a command reads that its words show, and
// no more: a file a program finds by itself, a folder it walks, a name built from a
// variable, or a path after a `cd` in the same line isn't seen. A word that can't be
// read as a path, or a file that can't be asked, is passed over.
func NamesDownload(dir, command string) bool {
	commands, _ := lexShell(command)
	checked := 0
	check := func(path string) bool {
		if checked >= maxNamedFiles {
			return false
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		checked++
		marked, err := downloadmark.Path(path)
		return err == nil && marked
	}
	for _, c := range commands {
		for _, w := range c.words {
			for _, path := range namedPaths(dir, w) {
				if check(path) {
					return true
				}
			}
			if checked >= maxNamedFiles {
				return false
			}
		}
	}
	return false
}

// namedPaths is what a word of a command could name as a file: itself, or the value
// of a --flag=value, made absolute from dir, with a glob expanded.
func namedPaths(dir, word string) []string {
	if strings.HasPrefix(word, "-") {
		_, value, ok := strings.Cut(word, "=")
		if !ok {
			return nil
		}
		word = value
	}
	if word == "" || strings.Contains(word, "$") {
		return nil
	}
	if word == "~" || strings.HasPrefix(word, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		word = filepath.Join(home, word[1:])
	}
	if !filepath.IsAbs(word) {
		if dir == "" {
			return nil
		}
		word = filepath.Join(dir, word)
	}
	if strings.ContainsAny(word, "*?[") {
		matches, err := filepath.Glob(word)
		if err != nil {
			return nil
		}
		return matches
	}
	return []string{word}
}

// MarkCommandDownloads marks the session, before a command starts, when its words
// name a file a browser or a mail client saved: see NamesDownload for what that
// covers. What it prints of the file is outside content, as read's would be.
func MarkCommandDownloads(env Env, command string) error {
	if !NamesDownload(env.Workspace, command) {
		return nil
	}
	return MarkTaint(env, TaintDownloaded("bash"))
}
