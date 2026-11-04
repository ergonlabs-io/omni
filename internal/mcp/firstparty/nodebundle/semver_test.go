package nodebundle

import "testing"

func TestStableNPMRanges(t *testing.T) {
	for _, c := range []struct {
		version, rangeText string
		want               bool
	}{
		{"2.1.5", "^1.19.9 || ^2.0.5", true}, {"3.0.0", "^1.19.9 || ^2.0.5", false},
		{"0.1.100", "^0.1.80", true}, {"0.2.0", "^0.1.80", false},
		{"0.4.2", "^0", true}, {"1.0.0", "^0", false},
		{"1.32.2", "~1.32.0", true}, {"1.33.0", "~1.32.0", false},
		{"2.2.0", ">= 2.1.2 < 3.0.0", true}, {"3.0.0", ">= 2.1.2 < 3.0.0", false},
		{"4.13.14", "^4 || ^5.0.0-0", true}, {"5.0.0", "^4 || ^5.0.0-0", true},
		{"4.6.7", "^3.25 || ^4.0", true}, {"1.2.3", "1.2.3", true}, {"1.2.4", "1.2.3", false},
	} {
		t.Run(c.version+" "+c.rangeText, func(t *testing.T) {
			got, err := Satisfies(c.version, c.rangeText)
			if err != nil || got != c.want {
				t.Fatalf("got %v,%v; want %v", got, err, c.want)
			}
		})
	}
	for _, text := range []string{"latest", "*", "npm:other@1.0.0", "https://example.test/x", "^01.2.3", ">1.2", "<=1.2", "^1.2.3 || unknown"} {
		if _, err := Satisfies("1.2.3", text); err == nil {
			t.Errorf("unsupported range %q accepted", text)
		}
	}
}
