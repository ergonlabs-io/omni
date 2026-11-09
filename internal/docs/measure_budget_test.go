package docs_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
)

// TestMeasureLargePDFsUnderTheBudget has OMNI_MEASURE_SESSIONS sessions (4 if
// unset), each with its own client on one Stage as the daemon has them, read,
// render and cross-check every PDF under OMNI_BIG_PDFS at once, and logs the
// most memory every worker together was seen to hold beside the budget. It
// skips unless OMNI_BIG_PDFS is set: the files are generated outside the
// repository, a few hundred MB.
func TestMeasureLargePDFsUnderTheBudget(t *testing.T) {
	dir := os.Getenv("OMNI_BIG_PDFS")
	if dir == "" {
		t.Skip("set OMNI_BIG_PDFS to a directory of large PDFs to measure memory under the budget")
	}
	sessions := 4
	if n, err := strconv.Atoi(os.Getenv("OMNI_MEASURE_SESSIONS")); err == nil && n > 0 {
		sessions = n
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.pdf"))
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatal("no PDFs")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	stage := docs.NewStage(documentengine.Bundle{}, filepath.Join(home, ".omni"))
	defer stage.Close()
	// OMNI_MEASURE_BUDGET_MIB sets the budget, to see what the same load holds
	// with more room, or with none in effect.
	if n, err := strconv.ParseInt(os.Getenv("OMNI_MEASURE_BUDGET_MIB"), 10, 64); err == nil && n > 0 {
		docs.SetMemoryBudget(stage, n<<20)
	}
	ocr := docs.FindTesseract(exec.LookPath)

	stop := make(chan struct{})
	var peak int64
	var sampled sync.WaitGroup
	sampled.Add(1)
	go func() {
		defer sampled.Done()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				peak = max(peak, descendantsRSS(os.Getpid()))
			}
		}
	}()

	// Each from the first page, as far as the call goes by default or the file
	// does: a read's 100 pages, a render's 30, a cross-check's 12.
	calls := []docs.Request{
		{Op: docs.OpView},
		{Op: docs.OpRead},
		{Op: docs.OpRender, MaxPages: 30},
		{Op: docs.OpCrossCheck},
	}
	var mu sync.Mutex
	var lines []string
	var wg sync.WaitGroup
	start := time.Now()
	for s := range sessions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := docs.New(docs.Options{
				Home: home, OmniHome: filepath.Join(home, ".omni"), Self: self, Stage: stage, OCR: ocr,
				Folders: func() []event.Folder { return []event.Folder{{Path: dir, Access: event.AccessRO}} },
			})
			defer c.Close()
			for _, f := range files {
				for _, req := range calls {
					req.Input = f
					began := time.Now()
					res, err := c.Do(context.Background(), req)
					line := fmt.Sprintf("session %d %-16s %-11s %6.1fs", s, filepath.Base(f), req.Op, time.Since(began).Seconds())
					if err != nil {
						if docs.IsKind(err, docs.Unavailable) {
							line += " unavailable: " + err.Error()
						} else {
							line += " error: " + err.Error()
						}
					} else {
						line += fmt.Sprintf(" peak %4d MiB", res.PeakRSS>>20)
						res.RemoveOutput()
					}
					mu.Lock()
					lines = append(lines, line)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	sampled.Wait()
	for _, l := range lines {
		t.Log(l)
	}
	t.Logf("%d sessions, %d calls in %s; every worker together peaked at %d MiB, against a budget of %d MiB",
		sessions, len(lines), time.Since(start).Round(time.Second), peak>>20, stage.MemoryBudget()>>20)
	if strings.Contains(strings.Join(lines, "\n"), "unavailable") {
		t.Skip("sandbox unavailable")
	}
	if peak > stage.MemoryBudget() {
		t.Errorf("the workers together held %d MiB, over the budget's %d MiB", peak>>20, stage.MemoryBudget()>>20)
	}
}

// descendantsRSS adds up the resident memory of every process under pid, not
// pid itself, as ps reports it.
func descendantsRSS(pid int) int64 {
	out, err := exec.Command("/bin/ps", "-A", "-o", "pid=,ppid=,rss=").Output()
	if err != nil {
		return 0
	}
	type proc struct{ ppid, rss int }
	procs := map[int]proc{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 3 {
			continue
		}
		p, _ := strconv.Atoi(f[0])
		pp, _ := strconv.Atoi(f[1])
		r, _ := strconv.Atoi(f[2])
		procs[p] = proc{pp, r}
	}
	var total int64
	for p, pr := range procs {
		for q := pr.ppid; q > 1; q = procs[q].ppid {
			if q == pid {
				total += int64(procs[p].rss) << 10
				break
			}
			if _, ok := procs[q]; !ok {
				break
			}
		}
	}
	return total
}
