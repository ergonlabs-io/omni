package scriptrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/procmem"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "--hold-memory" {
		var job map[string]any
		if err := json.NewDecoder(os.Stdin).Decode(&job); err != nil {
			os.Exit(2)
		}
		keep := make([]byte, 64<<20)
		for i := range keep {
			keep[i] = byte(i)
		}
		if err := os.WriteFile(os.Args[2], []byte("ready"), 0600); err != nil {
			os.Exit(3)
		}
		// Keep the allocation alive without answering, so the monitor must stop us.
		time.Sleep(time.Hour)
		runtime.KeepAlive(keep)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func memoryHolder(t *testing.T) (*Runner, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	return &Runner{MaxRSS: 32 << 20, Command: func(string) (tools.Command, func(), error) {
		return tools.Command{Argv: []string{exe, "--hold-memory", ready}}, func() {}, nil
	}}, ready
}

func TestRunnerStopsAtPhysicalFootprint(t *testing.T) {
	// The stub alone cannot catch accidentally selecting the RSS-only default.
	if reflect.ValueOf(memoryOf).Pointer() != reflect.ValueOf(procmem.GroupMemory).Pointer() {
		t.Fatal("the runner's default memory reader must include physical footprints")
	}
	saved := memoryOf
	t.Cleanup(func() { memoryOf = saved })
	r, ready := memoryHolder(t)
	const rss, footprint = 8 << 20, 64 << 20
	var pgid, overCapReads int
	memoryOf = func(group int) (int64, error) {
		pgid = group
		if _, err := os.Stat(ready); err != nil {
			return rss, nil
		}
		overCapReads++
		return max(rss, footprint), nil
	}
	out, err := r.Run(context.Background(), Job{Code: "hold memory", Limit: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed() || !strings.Contains(out.Text(""), "needed more than 32 MiB of memory") {
		t.Fatalf("runner was not stopped for memory: %s", out.Text(""))
	}
	if overCapReads != 1 {
		t.Fatalf("read the held footprint %d times, want 1", overCapReads)
	}
	if err := syscall.Kill(pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("runner still exists after memory stop: %v", err)
	}
}

func TestRunnerStopsAfterConsecutiveMemoryReadFailures(t *testing.T) {
	for _, recoverOnce := range []bool{false, true} {
		t.Run(fmt.Sprintf("recover=%t", recoverOnce), func(t *testing.T) {
			r, _ := memoryHolder(t)
			calls, pgid := 0, 0
			readErr := errors.New("ps unavailable")
			r.Memory = func(group int) (int64, error) {
				pgid = group
				calls++
				if recoverOnce && calls == 3 {
					return 0, nil
				}
				return 0, readErr
			}
			_, err := r.Run(context.Background(), Job{Code: "hold memory", Limit: 5 * time.Second})
			if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "memory could not be measured after 3 consecutive attempts") {
				t.Fatalf("expected a memory measurement error, got %v", err)
			}
			want := procmem.MaxReadFailures
			if recoverOnce {
				want += 3
			}
			if calls != want {
				t.Fatalf("read %d times, want %d", calls, want)
			}
			if err := syscall.Kill(pgid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("runner still exists after failed reads: %v", err)
			}
		})
	}
}
