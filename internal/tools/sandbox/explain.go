package sandbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// Output that points at the sandbox. It is only ever a hint in a message: a
// program can print any of this, so nothing acts on a match.
var (
	setupFailed = []string{"bwrap: ", "sandbox-exec: ", "sandbox_apply"}
	netBlocked  = []string{
		"could not resolve host", "could not resolve hostname", "temporary failure in name resolution",
		"name or service not known", "nodename nor servname", "no such host",
		"network is unreachable", "socket: operation not permitted", "connect: operation not permitted",
		"dial tcp", "dial udp", "failed to connect to",
	}
	fsBlocked = []string{"operation not permitted", "permission denied", "read-only file system"}
	notFound  = "no such file or directory"

	absPath = regexp.MustCompile(`(?:^|[\s'"‘:=(])(/[^\s'"’:,)]+)`)
)

// Explain implements tools.Sandbox. It looks at a failed command's output and
// says what the sandbox may have refused and what to do about it.
func (s *Sandbox) Explain(output string) string {
	p, err := s.plan(tools.EscalateNone)
	if err != nil {
		return ""
	}
	var notes []string
	seen := map[string]bool{}
	note := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			notes = append(notes, n)
		}
	}
	for _, line := range strings.Split(output, "\n") {
		lower := strings.ToLower(line)
		switch {
		case containsAny(lower, setupFailed):
			note("the sandbox could not start the command, so it did not run. This isn't the command's fault; the session's sandbox needs fixing.")
		case !p.network && containsAny(lower, netBlocked):
			note(`network is off in this session. If the command needs it, call bash again with "escalate":"network" and a justification.`)
		case containsAny(lower, fsBlocked):
			note(s.explainPath(p, line, true))
		case strings.Contains(lower, notFound):
			note(s.explainPath(p, line, false))
		}
		if len(notes) >= 3 {
			break
		}
	}
	return strings.Join(notes, " ")
}

// explainPath says why the first path named on a line is out of reach. denied
// is whether the line says so; a path that merely wasn't found counts only if
// it is out of reach, because on Linux that is how a path outside looks.
func (s *Sandbox) explainPath(p *plan, line string, denied bool) string {
	// Last first: a line starts with the program complaining, and ends with
	// what it complains about.
	matches := absPath.FindAllStringSubmatch(line, -1)
	slices.Reverse(matches)
	for _, m := range matches {
		path := m[1]
		if !denied && (p.checkRead(path) == nil || !exists(filepath.Dir(path))) {
			continue
		}
		err := p.checkRead(path)
		if err == nil {
			err = p.checkWrite(path)
		}
		switch {
		case err == nil:
			continue
		case errors.Is(err, ErrProtected):
			return fmt.Sprintf("the sandbox blocked this: %v.", err)
		default:
			return fmt.Sprintf("the sandbox blocked this: %v. Folders can be granted to this session, "+
				`or call bash again with "escalate":"full" and a justification.`, err)
		}
	}
	if !denied {
		return ""
	}
	return fmt.Sprintf("the sandbox may have blocked this. This session can write to: %s.", writableList(p))
}

func writableList(p *plan) string {
	var out []string
	for _, f := range p.folders {
		if f.write {
			out = append(out, f.path)
		}
	}
	return strings.Join(append(out, p.scratch), ", ")
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
