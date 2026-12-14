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

// A process found carrying the mark is stopped, and so is what it has started, down
// the tree, before any of them is killed: one that forks as fast as it can has always
// forked again by the time it is stopped, and its child stays its child only while it
// is stopped. A child that answers unsure is the command's newborn; one in no sandbox,
// one that allows any name and one that has gone are left alone, as is everything
// when what was found no longer carries the mark.
func TestEndFoundStopsWhatTheFoundStartedBeforeKillingAny(t *testing.T) {
	type signal struct {
		pid int
		sig syscall.Signal
	}
	stop := func(pid int) signal { return signal{pid, syscall.SIGSTOP} }
	kill := func(pid int) signal { return signal{pid, syscall.SIGKILL} }
	for _, c := range []struct {
		name      string
		sandboxes map[int]string
		// children says each process's children; late are a process's children only
		// from the second time it is asked, as a fork it was inside finishes.
		children, late map[int][]int
		want           []signal
	}{
		{"gone before it is stopped", map[int]string{10: "refuses"}, map[int][]int{10: {11}}, nil, nil},
		{"a chain", map[int]string{10: "marked", 11: "refuses", 12: "marked"},
			map[int][]int{10: {11}, 11: {12}}, nil,
			[]signal{stop(10), stop(11), stop(12), kill(10), kill(11), kill(12)}},
		{"children not the command's", map[int]string{10: "marked", 11: "none", 12: "any", 13: "gone", 14: "marked"},
			map[int][]int{10: {11, 12, 13, 14}}, nil,
			[]signal{stop(10), stop(14), kill(10), kill(14)}},
		{"a fork that finishes after a pass", map[int]string{10: "marked", 11: "marked", 12: "refuses"},
			map[int][]int{10: {11}}, map[int][]int{11: {12}},
			[]signal{stop(10), stop(11), stop(12), kill(10), kill(11), kill(12)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			oldCheck, oldList := checkSandbox, listChildren
			t.Cleanup(func() { checkSandbox, listChildren = oldCheck, oldList })
			checkSandbox = func(pid int, op string, _ uintptr, name string) int {
				kind := c.sandboxes[pid]
				switch {
				case kind == "gone":
					return -1
				case kind == "none":
					return 0
				case op == "":
					return 1 // sandboxed
				case kind == "refuses":
					return 1
				case kind == "marked" && name != testMark:
					return 1 // refuses the control name
				}
				return 0
			}
			asked := map[int]int{}
			listChildren = func(pid int) []int {
				asked[pid]++
				if asked[pid] > 1 {
					return append(slices.Clone(c.children[pid]), c.late[pid]...)
				}
				return c.children[pid]
			}
			var got []signal
			endFound(10, testMark, testMark+"-control", func(pid int, sig syscall.Signal) { got = append(got, signal{pid, sig}) })
			if !slices.Equal(got, c.want) {
				t.Errorf("sent %v, want %v", got, c.want)
			}
		})
	}
}
