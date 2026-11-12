package procmem

import (
	"bytes"
	"context"
	"os/exec"
	"strconv"
	"time"
)

// GroupRSS adds up the resident memory of every process in a group, as ps
// reports it. macOS has no /proc, and the daemon runs ps outside any sandbox.
func GroupRSS(pgid int) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pgid=,rss=").Output()
	if err != nil {
		return 0
	}
	var total int64
	for _, line := range bytes.Split(out, []byte("\n")) {
		f := bytes.Fields(line)
		if len(f) != 2 {
			continue
		}
		if g, _ := strconv.Atoi(string(f[0])); g != pgid {
			continue
		}
		kib, _ := strconv.ParseInt(string(f[1]), 10, 64)
		total += kib << 10
	}
	return total
}
