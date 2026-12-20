package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/skillstore"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// DefaultRetention is how long a session is kept after it last changed, when
	// nothing says otherwise: config.DefaultRetentionDays.
	DefaultRetention = 90 * 24 * time.Hour
	// sessionSweepEvery is how often the daemon deletes old sessions on its own.
	sessionSweepEvery = time.Hour
	// blobGrace is how young an unreferenced blob gc leaves alone. Puts and collects
	// share a lock, so this is a margin, not what keeps a blob being put.
	blobGrace = time.Hour
	// minSecret is the shortest text scrub looks for. Anything shorter would match
	// most of a log.
	minSecret = 8
)

// CheckpointStores removes the stores native sessions keep of their working files.
// They're a copy that a log's retention can't see, so gc and scrub take them too.
type CheckpointStores interface {
	// RemoveCheckpoints drops one session's store, and says whether it had one.
	RemoveCheckpoints(meta event.SessionMeta) (bool, error)
	// SweepCheckpoints drops every store nothing has added to since cutoff, and
	// stops between stores once ctx ends.
	SweepCheckpoints(ctx context.Context, cutoff time.Time) (int, error)
}

// ScratchFolders removes the scratch folders native sessions keep across their runs.
// They are outside omni's home, so a session's deletion doesn't take them with it.
type ScratchFolders interface {
	// RemoveScratch drops one session's folder. Nothing of it may be running.
	RemoveScratch(id event.SessionID) error
	// SweepScratch drops the folders of sessions that are gone, which a daemon
	// stopped between a deletion and its cleanup leaves, and says how many.
	SweepScratch(ctx context.Context, gone func(event.SessionID) bool) (int, error)
}

// removeScratch drops a deleted session's scratch folder, if the native runner
// keeps one. The session is gone either way: a folder left over is the sweep's.
func (s *Server) removeScratch(id event.SessionID) {
	if f, ok := s.cfg.Native.(ScratchFolders); ok {
		if err := f.RemoveScratch(id); err != nil {
			fmt.Fprintf(os.Stderr, "omni: session %s: its scratch folder stays: %v\n", id, err)
		}
	}
}

// sweepScratch drops the scratch folders of sessions that are gone.
func (s *Server) sweepScratch(ctx context.Context) {
	f, ok := s.cfg.Native.(ScratchFolders)
	if !ok {
		return
	}
	gone := func(id event.SessionID) bool {
		_, err := s.cfg.Sessions.Get(ctx, id)
		return errors.Is(err, sessionlog.ErrNotFound)
	}
	if _, err := f.SweepScratch(ctx, gone); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "omni: sweeping scratch folders: %v\n", err)
	}
}

// retention is how long a session is kept after it last changed, and false when
// nothing is deleted for its age unless someone names one: sessions.retention_days
// is 0, or omni.conf can't be read.
func (s *Server) retention() (time.Duration, bool) {
	if s.cfg.Retention == nil {
		return DefaultRetention, true
	}
	r := s.cfg.Retention()
	return r, r > 0
}

// SweepSessions is session.gc as the daemon runs it on its own, at start and every
// hour: the same rules, the same steps and the same record of what went. A session
// that runs, that a client follows, or that is in a tree with one that hasn't
// finished stays. With sessions.retention_days at 0 it does nothing.
func (s *Server) SweepSessions(ctx context.Context) (GCResult, error) {
	// A deleted session's scratch folder goes whatever retention says.
	s.sweepScratch(ctx)
	if _, on := s.retention(); !on {
		return GCResult{Removed: []event.SessionID{}, Skipped: []GCSkip{}}, nil
	}
	c := &call{ctx: ctx, s: s, method: "session.gc"}
	if err := c.clockLooksWrong(); err != nil {
		return GCResult{Removed: []event.SessionID{}, Skipped: []GCSkip{}}, err
	}
	return c.sessionsGC(GCParams{})
}

// ErrClockSuspect is why a sweep that wasn't asked for by a person is refused: the
// clock says every session is older than retention, which a clock that jumped
// forward says too.
var ErrClockSuspect = errors.New("not removing old sessions")

