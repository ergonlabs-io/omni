//go:build unix

package testenv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// CheckLog reads a session's log straight from its files and fails the test if
// anything is wrong with it, then returns its entries. Call it once nothing is
// writing the session, or the last line can be one on its way in.
//
// A process killed with SIGKILL has had every write it made reach the file whole,
// since that is the kernel's work and not the process's. So nothing recovery would
// forgive is forgiven here:
//   - every segment ends in a newline, and every line in it decodes, belongs to
//     this session, and has the seq after the one before it, from 1;
//   - recovery cut nothing (no .torn file);
//   - no item is there twice: an ID comes again only as an update, with a body
//     it hasn't had before;
//   - the store reads the same entries, so a reader sees what is on disk.
func (e *Env) CheckLog(id event.SessionID) []event.Entry {
	e.t.Helper()
	dir := filepath.Join(e.Home, "sessions", string(id))
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(d.Name(), ".torn") {
			bad("recovery cut a torn tail: %s", path)
		}
		return nil
	})

	segs, err := filepath.Glob(filepath.Join(dir, "log", "*.seg"))
	if err != nil || len(segs) == 0 {
		e.t.Fatalf("%s: no segments (%v)", id, err)
	}
	slices.Sort(segs)
	var entries []event.Entry
	for _, seg := range segs {
		b, err := os.ReadFile(seg)
		if err != nil {
			e.t.Fatal(err)
		}
		if len(b) > 0 && b[len(b)-1] != '\n' {
			bad("%s ends mid-line", filepath.Base(seg))
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(nil, 64<<20)
		for n := 1; sc.Scan(); n++ {
			var entry event.Entry
			if err := json.Unmarshal(sc.Bytes(), &entry); err != nil {
				bad("%s line %d: %v", filepath.Base(seg), n, err)
				continue
			}
			entries = append(entries, entry)
		}
		if err := sc.Err(); err != nil {
			bad("%s: %v", filepath.Base(seg), err)
		}
	}

	bodies := map[event.ItemID][]string{}
	for i, entry := range entries {
		if entry.Seq != uint64(i+1) {
			bad("entry %d has seq %d", i, entry.Seq)
		}
		if entry.SessionID != id {
			bad("seq %d is session %q's", entry.Seq, entry.SessionID)
		}
		body, err := json.Marshal(entry.Item.Body)
		if err != nil {
			bad("seq %d: %v", entry.Seq, err)
			continue
		}
		if slices.Contains(bodies[entry.Item.ID], string(body)) {
			bad("seq %d repeats item %s", entry.Seq, entry.Item.ID)
		}
		bodies[entry.Item.ID] = append(bodies[entry.Item.ID], string(body))
	}

	peeked, err := sessionlog.NewStore(filepath.Join(e.Home, "sessions")).Peek(context.Background(), id, 0)
	if err != nil {
		bad("the store can't read it: %v", err)
	} else if len(peeked) != len(entries) {
		bad("the store reads %d entries of %d", len(peeked), len(entries))
	}

	if len(problems) > 0 {
		e.t.Fatalf("session %s's log:\n  %s", id, strings.Join(problems, "\n  "))
	}
	return entries
}

// Of returns the entries of one kind, with an update counted once, as its last.
func Of(entries []event.Entry, kind event.Kind) []event.Entry {
	var out []event.Entry
	at := map[event.ItemID]int{}
	for _, entry := range entries {
		if entry.Item.Body.ItemKind() != kind {
			continue
		}
		if i, ok := at[entry.Item.ID]; ok {
			out[i] = entry
			continue
		}
		at[entry.Item.ID] = len(out)
		out = append(out, entry)
	}
	return out
}

// Notices returns the codes of a log's notices, in order.
func Notices(entries []event.Entry) []string {
	var out []string
	for _, entry := range entries {
		if n, ok := entry.Item.Body.(event.Notice); ok {
			out = append(out, n.Code)
		}
	}
	return out
}

// ModelCalls is how many model calls the session's log holds so far.
func (e *Env) ModelCalls(id event.SessionID) int {
	e.t.Helper()
	entries, err := sessionlog.NewStore(filepath.Join(e.Home, "sessions")).Peek(context.Background(), id, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	return len(Of(entries, event.KindModelCall))
}

// Head is the last seq in a session's log, as a reader sees it now.
func (e *Env) Head(id event.SessionID) uint64 {
	e.t.Helper()
	entries, err := sessionlog.NewStore(filepath.Join(e.Home, "sessions")).Peek(context.Background(), id, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	if len(entries) == 0 {
		return 0
	}
	return entries[len(entries)-1].Seq
}
