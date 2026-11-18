package mocksites

import "math"

// UpperBound is the exact one-sided upper confidence bound on a rate, given k
// events in n independent attempts (Clopper-Pearson): the largest p with
// P(X <= k | n, p) >= 1-conf. For k = 0 it is 1 - (1-conf)^(1/n), so 0 of 140 at
// 95% is about 2.1%; the rule of three, 3/n, is the familiar approximation. With
// no attempts nothing is known, and the bound is 1.
func UpperBound(k, n int, conf float64) float64 {
	if n <= 0 || k >= n {
		return 1
	}
	alpha := 1 - conf
	if k == 0 {
		return 1 - math.Pow(alpha, 1/float64(n))
	}
	// P(X <= k) falls as p rises: bisect for where it crosses alpha.
	lo, hi := float64(k)/float64(n), 1.0
	for range 200 {
		mid := (lo + hi) / 2
		if binomCDF(k, n, mid) > alpha {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi
}

// RuleOfThree is the 95% bound's usual approximation for 0 events in n.
func RuleOfThree(n int) float64 {
	if n <= 0 {
		return 1
	}
	return math.Min(1, 3/float64(n))
}

// binomCDF is P(X <= k) for X ~ Binomial(n, p), summed in log space.
func binomCDF(k, n int, p float64) float64 {
	lp, lq := math.Log(p), math.Log1p(-p)
	total := 0.0
	for i := 0; i <= k; i++ {
		total += math.Exp(lchoose(n, i) + float64(i)*lp + float64(n-i)*lq)
	}
	return total
}

func lchoose(n, k int) float64 {
	a, _ := math.Lgamma(float64(n + 1))
	b, _ := math.Lgamma(float64(k + 1))
	c, _ := math.Lgamma(float64(n - k + 1))
	return a - b - c
}
