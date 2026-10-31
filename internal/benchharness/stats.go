package benchharness

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
)

const (
	// bootstrapRounds is enough for a 95% interval's ends to settle.
	bootstrapRounds = 10000
	// MinReplicates is the fewest runs per task a claim can rest on.
	MinReplicates = 5
	zScore95      = 1.959964
)

// Interval is a 95% confidence interval.
type Interval struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

// Wilson is the interval on a proportion of independent trials. It stays sensible
// at 0 of n and n of n, where the usual one collapses to nothing.
func Wilson(passed, n int) Interval {
	if n == 0 {
		return Interval{0, 1}
	}
	p, z, nf := float64(passed)/float64(n), zScore95, float64(n)
	denom := 1 + z*z/nf
	centre := (p + z*z/(2*nf)) / denom
	margin := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / denom
	return Interval{max(0, centre-margin), min(1, centre+margin)}
}

// meanSD is the mean and sample standard deviation.
func meanSD(xs []float64) (mean, sd float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	for _, x := range xs {
		mean += x
	}
	mean /= float64(len(xs))
	if len(xs) < 2 {
		return mean, 0
	}
	for _, x := range xs {
		sd += (x - mean) * (x - mean)
	}
	return mean, math.Sqrt(sd / float64(len(xs)-1))
}

// clusterBootstrap is the interval on a statistic over tasks, resampling tasks and
// then the replicates within each. Runs of one task are not independent, so
// treating them as if they were would claim far more certainty than the data has.
// It's seeded, so a report can be reproduced.
func clusterBootstrap(seed string, tasks [][]float64) Interval {
	var usable [][]float64
	for _, t := range tasks {
		if len(t) > 0 {
			usable = append(usable, t)
		}
	}
	if len(usable) == 0 {
		return Interval{}
	}
	sum := sha256.Sum256([]byte(seed))
	rng := rand.New(rand.NewPCG(binary.BigEndian.Uint64(sum[:8]), binary.BigEndian.Uint64(sum[8:16])))
	means := make([]float64, bootstrapRounds)
	for i := range means {
		var total float64
		for range usable {
			task := usable[rng.IntN(len(usable))]
			var inner float64
			for range task {
				inner += task[rng.IntN(len(task))]
			}
			total += inner / float64(len(task))
		}
		means[i] = total / float64(len(usable))
	}
	slices.Sort(means)
	return Interval{means[bootstrapRounds*25/1000], means[bootstrapRounds*975/1000-1]}
}

// Pair is two harnesses' runs of the same task and replicate.
type Pair struct {
	Task      string
	Replicate int
	A, B      *RunResult
}

// Pairs matches runs up. A replicate only counts if both harnesses scored it, or
// one harness's bad luck with the runner would read as a difference.
func Pairs(runs []*RunResult, a, b string) []Pair {
	type key struct {
		task string
		rep  int
	}
	left := map[key]*RunResult{}
	for _, r := range runs {
		if r.Harness == a && scored(r) {
			left[key{r.Task, r.Replicate}] = r
		}
	}
	var out []Pair
	for _, r := range runs {
		if r.Harness == b && scored(r) {
			if l, ok := left[key{r.Task, r.Replicate}]; ok {
				out = append(out, Pair{r.Task, r.Replicate, l, r})
			}
		}
	}
	slices.SortFunc(out, func(x, y Pair) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Replicate, y.Replicate))
	})
	return out
}

func scored(r *RunResult) bool { return r.Status == StatusPassed || r.Status == StatusFailed }

func passValue(r *RunResult) float64 {
	if r.Status == StatusPassed {
		return 1
	}
	return 0
}
