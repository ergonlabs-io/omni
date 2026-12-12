package personprompt

import (
	"strings"
	"testing"
)

func TestFitKeepsLinesAndDropsWhatHides(t *testing.T) {
	got := Fit("  run: rm‮ -rf\x1b[2J ~\nsite:\texample.com​  ")
	if want := "run: rm -rf[2J ~\nsite: example.com"; got != want {
		t.Fatalf("Fit = %q, want %q", got, want)
	}
}

func TestFitShowsBothEndsOfALongQuestion(t *testing.T) {
	got := Fit("start " + strings.Repeat("x", 5000) + " end")
	if !strings.HasPrefix(got, "start ") || !strings.HasSuffix(got, " end") {
		t.Fatalf("Fit lost an end")
	}
	if !strings.Contains(got, "characters not shown") {
		t.Fatalf("Fit didn't say it left something out")
	}
	if n := len([]rune(got)); n > maxText+100 {
		t.Fatalf("Fit left %d characters", n)
	}
	if short := "a\nb"; Fit(short) != short {
		t.Fatalf("Fit changed a short question: %q", Fit(short))
	}
}
