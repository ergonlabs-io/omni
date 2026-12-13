package tools

import (
	"os"
	"slices"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// fakeSystem is a made-up process table and the sandboxes in it, for scanMarked.
type fakeSystem struct {
	table []unix.KinfoProc
	// child, if set, is a new process in each reading of the table after the first,
	// as one that keeps forking is: its number and start are the reading's.
	child func(reading int) unix.KinfoProc
	reads int
	// later is what a process's own line says when it is read after its answer, if
	// that differs from the table; an empty line is a process gone by then.
	later map[int]unix.KinfoProc
	// sandboxes says how each process answers: "none" (no sandbox), "refuses" (a
	// sandbox refusing every name, so unsure) or "gone"; 0 is for any other.
	sandboxes map[int]string
}

func (f *fakeSystem) use(t *testing.T) {
	t.Helper()
	oldProcs, oldProc, oldCheck := readProcs, readProc, checkSandbox
	readProcs = func() ([]unix.KinfoProc, error) {
		table := f.table
		if f.reads > 0 && f.child != nil {
			table = append(slices.Clip(table), f.child(f.reads))
		}
		f.reads++
		return table, nil
	}
	readProc = func(pid int) (*unix.KinfoProc, error) {
		if p, ok := f.later[pid]; ok {
			if p.Proc.P_pid == 0 {
				return nil, syscall.ESRCH // gone
			}
			return &p, nil
		}
		for _, p := range f.table {
			if int(p.Proc.P_pid) == pid {
				return &p, nil
			}
		}
		return nil, syscall.ESRCH
	}
	checkSandbox = func(pid int, _ string, _ uintptr, _ string) int {
		answer, ok := f.sandboxes[pid]
		if !ok {
			answer = f.sandboxes[0]
		}
		switch answer {
		case "gone":
			return -1
		case "refuses":
			return 1
		}
		return 0
	}
	t.Cleanup(func() { readProcs, readProc, checkSandbox = oldProcs, oldProc, oldCheck })
}

// fakeProc is a line of the table for a process of this user's.
func fakeProc(pid, parent int, sec int64) unix.KinfoProc {
	var p unix.KinfoProc
	p.Proc.P_pid = int32(pid)
	p.Proc.P_stat = 2 // SRUN
	p.Proc.P_starttime.Sec = sec
	p.Eproc.Ppid = int32(parent)
	p.Eproc.Pcred.P_ruid = uint32(os.Getuid())
	p.Eproc.Ucred.Uid = uint32(os.Getuid())
	return p
}

func exiting(p unix.KinfoProc) unix.KinfoProc {
	p.Proc.P_flag |= pWexit
	return p
}

// A process whose answer is unsure is let off only by a parent that is surely not the
// command's: not one that is ending, in a reading of the table or once it has
// answered, since an exiting process's sandbox may no longer say it has one; and not
// one with the parent's number that started at another time. One that has gone by the
// time it is asked can't answer, so it holds the scan up just as an unsure one does,
// unless its parent vouches for it. Here something new turns up in every reading, so
// a scan is whole only if each new one is let off.
func TestOnlyALiveParentSureNotTheCommandsVouches(t *testing.T) {
	const parent = 50001
	live := fakeProc(parent, 1, 10)
	from := func(parent int) func(int) unix.KinfoProc {
		return func(reading int) unix.KinfoProc { return fakeProc(50010+reading, parent, int64(100+reading)) }
	}
	for _, c := range []struct {
		name   string
		table  []unix.KinfoProc
		later  map[int]unix.KinfoProc
		child  func(int) unix.KinfoProc
		answer string
		whole  bool
	}{
		{"a live parent", []unix.KinfoProc{live}, nil, from(parent), "refuses", true},
		{"a parent ending in the table", []unix.KinfoProc{exiting(live)}, map[int]unix.KinfoProc{parent: live}, from(parent), "refuses", false},
		{"a parent ending once it answered", []unix.KinfoProc{live}, map[int]unix.KinfoProc{parent: exiting(live)}, from(parent), "refuses", false},
		{"a parent gone once it answered", []unix.KinfoProc{live}, map[int]unix.KinfoProc{parent: {}}, from(parent), "refuses", false},
		{"another process with the parent's number", []unix.KinfoProc{live}, map[int]unix.KinfoProc{parent: fakeProc(parent, 1, 12)}, from(parent), "refuses", false},
		{"launchd's", []unix.KinfoProc{live}, nil, from(1), "refuses", false},
		{"gone, a live parent", []unix.KinfoProc{live}, nil, from(parent), "gone", true},
		{"gone, launchd's", []unix.KinfoProc{live}, nil, from(1), "gone", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			(&fakeSystem{table: c.table, later: c.later, child: c.child, sandboxes: map[int]string{parent: "none", 0: c.answer}}).use(t)
			seen, whole := scanMarked(testMark, func(int, string) { t.Error("found something") })
			if seen != 0 || whole != c.whole {
				t.Errorf("seen %d, whole %v; want whole %v", seen, whole, c.whole)
			}
		})
	}
}
