package daemon

import (
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// browserOff says why a session has no browser of omni's, or "" if it can have one.
// It goes by what the daemon recorded when it started the session, and by launched,
// which is the session's own launch process saying the person typed --browser (BR-33),
// never by anything a model, a page or a repository said. No setting lifts it.
//
// A wake fork is a session a peer's message started: page text must not reach what
// answers to a peer, so it has none, and nor does anything under it (BR-11).
//
// A wrapped agent keeps the browser it brought (D53), and has omni's as well only when
// the person asked for it as they launched it (D73). The session's record can't say
// that, as the switch is per launch and a record outlives one, so the answer comes
// from the launch process, on its writer socket, as the bridge's secret does. Anything
// that started a wrapped session other than a person at a terminal is refused however
// it came: a session a client started headless, a child, a fork, or one with a role,
// since none of them carries the person's switch.
func browserOff(meta event.SessionMeta, launched bool) string {
	switch {
	case meta.Role == event.RoleWake:
		return "a session started by a wake has no browser"
	case !strings.HasPrefix(string(meta.Kind), "wrapped"):
		return ""
	case !launched:
		return "a wrapped agent keeps its own browser tools, and has omni's only when the person turns it on as they launch it, with omni --browser"
	case meta.Headless, meta.Parent != nil, meta.ForkOf != "", meta.Role != "":
		return "only a session a person launched at a terminal can have omni's browser"
	}
	return ""
}

// withoutBrowser is a launcher as the session has it: with no browser where
// browserOff says so. launched is whether the session's launch process offered the
// browser, which only a wrapped session's can.
func withoutBrowser(l *firstparty.Launcher, meta event.SessionMeta, launched bool) *firstparty.Launcher {
	if why := browserOff(meta, launched); why != "" {
		return l.NoBrowser(why)
	}
	return l
}

// wrappedBrowser is omni's browser for a wrapped session, as api.WrappedBrowser: the
// launcher as the session has it, or why it has none.
func wrappedBrowser(l *firstparty.Launcher) func(meta event.SessionMeta, launched bool) (*firstparty.Launcher, error) {
	return func(meta event.SessionMeta, launched bool) (*firstparty.Launcher, error) {
		if l == nil {
			return nil, firstparty.ErrBrowserOff
		}
		if !strings.HasPrefix(string(meta.Kind), "wrapped") {
			return nil, firstparty.ErrBrowserOff
		}
		if why := browserOff(meta, launched); why != "" {
			return nil, browserRefusal(why)
		}
		return l.ForSession(meta.ProjectID, meta.ID), nil
	}
}

// browserRefusal is ErrBrowserOff with its reason.
type browserRefusal string

func (e browserRefusal) Error() string        { return firstparty.ErrBrowserOff.Error() + ": " + string(e) }
func (e browserRefusal) Is(target error) bool { return target == firstparty.ErrBrowserOff }
