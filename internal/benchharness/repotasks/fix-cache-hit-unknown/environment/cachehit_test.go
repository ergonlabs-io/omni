package cachehit

import "testing"

func TestHalf(t *testing.T) {
	a, b := int64(50), int64(50)
	if got := CacheHit(Tokens{Uncached: &a, CacheRead: &b}); got == nil || *got != 0.5 {
		t.Errorf("%v", got)
	}
}
