package tools

import (
	"path/filepath"
	"strings"
)

// DocRefusedMarker is in every reply of omni doc that says a thing can't be done: it
// is the start of that reply's stop sentence (docs.StopSentence), which the loop looks
// for in a call's output. It is the whole of its first sentence because omni doc's help
// pages end in nearly the same words about what can't be done: a model that has only
// read the help hasn't been refused anything, and was told that it had.
const DocRefusedMarker = "omni can't do this, and no other tool on this Mac will be used for it."

// DocHuntRefused is what an agent is told when, after omni doc said it can't do a
// thing, it goes looking for another way to do it.
const DocHuntRefused = "omni doc said it can't do this, so no other program is looked for or installed for it. Nothing of this command ran. Finish what you can with omni doc, then tell the person plainly which part wasn't done."

// DocHunt says whether a command goes looking for another program to do what omni doc
// refused: an installer, a search for a program, or a one-line script that tries to
// import a library. It is a reading of the words, as TrashMisuse is, and is applied
// only in a turn in which omni doc has just said it can't. Anything it misses still
// meets the sandbox and the questions a person is asked.
func DocHunt(command string) bool {
	cmds, _ := lexShell(withoutHeredocs(command))
	for _, c := range cmds {
		words := c.words
		for len(words) > 0 && (launchers[filepath.Base(words[0])] || shellKeywords[words[0]]) {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		prog := filepath.Base(words[0])
		rest := strings.Join(words[1:], " ")
		switch {
		case prog == "brew", prog == "pip", prog == "pip3", prog == "pipx", prog == "conda", prog == "mamba",
			prog == "gem", prog == "apt", prog == "apt-get", prog == "port", prog == "which", prog == "whereis",
			prog == "mdfind", prog == "locate":
			return true
		case prog == "uv", prog == "npm", prog == "npx", prog == "pnpm", prog == "yarn", prog == "cargo", prog == "go":
			for _, w := range words[1:] {
				switch w {
				case "install", "add", "i", "pip", "get":
					return true
				}
			}
		case strings.HasPrefix(prog, "python"), prog == "node":
			// A script in a file of the person's isn't this; a one-liner, or -m pip, is.
			if strings.Contains(rest, "-m pip") || strings.Contains(rest, "-m ensurepip") {
				return true
			}
			for _, w := range words[1:] {
				if (w == "-c" || w == "-e" || w == "--eval") && (strings.Contains(rest, "import") || strings.Contains(rest, "require(")) {
					return true
				}
			}
		}
	}
	return false
}
