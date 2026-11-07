package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// fileSink writes JSON Lines to a directory. A file is complete once a newer one
// exists, which is when an organization's own tools may ship it: audit-<day>.<n>.jsonl,
// or audit.<n>.jsonl when files aren't split by day. The directory is 0700 and the
// files 0600, as the trail names the people and the sessions of a machine.
type fileSink struct {
	dir    string
	max    int64
	daily  bool
	now    func() time.Time
	f      *os.File
	w      *bufio.Writer
	prefix string
	n      int
	size   int64
}

func newFileSink(dir string, max int64, daily bool, now func() time.Time) (*fileSink, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// A directory somebody else made keeps its mode: it is theirs to decide.
	probe, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return nil, fmt.Errorf("jsonl_dir isn't writable: %w", err)
	}
	probe.Close()
	os.Remove(probe.Name())
	return &fileSink{dir: dir, max: max, daily: daily, now: now}, nil
}

func (s *fileSink) prefixNow() string {
	if s.daily {
		return "audit-" + s.now().UTC().Format("2006-01-02")
	}
	return "audit"
}

// highest finds the newest file of a prefix, so a restart carries on in it.
func (s *fileSink) highest(prefix string) int {
	entries, _ := os.ReadDir(s.dir)
	best := 0
	for _, e := range entries {
		name := e.Name()
		rest, ok := strings.CutPrefix(name, prefix+".")
		if !ok {
			continue
		}
		num, ok := strings.CutSuffix(rest, ".jsonl")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(num); err == nil && n > best {
			best = n
		}
	}
	return best
}

func (s *fileSink) open(prefix string, n int) error {
	if err := s.close(); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, fmt.Sprintf("%s.%d.jsonl", prefix, n)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	s.f, s.w, s.prefix, s.n, s.size = f, bufio.NewWriter(f), prefix, n, st.Size()
	return nil
}

func (s *fileSink) write(batch []Event) error {
	for _, ev := range batch {
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		line = append(line, '\n')
		prefix := s.prefixNow()
		switch {
		case s.f == nil:
			n := max(s.highest(prefix), 1)
			if err := s.open(prefix, n); err != nil {
				return err
			}
		case prefix != s.prefix:
			if err := s.open(prefix, max(s.highest(prefix), 1)); err != nil {
				return err
			}
		}
		if s.max > 0 && s.size > 0 && s.size+int64(len(line)) > s.max {
			if err := s.open(s.prefix, s.n+1); err != nil {
				return err
			}
		}
		if _, err := s.w.Write(line); err != nil {
			return err
		}
		s.size += int64(len(line))
	}
	// A batch is on disk before the next is taken: a crash loses at most one.
	if err := s.w.Flush(); err != nil {
		return err
	}
	return s.f.Sync()
}

func (s *fileSink) close() error {
	if s.f == nil {
		return nil
	}
	err := s.w.Flush()
	if cerr := s.f.Close(); err == nil {
		err = cerr
	}
	s.f, s.w = nil, nil
	return err
}
