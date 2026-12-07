package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/procmem"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestMemoryCapUsesPhysicalFootprint(t *testing.T) {
	if reflect.ValueOf(memoryOf).Pointer() != reflect.ValueOf(procmem.GroupMemory).Pointer() {
		t.Fatal("the memory cap must include physical footprints")
	}
}

func TestWorkerStopsAfterConsecutiveMemoryReadFailures(t *testing.T) {
	saved := memoryOf
	t.Cleanup(func() { memoryOf = saved })
	calls := 0
	memoryOf = func(int) (int64, error) {
		calls++
		// A successful sample must reset the count, even when it reads zero.
		if calls == 3 {
			return 0, nil
		}
		return 0, errors.New("ps unavailable")
	}
	_, _, err := new(Client).exec(context.Background(), tools.Command{Argv: []string{"/bin/sleep", "30"}}, nil, limits{timeout: 5 * time.Second, maxRSS: 32 << 20})
	if !IsKind(err, Failed) || !strings.Contains(err.Error(), "memory could not be measured after 3 consecutive attempts") {
		t.Fatalf("expected a memory measurement failure, got %v", err)
	}
	if calls != 6 {
		t.Fatalf("read %d times, want 6 with a reset after the third sample", calls)
	}
}
