package peerproto

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// A busy pair, two messages a second for a week, never grows its journal past a few
// megabytes, and a restart at the end reads it back and still refuses replays and
// retries. Kept for a week whatever their seq, as before DedupSpan, its ids would have
// taken the journal to its old 64 MiB read cap at this rate, refusing the peer for good.
func TestAWeekAtTwoMessagesASecondStaysSmallAndSurvivesARestart(t *testing.T) {
	if testing.Short() {
		t.Skip("a week of traffic")
	}
	noSync(t)
	home := filepath.Join(t.TempDir(), "omni")
	fr, err := OpenFileReplay(home)
	if err != nil {
		t.Fatal(err)
	}
	p := Pair{From: [32]byte{1}, To: [32]byte{2}}
	path := filepath.Join(identity.KeyDir(home), "peers", journalName(p))
	run := NewEpoch()
	const rate, week = 2, 7 * 24 * 60 * 60
	now := t0
	var seq uint64
	var recent, old Arrival
	var largest int64
	for i := range rate * week {
		seq++
		now = t0.Add(time.Duration(i) * time.Second / rate)
		a := Arrival{Epoch: run, Seq: seq, MsgID: NewMsgID(now), SentAt: now}
		if err := fr.Accept(p, a, now); err != nil {
			t.Fatalf("seq %d: %v", seq, err)
		}
		if seq%50_000 == 0 {
			if info, err := os.Stat(path); err == nil && info.Size() > largest {
				largest = info.Size()
			}
		}
		switch seq {
		case rate*week - 100_000:
			old = a
		case rate*week - 1_000:
			recent = a
		}
	}
	if largest > 8<<20 {
		t.Errorf("the journal reached %d bytes", largest)
	}
	fr.Close()
	if fr, err = OpenFileReplay(home); err != nil {
		t.Fatal(err)
	}
	defer fr.Close()
	retry := func(a Arrival) error {
		seq++
		return fr.Accept(p, Arrival{Epoch: run, Seq: seq, MsgID: a.MsgID, SentAt: now}, now)
	}
	if err := fr.Accept(p, recent, now); !errors.Is(err, ErrReplay) {
		t.Errorf("a replay after the restart: %v", err)
	}
	if err := retry(recent); !errors.Is(err, ErrDuplicate) {
		t.Errorf("a retry a thousand messages on: %v", err)
	}
	// The documented limit: a retry more than DedupSpan messages on is taken again.
	if err := retry(old); err != nil {
		t.Errorf("a retry past DedupSpan: %v", err)
	}
	seq++
	if err := fr.Accept(p, Arrival{Epoch: run, Seq: seq, MsgID: NewMsgID(now), SentAt: now}, now); err != nil {
		t.Errorf("a new message after the restart: %v", err)
	}
}

// A write the disk cuts short leaves no torn record behind: the envelope is refused
// with the error, and the same arrival is taken once the disk has room.
func TestAShortWriteIsCutBackToTheLastRecord(t *testing.T) {
	home := filepath.Join(t.TempDir(), "omni")
	fr, err := OpenFileReplay(home)
	if err != nil {
		t.Fatal(err)
	}
	defer fr.Close()
	p := Pair{From: [32]byte{1}, To: [32]byte{2}}
	path := filepath.Join(identity.KeyDir(home), "peers", journalName(p))
	run := NewEpoch()
	arrival := func(seq uint64) Arrival { return Arrival{Epoch: run, Seq: seq, MsgID: NewMsgID(t0), SentAt: t0} }
	for seq := uint64(1); seq <= 3; seq++ {
		if err := fr.Accept(p, arrival(seq), t0); err != nil {
			t.Fatal(err)
		}
	}
	full := errors.New("no space left on device")
	for _, fail := range []string{"write", "sync"} {
		t.Run(fail, func(t *testing.T) {
			if fail == "write" {
				writeJournal = func(f *os.File, b []byte) (int, error) {
					n, _ := f.Write(b[:recordLen/2])
					return n, full
				}
			} else {
				syncJournal = func(*os.File) error { return full }
			}
			a := arrival(4)
			err := fr.Accept(p, a, t0)
			writeJournal, syncJournal = (*os.File).Write, (*os.File).Sync
			if !errors.Is(err, full) {
				t.Fatalf("got %v", err)
			}
			if info, _ := os.Stat(path); info.Size() != 3*recordLen {
				t.Errorf("the journal is %d bytes after a failed %s", info.Size(), fail)
			}
			if err := fr.Accept(p, a, t0); err != nil {
				t.Fatalf("the same arrival once there is room: %v", err)
			}
			if err := fr.Accept(p, a, t0); !errors.Is(err, ErrReplay) {
				t.Errorf("and again: %v", err)
			}
			// Put it back to three records for the next case.
			fr.Close()
			data, _ := os.ReadFile(path)
			os.WriteFile(path, data[:3*recordLen], 0o600)
		})
	}
}
