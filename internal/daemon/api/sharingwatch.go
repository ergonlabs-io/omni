package api

import (
	"cmp"
	"slices"
	"sync"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Kinds of Watcher.
const (
	WatcherClient = "client"
	WatcherDevice = "device"
)

// watching is who follows each session through sharing: what the owner's clients
// show as the session's watchers. It is counted per subscription, so a client
// following a session twice is one watcher until both have gone.
type watching struct {
	mu sync.Mutex
	by map[event.SessionID]map[Watcher]int
	// touch is told of a session whose watchers changed.
	touch func(event.SessionID)
}

func (w *watching) add(id event.SessionID, who Watcher) {
	w.mu.Lock()
	if w.by == nil {
		w.by = map[event.SessionID]map[Watcher]int{}
	}
	if w.by[id] == nil {
		w.by[id] = map[Watcher]int{}
	}
	w.by[id][who]++
	first := w.by[id][who] == 1
	touch := w.touch
	w.mu.Unlock()
	if first && touch != nil {
		touch(id)
	}
}

func (w *watching) remove(id event.SessionID, who Watcher) {
	w.mu.Lock()
	last := false
	if n := w.by[id][who]; n > 0 {
		last = n == 1
		if last {
			delete(w.by[id], who)
			if len(w.by[id]) == 0 {
				delete(w.by, id)
			}
		} else {
			w.by[id][who] = n - 1
		}
	}
	touch := w.touch
	w.mu.Unlock()
	if last && touch != nil {
		touch(id)
	}
}

// of is who watches id, in a fixed order, or nil.
func (w *watching) of(id event.SessionID) []Watcher {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.by[id]) == 0 {
		return nil
	}
	out := make([]Watcher, 0, len(w.by[id]))
	for who := range w.by[id] {
		out = append(out, who)
	}
	slices.SortFunc(out, func(a, b Watcher) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name)) })
	return out
}

// watcher is who a scoped connection is, as the owner sees it watching.
func (c *conn) watcher() *Watcher {
	switch {
	case c.sharingName != "":
		return &Watcher{Kind: WatcherClient, Name: c.sharingName}
	case c.remote != nil:
		return &Watcher{Kind: WatcherDevice, Name: c.remote.Peer}
	}
	return nil
}

// audit is the name the sharing audit records a watcher by. A named client's name
// can't hold a colon, so a device's can't be taken for one.
func (w *Watcher) audit() string {
	if w.Kind == WatcherDevice {
		return "device:" + w.Name
	}
	return w.Name
}
