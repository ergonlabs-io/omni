package eval

import (
	"math"
	"testing"
)

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.IsNaN(got) || math.Abs(got-want) > tol {
		t.Errorf("%s = %.6f, want %.6f ±%g", what, got, want, tol)
	}
}

// Critical values from the standard t table.
func TestTQuantileMatchesTheTable(t *testing.T) {
	for _, c := range []struct {
		p    float64
		df   int
		want float64
	}{
		{0.975, 1, 12.7062}, {0.975, 2, 4.3027}, {0.975, 4, 2.7764}, {0.975, 9, 2.2622},
		{0.975, 29, 2.0452}, {0.975, 120, 1.9799}, {0.95, 4, 2.1318}, {0.8, 4, 0.9410},
		{0.995, 9, 3.2498}, {0.025, 4, -2.7764},
	} {
		near(t, "t quantile", TQuantile(c.p, c.df), c.want, 5e-4)
	}
	near(t, "cdf at 0", TCDF(0, 5), 0.5, 1e-12)
	near(t, "cdf round trip", TCDF(TQuantile(0.9, 7), 7), 0.9, 1e-9)
}

// Wilson intervals worked out by hand from the formula, and the textbook case of
// 8 in 10 (Newcombe 1998: 0.4902 to 0.9433).
func TestWilsonKnownValues(t *testing.T) {
	for _, c := range []struct {
		k, n   int
		lo, hi float64
	}{
		{8, 10, 0.4902, 0.9433},
		{0, 5, 0, 0.4345},
		{5, 5, 0.5655, 1},
		{1, 5, 0.0362, 0.6244},
		{3, 5, 0.2307, 0.8824},
		{50, 100, 0.4038, 0.5962},
	} {
		lo, hi := Wilson(c.k, c.n)
		near(t, "lo", lo, c.lo, 6e-4)
		near(t, "hi", hi, c.hi, 6e-4)
	}
	if lo, hi := Wilson(0, 0); lo != 0 || hi != 1 {
		t.Errorf("no trials: %v %v", lo, hi)
	}
}

// Five pairs: mean 2, sd sqrt(2.5), se sqrt(0.5); t(4) = 2.7764, so 2 ± 1.9631.
func TestPairedTKnownValues(t *testing.T) {
	got := PairedT([]float64{0, 1, 2, 3, 4})
	near(t, "mean", got.Mean, 2, 1e-12)
	near(t, "sd", got.SD, math.Sqrt(2.5), 1e-12)
	near(t, "lo", got.Lo, 2-2.7764*math.Sqrt(0.5), 2e-3)
	near(t, "hi", got.Hi, 2+2.7764*math.Sqrt(0.5), 2e-3)
	// t = 2/sqrt(.5) = 2.8284 on 4 df gives p = 0.0474.
	near(t, "p", got.P, 0.0474, 1e-3)
	// (t_.975 + t_.8) * se = (2.7764 + 0.9410) * 0.70711.
	near(t, "detectable", got.Detectable, (2.7764+0.9410)*math.Sqrt(0.5), 3e-3)
	if !got.Defined || !got.Excludes(0) || got.Excludes(2) {
		t.Errorf("%+v", got)
	}

	// Symmetric noise around nothing: the interval has to contain zero.
	none := PairedT([]float64{-1, 1, -1, 1, 0})
	if none.Excludes(0) {
		t.Errorf("no difference found a difference: %+v", none)
	}
}

func TestPairedTWithTooLittle(t *testing.T) {
	if got := PairedT(nil); got.Defined || got.N != 0 {
		t.Errorf("%+v", got)
	}
	one := PairedT([]float64{3})
	if one.Defined || one.Mean != 3 || one.Excludes(0) {
		t.Errorf("%+v", one)
	}
	// No spread at all is a certainty the data can't honestly give: it is reported
	// as what it is, and the report says so.
	same := PairedT([]float64{2, 2, 2, 2, 2})
	if !same.Defined || same.SD != 0 || same.Lo != 2 || same.Hi != 2 || same.P != 0 {
		t.Errorf("%+v", same)
	}
}

func TestSignTest(t *testing.T) {
	near(t, "none", SignTest(0, 0), 1, 0)
	near(t, "5-0", SignTest(5, 0), 0.0625, 1e-12)
	near(t, "4-1", SignTest(4, 1), 0.375, 1e-12)
	near(t, "3-3", SignTest(3, 3), 1, 1e-12)
	near(t, "9-1", SignTest(9, 1), 0.021484375, 1e-12)
}