// clockLooksWrong refuses the daemon's own sweep when its cutoff is later than the
// newest activity on the machine: that is every session at once, and a clock that
// jumped forward is the likelier cause. Any new activity ends the doubt, and a person
// can still run session.gc with an age.
func (c *call) clockLooksWrong() error {
	age, _ := c.s.retention()
	cutoff := c.s.now().Add(-age)
	all, err := c.s.cfg.Sessions.List(c.ctx, event.SessionFilter{})
	if err != nil || len(all) == 0 {
		return err
	}
	var newest int64
	for _, m := range all {
		sum, err := c.s.sums.latest(c.ctx, m.ID)
		if err != nil {
			return nil // a log that won't read can't show the clock is wrong
		}
		newest = max(newest, c.sessionOf(sum).LastActivityAtMs)
	}
	if cutoff.UnixMilli() <= newest {
		return nil
	}
	return fmt.Errorf("%w: every session is older than the cutoff of %s, and the newest activity on this machine is %s. "+
		"If the clock jumped forward this keeps your history; once anything new happens the sweep runs as usual, "+
		"or run: omni session gc --older-than <days> --yes",
		ErrClockSuspect, cutoff.UTC().Format(time.DateOnly), time.UnixMilli(newest).UTC().Format(time.DateOnly))
}

