package procmem

import (
	"context"
	"errors"
	"testing"
)

func TestGroupMemoryCountsEachProcessAtItsLargerReading(t *testing.T) {
	savedPS, savedFootprint := psOutput, footprintOf
	t.Cleanup(func() { psOutput, footprintOf = savedPS, savedFootprint })
	psOutput = func(context.Context) ([]byte, error) {
		return []byte("11 7 1024\n12 7 4096\n13 8 8192\n"), nil
	}
	footprintOf = func(pid int) int64 {
		switch pid {
		case 11:
			return 16 << 20
		case 12:
			return 2 << 20
		default:
			t.Fatalf("read footprint for unrelated process %d", pid)
			return 0
		}
	}
	if got, err := GroupRSS(7); err != nil || got != 5<<20 {
		t.Fatalf("RSS = %d, %v; want 5 MiB", got, err)
	}
	if got, err := GroupMemory(7); err != nil || got != 20<<20 {
		t.Fatalf("memory = %d, %v; want 20 MiB", got, err)
	}
	footprintOf = func(int) int64 { return 0 }
	if got, err := GroupMemory(7); err != nil || got != 5<<20 {
		t.Fatalf("memory without footprints = %d, %v; want RSS fallback", got, err)
	}
	if got, err := GroupMemory(99); err != nil || got != 0 {
		t.Fatalf("absent group = %d, %v; want known zero", got, err)
	}
}

func TestPSReadFailuresAreUnknown(t *testing.T) {
	saved := psOutput
	t.Cleanup(func() { psOutput = saved })
	for _, readErr := range []error{errors.New("ps failed"), context.DeadlineExceeded} {
		psOutput = func(context.Context) ([]byte, error) { return nil, readErr }
		for _, read := range []func(int) (int64, error){GroupRSS, GroupMemory} {
			if _, err := read(7); !errors.Is(err, readErr) {
				t.Fatalf("read error = %v, want %v", err, readErr)
			}
		}
	}
}

func TestPSReadHasADeadline(t *testing.T) {
	saved := psOutput
	t.Cleanup(func() { psOutput = saved })
	psOutput = func(ctx context.Context) ([]byte, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("ps read has no deadline")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, err := GroupMemory(7); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("read error = %v, want deadline exceeded", err)
	}
}

func TestInvalidPSReadingsAreUnknown(t *testing.T) {
	saved := psOutput
	t.Cleanup(func() { psOutput = saved })
	for _, out := range []string{"", "11 7", "bad 7 12", "11 bad 12", "11 7 bad", "11 7 -1", "11 7 9223372036854775807"} {
		psOutput = func(context.Context) ([]byte, error) { return []byte(out), nil }
		if _, err := GroupMemory(7); err == nil {
			t.Errorf("reading %q was accepted", out)
		}
	}
}
