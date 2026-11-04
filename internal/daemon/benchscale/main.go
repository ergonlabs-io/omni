// Command benchscale measures the session log against its scale targets, on the
// disk it runs on, with synthetic data. `make bench-scale` runs it. It isn't part
// of `make check`: the large cases write gigabytes and take many minutes.
//
// Everything it writes goes under one temporary directory, which it removes when
// it finishes, or on ctrl-C. It never looks at a real omni home.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

// spaceFactor is how much free disk a case must leave beyond what it writes, so
// the harness can't be what fills a disk.
const spaceFactor = 1.5

// harness is one run.
type harness struct {
	omni   string // the binary under test
	dir    string // everything this run writes
	scale  float64
	rssCap int64 // bytes a daemon may reach before it is killed
	soak   time.Duration
	report *report
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == childArg {
		runChild(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == pathChildArg {
		runPathChild(os.Args[2:])
		return
	}
	os.Exit(run())
}

func run() int {
	var (
		omni     = flag.String("omni", "bin/omni", "omni binary to run as the daemon")
		parent   = flag.String("dir", "", "directory to work under (default: the system temp directory)")
		scale    = flag.Float64("scale", 1, "multiple of the full size of every case, above 1 to look for limits")
		cases    = flag.String("cases", "", "comma-separated cases to run (default: all)")
		out      = flag.String("out", "", "write results as JSON to this file")
		baseline = flag.String("baseline", "", "flag any result more than 20% worse than this file")
		rssCap   = flag.Int64("rss-cap-mb", 4096, "kill a daemon that grows past this many MB, and report it")
		soak     = flag.Duration("soak", 5*time.Minute, "length of the leak check")
	)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	absOmni, err := filepath.Abs(*omni)
	if err == nil {
		_, err = os.Stat(absOmni)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchscale: %v; run `make build` first\n", err)
		return 1
	}
	dir, err := os.MkdirTemp(*parent, "omni-scale-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "benchscale: %v\n", err)
		return 1
	}
	defer os.RemoveAll(dir)

	h := &harness{
		omni:   absOmni,
		dir:    dir,
		scale:  *scale,
		rssCap: *rssCap << 20,
		soak:   time.Duration(float64(*soak) * min(*scale*4, 1)),
		report: newReport(runtime.GOOS + "/" + runtime.GOARCH),
	}
	h.report.note("data directory %s, %s free", dir, gb(freeSpace(dir)))

	want := map[string]bool{}
	for _, c := range strings.Split(*cases, ",") {
		if c != "" {
			want[c] = true
		}
	}
	for _, c := range allCases {
		if len(want) > 0 && !want[c.name] {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		h.runCase(ctx, c)
	}
	if ctx.Err() != nil {
		h.report.note("interrupted: results are partial")
	}

	h.report.print(os.Stdout)
	if *out != "" {
		if err := h.report.save(*out); err != nil {
			fmt.Fprintf(os.Stderr, "benchscale: %v\n", err)
			return 1
		}
	}
	if *baseline != "" {
		regressed, err := h.report.compare(os.Stdout, *baseline)
		if err != nil {
			fmt.Fprintf(os.Stderr, "benchscale: %v\n", err)
			return 1
		}
		if regressed > 0 {
			return 2
		}
	}
	return 0
}

// scaleCase is one group of measurements. needs is the bytes it writes at full
// size.
type scaleCase struct {
	name  string
	needs int64
	run   func(*harness, context.Context) error
}

var allCases = []scaleCase{
	{"big", 1200 << 20, (*harness).bigSession},
	{"paths", 1300 << 20, (*harness).sessionPaths},
	{"many", 400 << 20, (*harness).manySessions},
	{"active", 2 << 30, (*harness).activeSessions},
	{"subscribers", 1 << 30, (*harness).subscribers},
	{"fds", 1 << 30, (*harness).fileDescriptors},
	{"soak", 1 << 30, (*harness).soakRun},
}

func (h *harness) runCase(ctx context.Context, c scaleCase) {
	needs := int64(float64(c.needs) * h.scale * spaceFactor)
	if free := freeSpace(h.dir); free < needs {
		h.report.note("case %s skipped: needs %s of free disk, have %s", c.name, gb(needs), gb(free))
		h.report.skip(c.name, fmt.Sprintf("needs %s free, have %s", gb(needs), gb(free)))
		return
	}
	dir := filepath.Join(h.dir, c.name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		h.report.note("case %s: %v", c.name, err)
		return
	}
	defer os.RemoveAll(dir)

	start := time.Now()
	fmt.Fprintf(os.Stderr, "== %s\n", c.name)
	h.report.note("case %s starts with load average %s on %d CPUs", c.name, loadAverage(), runtime.NumCPU())
	err := c.run(h, ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		h.report.note("case %s stopped early: %v", c.name, err)
		h.report.skip(c.name, err.Error())
	}
	fmt.Fprintf(os.Stderr, "== %s took %s\n", c.name, time.Since(start).Round(time.Second))
}

func (h *harness) caseDir(name string) string { return filepath.Join(h.dir, name) }

// scaled returns n at this run's scale, and at least floor.
func (h *harness) scaled(n, floor int) int {
	return max(int(float64(n)*h.scale), floor)
}

func freeSpace(path string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

func gb(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/(1<<30)) }

// percentile returns the p-th percentile of samples, which it sorts.
func percentile(samples []float64, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	slices.Sort(samples)
	return samples[min(int(float64(len(samples))*p/100), len(samples)-1)]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