// SweepSessionsEvery runs SweepSessions now and every hour until ctx ends, and says
// what each run removed or couldn't.
func (s *Server) SweepSessionsEvery(ctx context.Context, logf func(string, ...any)) {
	tick := time.NewTicker(sessionSweepEvery)
	defer tick.Stop()
	refused := false
	for {
		got, err := s.SweepSessions(ctx)
		if errors.Is(err, ErrClockSuspect) {
			if !refused { // said once, not every hour
				logf("%v", err)
			}
			refused = true
		} else {
			refused = false
			if err != nil && ctx.Err() == nil {
				logf("removing old sessions: %v", err)
			}
		}
		if len(got.Removed) > 0 {
			logf("removed %d sessions nothing had touched since %s, with the sessions below them",
				len(got.Removed), time.UnixMilli(got.CutoffMs).UTC().Format(time.DateOnly))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// sessionsGC removes every tree of sessions that has been left alone for longer than
// retention, then the checkpoint stores as old, then the blobs nothing refers to.
//
// A tree goes whole or not at all, and only if every session in it is finished and
// nothing holds it. A session whose writer stopped without ending it is left: that is
// what recovery works from. So is one whose log won't read, or one waiting for an
// approval. Each is reported with why, if it is otherwise old enough to go.
func (c *call) sessionsGC(p GCParams) (GCResult, error) {
	if p.OlderThanDays < 0 {
		return GCResult{}, invalidParams("olderThanDays can't be negative")
	}
	names, err := c.names()
	if err != nil {
		return GCResult{}, err
	}
	age, on := c.s.retention()
	if p.OlderThanDays > 0 {
		age, on = time.Duration(p.OlderThanDays)*24*time.Hour, true
	}
	if !on {
		return GCResult{}, invalidParams("sessions.retention_days is 0, or omni.conf can't be read, so nothing is old enough to go: say how old with olderThanDays")
	}
	c.s.gcMu.Lock()
	defer c.s.gcMu.Unlock()
	cutoff := c.s.now().Add(-age)
	out := GCResult{CutoffMs: cutoff.UnixMilli(), Removed: []event.SessionID{}, Skipped: []GCSkip{}}

	all, err := c.s.cfg.Sessions.List(c.ctx, event.SessionFilter{})
	if err != nil {
		return GCResult{}, err
	}
	known := make(map[event.SessionID]bool, len(all))
	for _, m := range all {
		known[m.ID] = true
	}
	for _, top := range all {
		// A daemon going down stops between trees: one is removed whole or not at all.
		if err := c.ctx.Err(); err != nil {
			return out, err
		}
		if top.Parent != nil && known[top.Parent.Session] {
			continue // it goes with its tree
		}
		tree := subtree(top, all)
		why, old := c.keep(tree, cutoff)
		if !old {
			continue
		}
		if why != "" {
			out.Skipped = append(out.Skipped, GCSkip{SessionID: top.ID, Reason: why})
			continue
		}
		if p.DryRun {
			out.Removed = append(out.Removed, top.ID)
			continue
		}
		err := c.removeTree(names, tree)
		var busy *Error
		if errors.As(err, &busy) && busy.Data.Code == CodeSessionBusy {
			out.Skipped = append(out.Skipped, GCSkip{SessionID: top.ID, Reason: "in use"})
			continue
		}
		if err != nil {
			return out, err
		}
		out.Removed = append(out.Removed, top.ID)
	}
	if p.DryRun {
		return out, nil
	}
	sweep, err := c.s.SweepCaptures(c.ctx)
	out.Captures, out.CaptureRequests = sweep.Captures, sweep.Requests
	if err != nil {
		return out, err
	}
	// What a delete cut short, this one included, before the blobs its refs would keep.
	if _, err := c.s.cfg.Sessions.RemoveLeftovers(c.ctx, cutoff); err != nil {
		return out, err
	}
	if c.s.cfg.Checkpoints != nil {
		n, err := c.s.cfg.Checkpoints.SweepCheckpoints(c.ctx, cutoff)
		out.Checkpoints = n
		if err != nil {
			return out, err
		}
	}
	if c.s.cfg.Blobs != nil {
		gc, err := c.s.cfg.Blobs.Collect(c.ctx, blobGrace)
		out.Blobs, out.BlobBytes = gc.Removed, gc.Bytes
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// keep says why a tree has to stay, if it does, and whether every session in it
// last changed before cutoff, which is the only time the reason matters.
func (c *call) keep(tree []event.SessionMeta, cutoff time.Time) (why string, old bool) {
	for _, m := range tree {
		sum, err := c.s.sums.latest(c.ctx, m.ID)
		if err != nil {
			why = fmt.Sprintf("session %s's log can't be read (%v): it's kept for whoever recovers it", m.ID, err)
			continue
		}
		s := c.sessionOf(sum)
		if s.LastActivityAtMs >= cutoff.UnixMilli() {
			return "", false
		}
		if why != "" {
			continue
		}
		switch {
		case s.StuckWriter != nil:
			why = fmt.Sprintf("session %s has a writer that stopped answering", m.ID)
		case s.State == StateUnknown:
			why = fmt.Sprintf("session %s's writer stopped without ending it: recovery may still need it", m.ID)
		case s.State == StateRequiresAction:
			why = fmt.Sprintf("session %s is waiting for an answer", m.ID)
		case s.State != StateEnded && s.State != StateIdle:
			why = fmt.Sprintf("session %s is %s", m.ID, s.State)
		}
	}
	return why, true
}

// sessionScrub removes a secret from everything omni keeps of a session: the log
// entries that hold it are tombstoned, request and response bodies that hold it are
// deleted, as are the session's task output and attachments that do, its refs to
// blobs that do are dropped, and its checkpoint store goes whole, since a store can't
// lose one file. Files it can't remove without breaking the session are named. The
// secret is never written anywhere, the daemon's log included.
//
// Like delete it needs the session to itself, and refuses while anything runs or
// follows it.
func (c *call) sessionScrub(p ScrubParams) (ScrubResult, error) {
	if len(p.Secret) < minSecret {
		return ScrubResult{}, invalidParams("a secret to remove has to be at least %d characters", minSecret)
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return ScrubResult{}, err
	}
	skillTargets, err := c.checkSkillScrub(meta.ProjectID, p)
	if err != nil {
		return ScrubResult{}, err
	}
	hold, err := c.s.cfg.Sessions.Hold(c.ctx, meta.ID)
	if errors.Is(err, sessionlog.ErrLeaseHeld) {
		return ScrubResult{}, fail(rpcServerError, CodeSessionBusy, "session %s is in use: stop whatever is running or following it", meta.ID)
	}
	if err != nil {
		return ScrubResult{}, err
	}
	defer hold.Release()
	// The recorded-skill side is checked and locked before the session changes, so a
	// busy or changed skill leaves the whole scrub undone rather than half done.
	var skillLease *skillstore.ScrubLease
	if c.s.cfg.Skills != nil && meta.ProjectID != "" {
		skillLease, err = c.s.cfg.Skills.BeginScrub(meta.ProjectID, p.Secret, skillTargets...)
		if err != nil {
			return ScrubResult{}, skillErr(err)
		}
		defer skillLease.Close()
	}
	defer func() {
		// What the daemon keeps of the session is rebuilt from the log as it is now.
		if _, err := c.s.sums.rebuild(c.ctx, meta.ID); err == nil {
			c.s.sums.save()
		}
		c.s.roster.touch(meta.ID)
	}()

	out := ScrubResult{Tombstoned: []uint64{}, NoRoom: []uint64{}, Removed: []string{}, StillHeld: []string{}}
	find := needles(p.Secret)
	var seqs []uint64
	calls := map[event.ItemID]event.ModelCall{}
	err = c.s.cfg.Sessions.Walk(c.ctx, meta.ID, 0, func(l sessionlog.Line) error {
		if item := l.Item(); item != nil && holds(item, find) {
			seqs = append(seqs, l.Seq)
		}
		if l.Kind == event.KindModelCall {
			e, err := l.Entry()
			if err == nil {
				if mc, ok := e.Item.Body.(event.ModelCall); ok {
					calls[e.Item.ID] = mc
				}
			}
		}
		return nil
	})
	if err != nil {
		return ScrubResult{}, err
	}

	// Bodies first: a request that held the secret is the one a model answered, so its
	// response may hold it too, in pieces a search wouldn't find.
	// Responses are named before the requests, as a request is what shows its response
	// has to go: a crash between the two leaves the request to show it next time.
	var responses, threads []string
	if dir := c.sessionDir(meta.ID); dir != "" {
		reader := sessionlog.NewRequestReader(dir)
		for _, mc := range calls {
			if mc.BodyRef == "" || strings.HasPrefix(string(mc.BodyRef), "sha256:") {
				continue
			}
			body, err := reader.Get(mc.BodyRef)
			if err != nil || !holds(body, find) {
				continue
			}
			thread, _, _ := strings.Cut(string(mc.BodyRef), "#")
			threads = append(threads, thread)
			if mc.ResponseRef != "" && !strings.HasPrefix(string(mc.ResponseRef), "sha256:") {
				responses = append(responses, string(mc.ResponseRef))
			}
		}
	}
	slices.Sort(responses)
	slices.Sort(threads)
	gone := slices.Concat(responses, threads)

	if len(seqs) > 0 {
		res, err := hold.Tombstone(seqs, "a secret was removed")
		if err != nil {
			return ScrubResult{}, err
		}
		for _, t := range res.Done {
			out.Tombstoned = append(out.Tombstoned, t.Seq)
		}
		out.NoRoom = append(out.NoRoom, res.NoRoom...)
	}

	if dir := c.sessionDir(meta.ID); dir != "" {
		removed, still, err := scrubFiles(dir, gone, find)
		out.Removed, out.StillHeld = append(out.Removed, removed...), append(out.StillHeld, still...)
		if err != nil {
			return out, err
		}
	}

	if b := c.s.cfg.Blobs; b != nil {
		refs, err := b.Refs(meta.ID)
		if err != nil {
			return out, err
		}
		for _, ref := range refs {
			r, err := b.Get(meta.ID, ref)
			if err != nil {
				continue
			}
			found, err := readerHolds(r, find)
			r.Close()
			if err != nil && !errors.Is(err, sessionlog.ErrCorrupt) {
				return out, err
			}
			if found {
				if err := b.Drop(meta.ID, ref); err != nil {
					return out, err
				}
				out.Blobs++
			}
		}
		if out.Blobs > 0 {
			if _, err := b.Collect(c.ctx, 0); err != nil {
				return out, err
			}
		}
	}

	if skillLease != nil {
		n, err := skillLease.Apply()
		if err != nil {
			return out, err
		}
		if n > 0 {
			out.Removed = append(out.Removed, "recorded skill versions")
		}
	}
	found := len(out.Tombstoned)+len(out.NoRoom)+len(out.Removed)+len(out.StillHeld)+out.Blobs > 0
	if found && c.s.cfg.Checkpoints != nil {
		removed, err := c.s.cfg.Checkpoints.RemoveCheckpoints(meta)
		if err != nil {
			return out, err
		}
		out.CheckpointsRemoved = removed
	}
	slices.Sort(out.Tombstoned)
	slices.Sort(out.Removed)
	slices.Sort(out.StillHeld)
	return out, nil
}

// sessionDir is where a session's files are, or "" if this server wasn't told.
func (c *call) sessionDir(id event.SessionID) string {
	if c.s.cfg.SessionFiles == "" {
		return ""
	}
	dir, err := sessionlog.Dir(c.s.cfg.SessionFiles, id)
	if err != nil {
		return ""
	}
	return dir
}

// needles are the ways a secret can be written in what a session keeps: as it is,
// and escaped once or twice for JSON, as a tool's input inside a request body is.
func needles(secret string) [][]byte {
	out := [][]byte{[]byte(secret)}
	add := func(b []byte) {
		if !slices.ContainsFunc(out, func(n []byte) bool { return bytes.Equal(n, b) }) {
			out = append(out, b)
		}
	}
	once, _ := event.Marshal(secret)
	add(once[1 : len(once)-1])
	std, _ := json.Marshal(secret)
	add(std[1 : len(std)-1])
	twice, _ := event.Marshal(string(once[1 : len(once)-1]))
	add(twice[1 : len(twice)-1])
	return out
}

func holds(b []byte, find [][]byte) bool {
	for _, n := range find {
		if bytes.Contains(b, n) {
			return true
		}
	}
	return false
}

// readerHolds looks through r without holding it all, so a big file costs no more
// memory than a window.
func readerHolds(r io.Reader, find [][]byte) (bool, error) {
	longest := 0
	for _, n := range find {
		longest = max(longest, len(n))
	}
	br := bufio.NewReaderSize(r, 1<<20)
	buf := make([]byte, 0, 1<<20+longest)
	chunk := make([]byte, 1<<20)
	for {
		n, err := br.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if holds(buf, find) {
			return true, nil
		}
		if keep := longest - 1; len(buf) > keep {
			buf = append(buf[:0], buf[len(buf)-keep:]...)
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// scrubFiles deletes the named files, and any other file of the session that holds
// the secret and is safe to lose: a request or response body, a task's output, an
// attachment. Any other file that holds it is reported, not touched. The log's own
// files are the tombstones' business, and the checkpoint store goes whole.
func scrubFiles(dir string, named []string, find [][]byte) (removed, still []string, err error) {
	gone := map[string]bool{}
	remove := func(rel string) error {
		if gone[rel] {
			return nil
		}
		if err := os.Remove(filepath.Join(dir, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		sessionlog.CrashPoint("scrub.removed")
		gone[rel] = true
		removed = append(removed, rel)
		return nil
	}
	for _, rel := range named {
		rel = filepath.Clean(rel)
		if !filepath.IsLocal(rel) || isKept(rel) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, rel)); err != nil {
			continue
		}
		if err := remove(rel); err != nil {
			return removed, still, err
		}
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if rel == "log" || rel == "checkpoints" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || gone[rel] || isKept(rel) {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		found, err := readerHolds(f, find)
		f.Close()
		if err != nil || !found {
			return err
		}
		if removable(rel) {
			return remove(rel)
		}
		still = append(still, rel)
		return nil
	})
	if len(removed) > 0 {
		for _, sub := range []string{dir, filepath.Join(dir, "requests")} {
			if f, err := os.Open(sub); err == nil {
				f.Sync()
				f.Close()
			}
		}
	}
	return removed, still, err
}

// isKept are a session's own files, which say what it is and not what it did.
func isKept(rel string) bool {
	switch rel {
	case "meta.json", "lease", "blobs.refs", "blobs.lock":
		return true
	}
	return false
}

// removable says whether a file holds what a session did and can go without the
// session going wrong: a reader of any of these finds it gone and says so.
func removable(rel string) bool {
	top, _, nested := strings.Cut(filepath.ToSlash(rel), "/")
	if nested {
		// A capture's model is told it has gone, as after its retention.
		return top == "requests" || top == "tasks" || top == "attachments" || top == "captures"
	}
	return strings.Contains(rel, ".response.") || strings.Contains(rel, ".request.")
}
