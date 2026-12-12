// Package convo ties a wrapped agent's conversations to the omni sessions that held
// them, so a session that resumes a conversation starts with the taint of every
// earlier session that had it.
//
// A wrapped agent keeps its conversations itself, and resuming one (`claude --resume`,
// `codex resume`) reloads everything an earlier run took in, injected content too.
// Each launch is a new omni session, which would start clean. So each launch writes
// down the conversations it holds, and whether it took in untrusted content while it
// held them, and a launch that resumes one reads that back.
//
// Each conversation is a file of lines, appended to and never rewritten: a session
// tied to it, and a session that was tainted while holding it. A line that can't be
// read counts as a taint, so nothing that goes wrong with the file makes a
// conversation look cleaner than it was. The files live in the daemon's run
// directory, which agents' sandboxes keep them out of.
package convo

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

// maxFile is the most of one conversation's file that is read. Past it, the file
// counts as tainted: nothing a session wrote should come near it.
const maxFile = 4 << 20

// Store is the conversations under one directory.
type Store struct{ dir string }

// Open is the store in dir, which is made when something is first written.
func Open(dir string) *Store { return &Store{dir: dir} }

// line is one fact about a conversation.
type line struct {
	Session string `json:"session"`
	// Event is "tied" or "tainted".
	Event string `json:"event"`
}

const (
	eventTied    = "tied"
	eventTainted = "tainted"
)

// agentName keeps an agent's name a single path element.
var agentName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// path is where agent's conversation conv is kept. The ID is hashed, as it is the
// agent's and could be anything.
func (s *Store) path(agent, conv string) (string, error) {
	if !agentName.MatchString(agent) {
		return "", fmt.Errorf("convo: %q isn't an agent's name", agent)
	}
	if conv == "" {
		return "", errors.New("convo: no conversation")
	}
	sum := sha256.Sum256([]byte(conv))
	return filepath.Join(s.dir, agent, hex.EncodeToString(sum[:])), nil
}

// Tie says session holds agent's conversation conv.
func (s *Store) Tie(agent, conv, session string) error {
	return s.add(agent, conv, line{Session: session, Event: eventTied})
}

// Taint says session took in untrusted content while it held conv.
func (s *Store) Taint(agent, conv, session string) error {
	return s.add(agent, conv, line{Session: session, Event: eventTainted})
}

func (s *Store) add(agent, conv string, l line) error {
	if l.Session == "" {
		return errors.New("convo: no session")
	}
	path, err := s.path(agent, conv)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("convo: %w", err)
	}
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("convo: %w", err)
	}
	// One write of a short line, so two sessions appending at once don't mix theirs.
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("convo: %w", err)
	}
	return nil
}

// Past is what earlier sessions left of a conversation.
type Past struct {
	// Seen says another session held it.
	Seen bool
	// Tainted says another session took in untrusted content while it held it, or
	// that what was written down about it can't be read.
	Tainted bool
}

// Look reads what sessions other than self left of agent's conversation conv. A
// conversation nobody wrote down is the zero Past. An error is a file that is there
// and can't be read, which the caller is to take as tainted.
func (s *Store) Look(agent, conv, self string) (Past, error) {
	path, err := s.path(agent, conv)
	if err != nil {
		return Past{}, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return Past{}, nil
	}
	if err != nil {
		return Past{Seen: true, Tainted: true}, fmt.Errorf("convo: %w", err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() > maxFile {
		return Past{Seen: true, Tainted: true}, fmt.Errorf("convo: %s is over %d bytes or can't be read: %v", path, maxFile, err)
	}
	var p Past
	sc := bufio.NewScanner(io.LimitReader(f, maxFile))
	sc.Buffer(nil, 64<<10)
	for sc.Scan() {
		var l line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil || l.Session == "" {
			// A line cut short by a crash, or anything else: it may have been a taint.
			p.Seen, p.Tainted = true, true
			continue
		}
		if l.Session == self {
			continue
		}
		p.Seen = true
		if l.Event != eventTied {
			p.Tainted = true
		}
	}
	if err := sc.Err(); err != nil {
		return Past{Seen: true, Tainted: true}, fmt.Errorf("convo: %w", err)
	}
	return p, nil
}
