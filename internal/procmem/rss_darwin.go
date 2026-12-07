package procmem

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"time"
)

// GroupRSS adds up the resident memory of every process in a group, as ps
// reports it. macOS has no /proc, and the daemon runs ps outside any sandbox.
func GroupRSS(pgid int) (int64, error) { return groupUsage(pgid, nil) }

var psOutput = func(ctx context.Context) ([]byte, error) {
	return exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pid=,pgid=,rss=").Output()
}

func groupUsage(pgid int, footprint func(int) int64) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := psOutput(ctx)
	if err != nil {
		return 0, fmt.Errorf("read process memory with ps: %w", err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return 0, fmt.Errorf("ps returned no process memory readings")
	}
	var total int64
	for _, line := range bytes.Split(out, []byte("\n")) {
		f := bytes.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 3 {
			return 0, fmt.Errorf("ps returned an invalid process memory reading")
		}
		pid, pidErr := strconv.Atoi(string(f[0]))
		group, groupErr := strconv.Atoi(string(f[1]))
		kib, rssErr := strconv.ParseInt(string(f[2]), 10, 64)
		if pidErr != nil || groupErr != nil || rssErr != nil || kib < 0 || kib > (1<<63-1)>>10 {
			return 0, fmt.Errorf("ps returned an invalid process memory reading")
		}
		if group != pgid {
			continue
		}
		held := kib << 10
		if footprint != nil {
			held = max(held, footprint(pid))
		}
		total += held
	}
	return total, nil
}
