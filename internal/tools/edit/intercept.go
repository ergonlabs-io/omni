package edit

import (
	"encoding/json"
	"regexp"
	"strings"
)

// shellPatch is the one command form treated as a patch: an optional cd, then
// apply_patch reading a heredoc. Anything else is left to the shell.
var shellPatch = regexp.MustCompile(`^(?:cd\s+('[^'\n]+'|"[^"\n$` + "`" + `\\]+"|[^\s;&|<>$` + "`" + `'"\\()]+)\s*&&\s*)?(?:apply_patch|applypatch)\s+<<\s*('\w+'|"\w+"|\w+)[ \t]*\n`)

// InterceptShell recognises a shell command that is really a patch, which GPT
// models write out of habit, and returns input for the edit tool. It's strict:
// the command must be exactly one heredoc or a bare patch, because a command
// with anything else in it has to run in the shell to mean what it says.
func InterceptShell(command string) (json.RawMessage, bool) {
	s := strings.TrimSpace(command)
	if strings.HasPrefix(s, beginPatch) {
		return patchInput(s, "")
	}
	m := shellPatch.FindStringSubmatchIndex(s)
	if m == nil {
		return nil, false
	}
	workdir := ""
	if m[2] >= 0 {
		workdir = strings.Trim(s[m[2]:m[3]], `'"`)
	}
	delim := strings.Trim(s[m[4]:m[5]], `'"`)
	body, ok := strings.CutSuffix(s[m[1]:], "\n"+delim)
	if !ok || !strings.HasPrefix(strings.TrimSpace(body), beginPatch) {
		return nil, false
	}
	for _, l := range strings.Split(body, "\n") {
		if l == delim {
			return nil, false // the heredoc ends early, so more script follows
		}
	}
	return patchInput(body, workdir)
}

func patchInput(patch, workdir string) (json.RawMessage, bool) {
	raw, err := json.Marshal(rawInput{Patch: patch, Workdir: workdir})
	if err != nil {
		return nil, false
	}
	return raw, true
}
