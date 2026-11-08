package wilson

import "testing"

func TestMiddle(t *testing.T) {
	got := Wilson(5, 10)
	if got.Low < 0.23 || got.High > 0.77 {
		t.Errorf("%+v", got)
	}
}
