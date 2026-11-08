// Package wilson holds a confidence interval for a proportion.
package wilson

import "math"

// Interval is a 95% confidence interval.
type Interval struct {
	Low  float64
	High float64
}

// Wilson is the interval on a proportion of independent trials. It stays sensible
// at 0 of n and n of n, where the usual one collapses to nothing.
func Wilson(passed, n int) Interval {
	p, z, nf := float64(passed)/float64(n), 1.959964, float64(n)
	denom := 1 + z*z/nf
	centre := (p + z*z/(2*nf)) / denom
	margin := z * math.Sqrt(p*(1-p)/nf) / denom
	return Interval{centre - margin, centre + margin}
}
