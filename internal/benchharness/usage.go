package benchharness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// usageSettle is how long a call's row may take to land after the run ends.
const usageSettle = 3 * time.Second

// waitUsage reads a run's rows from the recorder. A row is written when its
// response finishes, which can be just after the harness has already moved on.
func waitUsage(path string) (Usage, error) {
	var last int
	deadline := time.Now().Add(usageSettle)
	for {
		rows, err := readRows(path)
		if err != nil {
			return Usage{}, err
		}
		if len(rows) == last && (len(rows) > 0 || time.Now().After(deadline)) {
			return Summarize(rows), nil
		}
		if time.Now().After(deadline) {
			return Summarize(rows), nil
		}
		last = len(rows)
		time.Sleep(200 * time.Millisecond)
	}
}

func readRows(path string) ([]ledger.Row, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []ledger.Row
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var row ledger.Row
		if json.Unmarshal(sc.Bytes(), &row) == nil {
			rows = append(rows, row)
		}
	}
	return rows, sc.Err()
}

func addTo(sum **int64, n *int64) {
	if n == nil {
		return
	}
	if *sum == nil {
		*sum = new(int64)
	}
	**sum += *n
}

// Summarize adds up a run's rows. A class no call reported stays unknown, and a
// run's cost is unknown unless every call that used tokens had a price.
func Summarize(rows []ledger.Row) Usage {
	var u Usage
	for _, r := range rows {
		u.Calls++
		if r.Status == 0 || r.Status >= 400 {
			u.FailedCalls++
		}
		if len(r.Flags) > 0 && r.Status < 400 {
			u.FlaggedCalls++
		}
		t := &u.Tokens
		addTo(&t.Uncached, r.Uncached)
		addTo(&t.CacheWrite, r.CacheWrite)
		addTo(&t.CacheRead, r.CacheRead)
		addTo(&t.Output, r.Output)
	}
	u.CacheHit = cacheHit(u.Tokens)
	cost := ledger.DefaultPrices().Session(rows)
	u.Unpriced = cost.Unpriced + cost.Partial
	if cost.Exact() {
		total := cost.Effective
		u.Cost = &total
	}
	return u
}

// cacheHit is the share of input served from the cache. A backend that reports
// no cache classes has an unknown rate, not a rate of zero.
func cacheHit(t ledger.Tokens) *float64 {
	if t.CacheRead == nil && t.CacheWrite == nil {
		return nil
	}
	var read, write, fresh int64
	if t.CacheRead != nil {
		read = *t.CacheRead
	}
	if t.CacheWrite != nil {
		write = *t.CacheWrite
	}
	if t.Uncached != nil {
		fresh = *t.Uncached
	}
	total := read + write + fresh
	if total == 0 {
		return nil
	}
	rate := float64(read) / float64(total)
	return &rate
}
