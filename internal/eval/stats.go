package eval

import (
	"math"
	"sort"
)

// Level is the confidence level of every interval this package reports.
const Level = 0.95

// zFor95 is the normal quantile for a two-sided 95% interval.
const zFor95 = 1.959963984540054

// Interval is an estimate with its confidence interval.
type Interval struct {
	// N is how many observations it rests on.
	N    int     `json:"n"`
	Mean float64 `json:"mean"`
	Lo   float64 `json:"lo"`
	Hi   float64 `json:"hi"`
	// Defined is false when there are too few observations for an interval: Lo and
	// Hi mean nothing then.
	Defined bool `json:"defined"`
	// SD is the sample standard deviation of what was observed.
	SD float64 `json:"sd"`
	// P is the two-sided p-value of the paired t-test against zero. It is not a
	// measure of how likely the result is to be right, and the report doesn't lean
	// on it.
	P float64 `json:"p"`
	// Detectable is the smallest true difference this many pairs would find 80% of
	// the time at this spread and level. Anything smaller is invisible here.
	Detectable float64 `json:"detectable"`
}

// Excludes says the interval is defined and doesn't contain v.
func (i Interval) Excludes(v float64) bool { return i.Defined && (v < i.Lo || v > i.Hi) }

// Wilson is the Wilson score interval for a proportion of k successes in n trials at
// 95%. It stays inside [0, 1] and is honest at small n, where the usual normal
// interval isn't. n == 0 gives the whole of [0, 1].
func Wilson(k, n int) (lo, hi float64) {
	if n <= 0 {
		return 0, 1
	}
	z := zFor95
	p := float64(k) / float64(n)
	nn := float64(n)
	denom := 1 + z*z/nn
	centre := (p + z*z/(2*nn)) / denom
	half := z * math.Sqrt(p*(1-p)/nn+z*z/(4*nn*nn)) / denom
	return math.Max(0, centre-half), math.Min(1, centre+half)
}

// PairedT is the paired t interval for the mean of diffs, each the variant's
// observation less the baseline's from the same pair. With under two pairs there is
// no spread to go on, and the interval is not Defined.
func PairedT(diffs []float64) Interval {
	n := len(diffs)
	out := Interval{N: n, P: 1}
	if n == 0 {
		return out
	}
	var sum float64
	for _, d := range diffs {
		sum += d
	}
	out.Mean = sum / float64(n)
	out.Lo, out.Hi = out.Mean, out.Mean
	if n < 2 {
		return out
	}
	var ss float64
	for _, d := range diffs {
		ss += (d - out.Mean) * (d - out.Mean)
	}
	out.SD = math.Sqrt(ss / float64(n-1))
	df := n - 1
	se := out.SD / math.Sqrt(float64(n))
	t := TQuantile(0.975, df)
	out.Defined = true
	out.Lo, out.Hi = out.Mean-t*se, out.Mean+t*se
	// Detectable: the true difference at which the test would reject 80% of the time,
	// by the usual large-sample reading with the t quantiles in place of z.
	out.Detectable = (t + TQuantile(0.8, df)) * se
	switch {
	case se == 0 && out.Mean == 0:
		out.P = 1
	case se == 0:
		out.P = 0
	default:
		out.P = 2 * (1 - TCDF(math.Abs(out.Mean/se), df))
	}
	return out
}

// SignTest is the exact two-sided sign test on the pairs that differ: better is how
// many went one way and worse the other. It is McNemar's exact test for yes/no
// results. No differing pairs gives 1.
func SignTest(better, worse int) float64 {
	n := better + worse
	if n == 0 {
		return 1
	}
	k := min(better, worse)
	var tail float64
	for i := 0; i <= k; i++ {
		tail += math.Exp(logChoose(n, i) - float64(n)*math.Ln2)
	}
	return math.Min(1, 2*tail)
}

func logChoose(n, k int) float64 {
	a, _ := math.Lgamma(float64(n + 1))
	b, _ := math.Lgamma(float64(k + 1))
	c, _ := math.Lgamma(float64(n - k + 1))
	return a - b - c
}

// TCDF is the cumulative distribution of Student's t with df degrees of freedom.
func TCDF(t float64, df int) float64 {
	v := float64(df)
	x := v / (v + t*t)
	tail := 0.5 * regIncBeta(v/2, 0.5, x)
	if t > 0 {
		return 1 - tail
	}
	return tail
}

// TQuantile is the p-quantile of Student's t with df degrees of freedom, found by
// bisection on TCDF: exact to far more digits than a report shows.
func TQuantile(p float64, df int) float64 {
	if p == 0.5 {
		return 0
	}
	if p < 0.5 {
		return -TQuantile(1-p, df)
	}
	lo, hi := 0.0, 1.0
	for TCDF(hi, df) < p {
		hi *= 2
		if hi > 1e12 {
			return math.Inf(1)
		}
	}
	for range 200 {
		mid := (lo + hi) / 2
		if TCDF(mid, df) < p {
			lo = mid
		} else {
			hi = mid
		}
	}
	return (lo + hi) / 2
}

// regIncBeta is the regularized incomplete beta function I_x(a, b), by the continued
// fraction of Numerical Recipes.
func regIncBeta(a, b, x float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return 1
	}
	la, _ := math.Lgamma(a + b)
	lb, _ := math.Lgamma(a)
	lc, _ := math.Lgamma(b)
	front := math.Exp(la - lb - lc + a*math.Log(x) + b*math.Log(1-x))
	if x < (a+1)/(a+b+2) {
		return front * betaCF(a, b, x) / a
	}
	return 1 - front*betaCF(b, a, 1-x)/b
}

func betaCF(a, b, x float64) float64 {
	const tiny = 1e-300
	c, d := 1.0, 1-(a+b)*x/(a+1)
	if math.Abs(d) < tiny {
		d = tiny
	}
	d = 1 / d
	h := d
	for m := 1; m <= 500; m++ {
		fm := float64(m)
		aa := fm * (b - fm) * x / ((a + 2*fm - 1) * (a + 2*fm))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		h *= d * c
		aa = -(a + fm) * (a + b + fm) * x / ((a + 2*fm) * (a + 2*fm + 1))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		delta := d * c
		h *= delta
		if math.Abs(delta-1) < 1e-15 {
			break
		}
	}
	return h
}

// mean and median of a list, for the summaries.
func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64(nil), xs...)
	sort.Float64s(c)
	if len(c)%2 == 1 {
		return c[len(c)/2]
	}
	return (c[len(c)/2-1] + c[len(c)/2]) / 2
}
