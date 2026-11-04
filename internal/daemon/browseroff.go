package daemon

import (
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// browserOff says why a session has no browser of omni's, or "" if it can have one.
// It goes by what the daemon recorded when it started the session, never by anything
// a model, a page or a repository said, and no setting lifts it (BR-11).
//
// A wrapped agent with the bridge on has a shell and its own tools, and the gate can't
// see what a page puts in front of it. The bridge carries messages and nothing else,
// and the agent keeps the browser it brought (D53). Every wrapped session goes without,
// not only one with the bridge on, as it is the stricter rule and the bridge is a
// per-launch choice that the session record doesn't carry. A wake fork is a session a
// peer's message started: page text must not reach what answers to a peer.
func browserOff(meta event.SessionMeta) string {
	switch {
	case strings.HasPrefix(string(meta.Kind), "wrapped"):
		return "a wrapped agent keeps its own browser tools, and omni's isn't offered where the bridge can be on"
	case meta.Role == event.RoleWake:
		return "a session started by a wake has no browser"
	}
	return ""
}

// withoutBrowser is a launcher as the session has it: with no browser where
// browserOff says so.
func withoutBrowser(l *firstparty.Launcher, meta event.SessionMeta) *firstparty.Launcher {
	if why := browserOff(meta); why != "" {
		return l.NoBrowser(why)
	}
	return l
}
