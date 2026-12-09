package edit

import (
	"path/filepath"
	"sync"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// maxApplied bounds the post-images a ledger remembers. Retries follow their
// call closely, so the oldest are safe to drop: a retry that finds nothing
// here is refused as stale, never applied twice.
const maxApplied = 1024

// Hash names file content the way the log does.
func Hash(data []byte) string { return tools.FileHash(data) }

// postImage is what an edit left at a path. An empty hash means no file.
type postImage struct {
	path, hash string
}

// Ledger is one session's record of what its model has seen. It holds the
// hash of each file as last read, which is the precondition for editing it,
// and what each edit left behind, which is how a retry is recognised.
//
// The model never handles these hashes: patch text has no slot for one, and
// models copy them badly.
type Ledger struct {
	mu      sync.Mutex
	read    map[string]string
	shown   map[string]string // what a refusal showed anchors of, which isn't a read
	applied map[string][]postImage
	order   []string // keys of applied, oldest first
	// restored is set once the ledger has been rebuilt from a log in which tools
	// had run: an unread file may then be one read before a restart. A new session's
	// log has none, and nothing was restarted.
	restored bool
}

// NewLedger returns an empty ledger. Create one per session.
func NewLedger() *Ledger {
	return &Ledger{read: map[string]string{}, shown: map[string]string{}, applied: map[string][]postImage{}}
}

// Observe records that the model has read the file at an absolute path. data
// is the whole file, even if only part of it was shown.
func (l *Ledger) Observe(path string, data []byte) {
	l.record(canonical(path), Hash(data))
}

func (l *Ledger) record(key, hash string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.read[key] = hash
}

// show records that a refusal gave the model fresh anchors for this content.
func (l *Ledger) show(key, hash string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.shown[key] = hash
}

// anchorsFor reports whether a refusal showed the model this content's anchors.
func (l *Ledger) anchorsFor(key, hash string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h, ok := l.shown[key]
	return ok && h == hash
}

func (l *Ledger) forget(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.read, key)
	delete(l.shown, key)
}

// wasRestored reports whether this ledger was rebuilt from a session's log.
func (l *Ledger) wasRestored() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.restored
}

// last returns the hash of key as last read.
func (l *Ledger) last(key string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	h, ok := l.read[key]
	return h, ok
}

// remember stores what the edit with this fingerprint left behind.
func (l *Ledger) remember(fingerprint string, posts []postImage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.applied[fingerprint]; !ok {
		l.order = append(l.order, fingerprint)
	}
	l.applied[fingerprint] = posts
	for len(l.order) > maxApplied {
		delete(l.applied, l.order[0])
		l.order = l.order[1:]
	}
}

func (l *Ledger) posts(fingerprint string) []postImage {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.applied[fingerprint]
}

// Restore rebuilds what the log can tell a new daemon: the files the model read,
// from each read's tool call, and the edits it recorded, from each edit's tool
// call and diff, so an edit after a restart needs no second read and a retry is
// still recognised. A read records the hash of the file it saw, so an edit to a
// file that has changed since is refused as stale, as it would have been before
// the restart. A read logged before reads were recorded isn't known, and that
// file has to be read again. An edit whose diff never
// reached the log counts as not applied here, and the retry is refused as
// stale rather than repeated.
func (l *Ledger) Restore(workspace string, items []event.Item) {
	restore := l.Restoring(workspace)
	for _, it := range items {
		restore(it)
	}
}

// Restoring is Restore an item at a time, oldest first, for a log too long to hold.
func (l *Ledger) Restoring(workspace string) func(event.Item) {
	root, err := realPath(workspace)
	if err != nil {
		root = filepath.Clean(workspace)
	}
	inputs := map[event.ToolCallID]string{}
	ran := func() {
		l.mu.Lock()
		l.restored = true
		l.mu.Unlock()
	}
	return func(it event.Item) {
		switch b := it.Body.(type) {
		case event.ToolCall:
			ran()
			if b.Seen != nil && b.Status == event.ToolCompleted {
				l.record(canonical(b.Seen.Path), b.Seen.Hash)
				return
			}
			if b.Tool != toolName || len(b.RawInput) == 0 {
				return
			}
			if req, f := parseInput(b.RawInput); f == nil {
				inputs[b.ToolCallID] = req.fingerprint
			}
		case event.Diff:
			// A turn's diff is what happened to the files, which says nothing about
			// what the model has seen of them.
			if b.ToolCallID == "" {
				return
			}
			ran()
			var posts []postImage
			for _, c := range b.Changes {
				key := canonical(filepath.Join(root, c.Path))
				posts = append(posts, postImage{key, c.NewHash})
				if c.NewHash == "" {
					l.forget(key)
				} else {
					l.record(key, c.NewHash)
				}
			}
			if fp, ok := inputs[b.ToolCallID]; ok {
				l.remember(fp, posts)
			}
		}
	}
}

// canonical gives one key to every path naming a file.
func canonical(path string) string {
	if p, err := realPath(path); err == nil {
		return p
	}
	return filepath.Clean(path)
}
