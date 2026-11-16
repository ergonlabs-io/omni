package breaker

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// DayOf is the calendar day a moment fell on, in the moment's own location, which is
// the person's local time for anything from time.Now. A day starts at local midnight,
// and a call counts towards the day it ended on, when its cost could first be known.
func DayOf(at time.Time) string { return at.Format(time.DateOnly) }

// keepDays is how many days' files a day ledger keeps.
const keepDays = 31

// Entry is one model call's spending, as a day ledger keeps it.
type Entry struct {
	// Peer is the pinned key of the peer whose wake made the call, or that started a
	// wake, for an entry of KindWake.
	Peer string `json:"peer,omitempty"`

	At      time.Time `json:"-"`
	AtMs    int64     `json:"at"`
	Session string    `json:"session"`
	Kind    string    `json:"kind"`
	ledger.Spend
}

// Day is what every session on this machine spent, a file a day, which any process
// can add to and read. Each line is one call, written in one append, so writers in
// many processes never interleave. Native sessions' calls are added by the daemon
// and wrapped agents' by their proxies, so each call is in it once.
type Day struct {
	dir string
	mu  sync.Mutex
	// What has been read of the current day's file, to read only what is new.
	file   string
	off    int64
	byKind map[string]ledger.Spend
	byPeer map[string]PeerDay
	pruned string
}

// OpenDay is the day ledger kept in dir, which is made when first written to.
func OpenDay(dir string) *Day { return &Day{dir: dir} }

// Add adds a call to the day it ended on.
func (d *Day) Add(e Entry) error {
	e.AtMs = e.At.UnixMilli()
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	day := DayOf(e.At)
	f, err := os.OpenFile(filepath.Join(d.dir, day+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	d.prune(e.At)
	return nil
}

// prune drops files more than keepDays old, once a day.
func (d *Day) prune(now time.Time) {
	day := DayOf(now)
	d.mu.Lock()
	done := d.pruned == day
	d.pruned = day
	d.mu.Unlock()
	if done {
		return
	}
	oldest := DayOf(now.AddDate(0, 0, -keepDays))
	entries, _ := os.ReadDir(d.dir)
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".jsonl")
		if ok && len(name) == len(time.DateOnly) && name < oldest {
			_ = os.Remove(filepath.Join(d.dir, e.Name()))
		}
	}
}

// Today is what sessions of a kind have spent on now's day, or every kind for "".
func (d *Day) Today(now time.Time, kind string) (ledger.Spend, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	name := DayOf(now) + ".jsonl"
	if name != d.file {
		d.file, d.off, d.byKind, d.byPeer = name, 0, map[string]ledger.Spend{}, map[string]PeerDay{}
	}
	if err := d.catchUp(); err != nil {
		return ledger.Spend{}, err
	}
	if kind != "" {
		return d.byKind[kind], nil
	}
	var all ledger.Spend
	for _, s := range d.byKind {
		all.Add(s)
	}
	return all, nil
}

// catchUp reads the lines added since the last read. A line still being written is
// left for the next read; one that can't be decoded is skipped, as no writer makes
// one.
func (d *Day) catchUp() error {
	f, err := os.Open(filepath.Join(d.dir, d.file))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(d.off, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		d.off += int64(len(line))
		var e Entry
		if json.Unmarshal(bytes.TrimSpace(line), &e) != nil {
			continue
		}
		s := d.byKind[e.Kind]
		s.Add(e.Spend)
		d.byKind[e.Kind] = s
		if e.Peer != "" {
			p := d.byPeer[e.Peer]
			if e.Kind == KindWake {
				p.Wakes++
			}
			p.Spend.Add(e.Spend)
			d.byPeer[e.Peer] = p
		}
	}
}

// KindWake is an entry that a peer's wake started, with no spending of its own: the
// wake's model calls are entries of their session's kind, with the same Peer.
const KindWake = "wake"

// PeerDay is what a peer's wakes used on a day: how many started, and what their
// model calls spent.
type PeerDay struct {
	Wakes int
	ledger.Spend
}

// PeerToday is what the peer pinned to key has used on now's day.
func (d *Day) PeerToday(now time.Time, key string) (PeerDay, error) {
	if _, err := d.Today(now, ""); err != nil {
		return PeerDay{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.byPeer[key], nil
}
