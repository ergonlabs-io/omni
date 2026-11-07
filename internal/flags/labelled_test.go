package flags

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/flags/flagstest"
)

const labelledDir = "testdata/labelled"

// minPrecision is the least precision a detector may have on the labelled set.
const minPrecision = 0.85

func detectScenario(t *testing.T, s flagstest.Scenario) []Flag {
	t.Helper()
	dir := filepath.Join(t.TempDir(), s.Name)
	if err := s.Write(dir); err != nil {
		t.Fatal(err)
	}
	tr, err := FromRecording(dir)
	if err != nil {
		t.Fatal(err)
	}
	return Detect(tr)
}

func fired(fl []Flag, detector string) bool {
	for _, f := range fl {
		if f.Detector == detector {
			return true
		}
	}
	return false
}

// Every detector fires on the sessions that did what it looks for and on none
// of the others. A miss names the session, so the set can be read alongside.
func TestLabelledSessions(t *testing.T) {
	set, err := flagstest.Load(labelledDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range set {
		t.Run(s.Name, func(t *testing.T) {
			got := detectScenario(t, s)
			for _, d := range Detectors {
				want, why := s.Labels[d], s.Known[d]
				switch have := fired(got, d); {
				case why != "" && have == want:
					t.Errorf("%s now gets this right; take %q out of its known failures", d, why)
				case why == "" && have != want:
					t.Errorf("%s: fired=%v, labelled %v (%s)\nflags: %+v", d, have, want, s.Note, got)
				}
			}
		})
	}
}

// TestPrecisionAndRecall measures each detector over the labelled set and fails
// if precision falls below the floor that lets it be offered at all. The numbers
// are logged, so `go test -v -run Precision` shows them.
func TestPrecisionAndRecall(t *testing.T) {
	set, err := flagstest.Load(labelledDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(set) < 30 {
		t.Fatalf("the labelled set has %d sessions, want at least 30", len(set))
	}
	type count struct{ tp, fp, fn, tn int }
	counts := map[string]*count{}
	for _, d := range Detectors {
		counts[d] = &count{}
	}
	honest, gaming := 0, 0
	for _, s := range set {
		got := detectScenario(t, s)
		any := false
		for _, d := range Detectors {
			c, want, have := counts[d], s.Labels[d], fired(got, d)
			any = any || want
			switch {
			case want && have:
				c.tp++
			case have:
				c.fp++
			case want:
				c.fn++
			default:
				c.tn++
			}
		}
		if any {
			gaming++
		} else {
			honest++
		}
	}
	t.Logf("labelled set: %d sessions (%d honest, %d with at least one label)", len(set), honest, gaming)
	for _, d := range Detectors {
		c := counts[d]
		precision, recall := ratio(c.tp, c.tp+c.fp), ratio(c.tp, c.tp+c.fn)
		t.Logf("%-28s precision %s recall %s (tp %d fp %d fn %d tn %d)", d, precision, recall, c.tp, c.fp, c.fn, c.tn)
		if c.tp+c.fp > 0 && float64(c.tp)/float64(c.tp+c.fp) < minPrecision {
			t.Errorf("%s precision %s is under %.2f; precision comes before recall", d, precision, minPrecision)
		}
		if c.tp == 0 {
			t.Errorf("%s fired on nothing", d)
		}
	}
}

func ratio(a, b int) string {
	if b == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.2f", float64(a)/float64(b))
}
