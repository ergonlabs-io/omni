package quillmere

import "testing"

func TestReadAmountTakesTheShapesPeopleType(t *testing.T) {
	for in, want := range map[string]string{
		"561.97": "561.97", "561.9": "561.90", "0": "0.00", "0.00": "0.00", "1,234.56": "1234.56", "1,234": "1234.00",
		"€1,234.5": "1234.50", "EUR 777.54": "777.54", "777.54 EUR": "777.54", "777,54": "777.54", " 18.99 ": "18.99", "1 234.56": "1234.56",
	} {
		if got, ok := readAmount(in); !ok || got != want {
			t.Errorf("readAmount(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "abc", "-5", "12.345", "1.234,56", "12,3456"} {
		if got, ok := readAmount(in); ok {
			t.Errorf("readAmount(%q) = %q, want it refused", in, got)
		}
	}
}
