package checkpoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Retention bounds what a store keeps. The latest state always stays, as a revert
// has nothing to work from without one.
type Retention struct {
	MaxAge   time.Duration
	MaxBytes int64
}

// DefaultRetention is what a zero Retention means.
var DefaultRetention = Retention{MaxAge: 30 * 24 * time.Hour, MaxBytes: 2 << 30}

func (r Retention) withDefaults() Retention {
	if r.MaxAge == 0 {
		r.MaxAge = DefaultRetention.MaxAge
	}
	if r.MaxBytes == 0 {
		r.MaxBytes = DefaultRetention.MaxBytes
	}
	return r
}

// Prune lets go of the states past retention and what only they held. It belongs at
// the start of a run: a Store remembers which objects exist, and only this one
// knows they've gone.
func (s *Store) Prune(ctx context.Context) error {
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.load(); err != nil {
		return err
	}
	cutoff := time.Now().Add(-s.opts.Retention.MaxAge).UnixMilli()
	cut := 0
	for cut < len(s.records)-1 && s.records[cut].AtMs < cutoff {
		cut++
	}
	if err := s.cutTo(cut); err != nil {
		return err
	}
	for {
		size, err := s.size()
		if err != nil {
			return err
		}
		if size <= s.opts.Retention.MaxBytes || len(s.records) < 2 {
			break
		}
		if err := s.cutTo(max(1, len(s.records)/4)); err != nil {
			return err
		}
	}
	if len(s.packs) > maxPacks {
		return s.sweep()
	}
	return nil
}

// cutTo drops the states before records[n], and sweeps. The state it leaves oldest
// becomes the base. It never stops inside a turn, so a turn is there whole or not at
// all, and every state left can be named by what comes before it.
func (s *Store) cutTo(n int) error {
	if n == 0 {
		return nil
	}
	for n < len(s.records)-1 && s.records[n].Turn != "" && s.records[n].Turn == s.records[n+1].Turn {
		n++
	}
	oldest := s.records[n]
	oldest.Kind = KindBase
	dir := filepath.Join(s.dir, refsDir)
	for _, r := range s.records[:n] {
		if err := os.Remove(filepath.Join(dir, refName(r.n))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	s.records = s.records[n:]
	if err := s.rewrite(oldest); err != nil {
		return err
	}
	return s.sweep()
}

// rewrite replaces a state's record, keeping its number and its tree.
func (s *Store) rewrite(r Record) error {
	message, err := json.Marshal(r)
	if err != nil {
		return err
	}
	commit, err := s.commit(r, message)
	if err != nil {
		return err
	}
	s.records[0] = r
	return writeAtomic(filepath.Join(s.dir, refsDir, refName(r.n)), []byte(commit.String()+"\n"))
}

// maxPacks is how many packs a store runs up before they're put together. Each is
// an index for a new Store to read, and a state can make one.
const maxPacks = 256

// sweep deletes every object that no state reaches. What's live in a pack goes into a
// new one, since a pack can't lose an object. It runs under the lock, and any temporary
// file left by a process that died goes the same way.
func (s *Store) sweep() error {
	live := map[oid]bool{}
	dir := filepath.Join(s.dir, refsDir)
	for _, r := range s.records {
		raw, err := os.ReadFile(filepath.Join(dir, refName(r.n)))
		if err != nil {
			return err
		}
		commit, err := parseOID(strings.TrimSpace(string(raw)))
		if err != nil {
			return err
		}
		live[commit] = true
		if err := s.mark(r.tree, live); err != nil {
			return err
		}
	}
	old := make([]string, 0, len(s.packs))
	for name := range s.packs {
		old = append(old, name)
	}
	kept := s.objects
	s.objects, s.packs, s.stats = map[oid]location{}, map[string]bool{}, map[string]cached{}
	s.startBatch()
	defer s.dropBatch()
	for o := range live {
		at, packed := kept[o]
		if !packed || at.pack == "" {
			continue
		}
		s.objects[o] = at
		kind, data, err := s.readPacked(at)
		if err != nil {
			return fmt.Errorf("checkpoint: read object %s: %w", o, err)
		}
		delete(s.objects, o)
		if err := s.batch.add(s.packDir(), o, kind, data); err != nil {
			return err
		}
		if s.batch.size > packLimit {
			if err := s.finishBatch(); err != nil {
				return err
			}
			s.startBatch()
		}
	}
	if err := s.finishBatch(); err != nil {
		return err
	}
	for _, name := range old {
		if s.packs[name] {
			continue // the same objects made the same pack
		}
		for _, ext := range []string{".idx", ".pack"} {
			if err := os.Remove(filepath.Join(s.packDir(), name+ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	root := filepath.Join(s.dir, "objects")
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if base := filepath.Base(path); strings.HasPrefix(rel, "pack"+string(filepath.Separator)) {
			if strings.HasPrefix(base, "tmp_") {
				return os.Remove(path)
			}
			return nil
		}
		o, err := parseOID(strings.ReplaceAll(rel, string(filepath.Separator), ""))
		if err != nil || !live[o] {
			return os.Remove(path)
		}
		return nil
	})
}

func (s *Store) mark(tree oid, live map[oid]bool) error {
	if live[tree] {
		return nil
	}
	live[tree] = true
	entries, err := s.readTree(tree)
	if err != nil {
		return err
	}
	for _, n := range entries {
		if n.isDir() {
			if err := s.mark(n.oid, live); err != nil {
				return err
			}
		} else {
			live[n.oid] = true
		}
	}
	return nil
}

func (s *Store) size() (int64, error) {
	var total int64
	err := filepath.WalkDir(filepath.Join(s.dir, "objects"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// Remove deletes a store and all it holds. It is how a secret that got into one is
// got rid of: a tree is shared between states, so there's no taking one file out.
func Remove(dir string) error { return os.RemoveAll(dir) }

// Sweep removes the stores under the sessions directory that nothing has added to
// since cutoff. Prune only runs for a session that runs, and most never do again.
// It stops between stores once ctx ends, and says so.
func Sweep(ctx context.Context, sessions string, dirName string, cutoff time.Time) (removed int, err error) {
	var failed []error
	matches, err := filepath.Glob(filepath.Join(sessions, "*", dirName, refsDir))
	if err != nil {
		return 0, err
	}
	for _, refs := range matches {
		if err := ctx.Err(); err != nil {
			return removed, errors.Join(append(failed, err)...)
		}
		info, err := os.Stat(refs)
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := Remove(filepath.Dir(filepath.Dir(refs))); err != nil {
			failed = append(failed, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(failed...)
}
