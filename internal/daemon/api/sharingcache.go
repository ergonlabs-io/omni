package api

import (
	"context"
	"sync"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// maxSharingDepth bounds the walk up a session's parents. A tree deeper than this,
// or a loop, has no access: it is not worth a guess.
const maxSharingDepth = 64

// sharingCache holds what a sharing decision reads: each session's own list (its
// override, or its project's) and its parent. Every write to sharing state bumps gen
// and empties it, so a decision never rests on a list older than the last change.
type sharingCache struct {
	mu       sync.Mutex
	gen      uint64
	sessions map[event.SessionID]sharedSession
	projects map[event.ProjectID]sharedList
	// changing counts writes to sharing in progress, and settled is closed when the
	// last ends. A write lands on disk before it is committed here, so while one is
	// in progress no decision is made from what may be the list before it.
	changing int
	settled  chan struct{}
}

// sharedSession is one session's own sharing, before its parents are counted.
type sharedSession struct {
	list   sharedList
	parent event.SessionID
}

// sharedList is a list of entries, or none at all. ok false is a list that couldn't
// be read or doesn't check, which gives nobody anything.
type sharedList struct {
	entries []event.SharingEntry
	ok      bool
}

// level is the highest level the list gives entries that match name.
func (l sharedList) level(names func(event.SharingEntry) bool) string {
	if !l.ok {
		return ""
	}
	level := ""
	for _, e := range l.entries {
		if names(e) && config.SharingRank(e.Level) > config.SharingRank(level) {
			level = e.Level
		}
	}
	return level
}

// sharingChanged is called after a write that can change who sees what has been
// committed: the cache is dropped, then every named client is cut off, so each one
// reconnects to the new state.
func (s *Server) sharingChanged() {
	s.sharing.mu.Lock()
	s.sharing.gen++
	s.sharing.sessions = nil
	s.sharing.projects = nil
	s.sharing.mu.Unlock()
	s.cutSharingClients()
}

// beginSharingChange is called before a write that can change who sees what, and
// endSharingChange after it, whether or not it was made. Between them sessionMay
// waits: an entry streamed or a roster row pushed in that window is decided by the
// list as written, never by the one cached before it.
func (s *Server) beginSharingChange() {
	s.sharing.mu.Lock()
	defer s.sharing.mu.Unlock()
	s.sharing.changing++
	if s.sharing.settled == nil {
		s.sharing.settled = make(chan struct{})
	}
	s.sharing.gen++
	s.sharing.sessions, s.sharing.projects = nil, nil
}

func (s *Server) endSharingChange() {
	s.sharing.mu.Lock()
	defer s.sharing.mu.Unlock()
	s.sharing.changing--
	s.sharing.gen++
	s.sharing.sessions, s.sharing.projects = nil, nil
	if s.sharing.changing == 0 && s.sharing.settled != nil {
		close(s.sharing.settled)
		s.sharing.settled = nil
	}
}

// sharingSettled waits for any write to sharing in progress to end. It reports
// false if ctx ends first.
func (s *Server) sharingSettled(ctx context.Context) bool {
	s.sharing.mu.Lock()
	ch := s.sharing.settled
	s.sharing.mu.Unlock()
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *Server) sharingGen() uint64 {
	s.sharing.mu.Lock()
	defer s.sharing.mu.Unlock()
	return s.sharing.gen
}

// sharingLevel is the level audience has on a session: the lowest of the session's
// own and every parent's, so a session is never more visible than the one that
// started it. A session that can't be read, or is still being copied, has none.
func (s *Server) sharingLevel(ctx context.Context, audience func(event.SharingEntry) bool, id event.SessionID) string {
	level := "control"
	seen := map[event.SessionID]bool{}
	for depth := 0; ; depth++ {
		if depth == maxSharingDepth || seen[id] {
			return ""
		}
		seen[id] = true
		own, ok := s.sharedSession(ctx, id)
		if !ok {
			return ""
		}
		if l := own.list.level(audience); config.SharingRank(l) < config.SharingRank(level) {
			level = l
		}
		if level == "" || own.parent == "" {
			return level
		}
		id = own.parent
	}
}

// sharedSession reads a session's own sharing, from the cache if it is there.
func (s *Server) sharedSession(ctx context.Context, id event.SessionID) (sharedSession, bool) {
	s.sharing.mu.Lock()
	gen := s.sharing.gen
	own, ok := s.sharing.sessions[id]
	s.sharing.mu.Unlock()
	if ok {
		return own, true
	}
	sum, err := s.sums.latest(ctx, id)
	if err != nil {
		return sharedSession{}, false
	}
	if sum.meta.Parent != nil {
		own.parent = sum.meta.Parent.Session
	}
	// A copy is hidden until its copying is done: until then its own list may not
	// have arrived, and what it holds is the source's.
	copying := (sum.meta.ForkOf != "" || sum.meta.Wake != nil) && sum.fold.forkedAt == 0
	switch {
	case copying:
		return sharedSession{parent: own.parent}, true
	case sum.fold.sharing != nil:
		own.list = checked(sum.fold.sharing.Entries)
	case sum.meta.ProjectID != "":
		own.list = s.projectList(sum.meta.ProjectID, gen)
	default:
		own.list = sharedList{ok: true}
	}
	s.sharing.mu.Lock()
	if s.sharing.gen == gen {
		if s.sharing.sessions == nil {
			s.sharing.sessions = map[event.SessionID]sharedSession{}
		}
		s.sharing.sessions[id] = own
	}
	s.sharing.mu.Unlock()
	return own, true
}

// projectList is a project's sharing list, read as of gen.
func (s *Server) projectList(id event.ProjectID, gen uint64) sharedList {
	s.sharing.mu.Lock()
	list, ok := s.sharing.projects[id]
	s.sharing.mu.Unlock()
	if ok {
		return list
	}
	list = sharedList{}
	if s.cfg.Projects != nil {
		if p, err := s.cfg.Projects.GetProject(id); err == nil {
			if ps, err := config.ParseProjectSettings(p.Settings); err == nil {
				list = checked(ps.Sharing())
			}
		}
	}
	s.sharing.mu.Lock()
	if s.sharing.gen == gen {
		if s.sharing.projects == nil {
			s.sharing.projects = map[event.ProjectID]sharedList{}
		}
		s.sharing.projects[id] = list
	}
	s.sharing.mu.Unlock()
	return list
}

func checked(entries []event.SharingEntry) sharedList {
	if config.CheckSharing(entries) != nil {
		return sharedList{}
	}
	return sharedList{entries: entries, ok: true}
}
