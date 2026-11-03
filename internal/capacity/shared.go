package capacity

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Shared is an account's slots as every process on the machine sees them: one lock
// file per slot, in a directory of the account's own. Holding the file's lock is
// holding the slot, so a slot is counted whichever process takes it, the daemon for
// a native session or a launch process for a wrapped one, and nothing has to be
// running to keep count. The kernel drops a lock when its process dies, so a crash
// can't leak a slot.
//
// Anything that goes wrong with the files leaves the slot untaken but the request
// let through: sharing is worth less than the request.
type Shared struct {
	dir   string
	pause string

	mu    sync.Mutex
	files []*os.File // by slot, opened as they're first needed
	held  []bool     // the slots this process holds
}

// OpenShared returns the account's slots under root, made the first time a slot is
// asked for. One process needs only one per account: a second sees this one's slots
// as another process's, which is safe but takes a file each.
func OpenShared(root, account string) *Shared {
	name := fileName(account)
	return &Shared{dir: filepath.Join(root, name), pause: filepath.Join(root, name+".pause")}
}

// fileName keeps an account's name to what's safe in a path. An account is a family
// or a backend from config, so it is usually left alone.
func fileName(account string) string {
	if account != "" && !strings.ContainsFunc(account, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	}) {
		return account
	}
	return "x" + hex.EncodeToString([]byte(account))
}

// take holds one of the first limit slots, if any is free, and says which. It
// never waits. A slot it can't use because of the files is reported as free, with
// -1, so the caller goes ahead holding nothing.
func (s *Shared) take(limit int) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.files) < limit {
		s.files = append(s.files, make([]*os.File, limit-len(s.files))...)
		s.held = append(s.held, make([]bool, limit-len(s.held))...)
	}
	for i := range limit {
		if s.held[i] {
			continue
		}
		f := s.files[i]
		if f == nil {
			var err error
			if f, err = s.open(i); err != nil {
				return -1, true
			}
			s.files[i] = f
		}
		switch err := tryLock(f); {
		case err == nil:
			s.held[i] = true
			return i, true
		case !lockedElsewhere(err):
			return -1, true
		}
	}
	return 0, false
}

func (s *Shared) open(i int) (*os.File, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(s.dir, strconv.Itoa(i)), os.O_RDWR|os.O_CREATE, 0o600)
}

// give hands back a slot take returned. -1 is no slot.
func (s *Shared) give(i int) {
	if i < 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = unlock(s.files[i])
	s.held[i] = false
}

// Pause says the account is limited until a time, for every process. Pauses
// overlap and the latest end wins: one ending sooner than the one on file is left
// out. Two processes writing at once can still leave the sooner, which costs a
// shorter pause and nothing worse.
func (s *Shared) Pause(until time.Time) {
	if !until.After(s.PausedUntil()) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.pause), 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.pause), ".pause-*")
	if err != nil {
		return
	}
	_, err = tmp.WriteString(strconv.FormatInt(until.UnixNano(), 10))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.pause)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
}

// PausedUntil is when the latest pause any process asked for ends. The zero time
// is no pause, or none that can be read.
func (s *Shared) PausedUntil() time.Time {
	b, err := os.ReadFile(s.pause)
	if err != nil {
		return time.Time{}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, n)
}
