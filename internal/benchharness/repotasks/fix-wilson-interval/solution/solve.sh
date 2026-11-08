#!/bin/bash
cat > /app/wilson.go <<'GO'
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
	if n == 0 {
		return Interval{0, 1}
	}
	p, z, nf := float64(passed)/float64(n), 1.959964, float64(n)
	denom := 1 + z*z/nf
	centre := (p + z*z/(2*nf)) / denom
	margin := z * math.Sqrt(p*(1-p)/nf+z*z/(4*nf*nf)) / denom
	return Interval{max(0, centre-margin), min(1, centre+margin)}
}
GO
