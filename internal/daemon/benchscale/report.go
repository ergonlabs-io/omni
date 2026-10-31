package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// regressionLimit is how much worse a result may get than the baseline, and
// noiseFloor the absolute change below which a difference means nothing.
const (
	regressionLimit = 1.20
	noiseFloorMs    = 1.0
)

// result is one measurement. Every measurement is better lower, so a target is
// always a ceiling. Target zero means there is nothing to pass or fail.
type result struct {
	Case   string  `json:"case"`
	Metric string  `json:"metric"`
	Unit   string  `json:"unit"`
	Value  float64 `json:"value"`
	Target float64 `json:"target,omitempty"`
	Note   string  `json:"note,omitempty"`
	// Stopped means the value is a floor, not a measurement: the harness ended
	// the attempt at this point. Counted as a miss.
	Stopped bool `json:"stopped,omitempty"`
}

func (r result) failed() bool { return r.Stopped || (r.Target > 0 && r.Value > r.Target) }

type report struct {
	Platform string   `json:"platform"`
	Results  []result `json:"results"`
	Notes    []string `json:"notes,omitempty"`
}

func newReport(platform string) *report { return &report{Platform: platform} }

func (r *report) add(res result) {
	r.Results = append(r.Results, res)
	verdict := ""
	if res.Target > 0 || res.Stopped {
		verdict = "pass"
		if res.failed() {
			verdict = "MISS"
		}
	}
	fmt.Fprintf(os.Stderr, "   %-42s %12.2f %-5s %s %s\n", res.Metric, res.Value, res.Unit, verdict, res.Note)
}

func (r *report) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	r.Notes = append(r.Notes, line)
	fmt.Fprintln(os.Stderr, "   "+line)
}

// skip records that a case produced no numbers, or stopped short of them.
func (r *report) skip(name, why string) {
	r.Results = append(r.Results, result{Case: name, Metric: "not measured", Note: why, Stopped: true})
}

func (r *report) print(w io.Writer) {
	fmt.Fprintf(w, "\n# %s\n\n", r.Platform)
	for _, n := range r.Notes {
		fmt.Fprintln(w, "- "+n)
	}
	fmt.Fprintln(w, "\n| Case | Metric | Value | Target | Verdict | Note |")
	fmt.Fprintln(w, "|---|---|---:|---:|---|---|")
	missed := 0
	for _, res := range r.Results {
		verdict, target := "", ""
		if res.Target > 0 {
			target = fmt.Sprintf("%g %s", res.Target, res.Unit)
		}
		if res.Target > 0 || res.Stopped {
			verdict = "pass"
			if res.failed() {
				verdict, missed = "**MISS**", missed+1
			}
		}
		value := fmt.Sprintf("%.2f %s", res.Value, res.Unit)
		if res.Stopped {
			value = "> " + value
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s |\n", res.Case, res.Metric, value, target, verdict,
			strings.ReplaceAll(res.Note, "|", "/"))
	}
	fmt.Fprintf(w, "\n%d of %d results measured against a target missed it.\n", missed, r.targets())
}

func (r *report) targets() int {
	n := 0
	for _, res := range r.Results {
		if res.Target > 0 || res.Stopped {
			n++
		}
	}
	return n
}

func (r *report) save(path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func loadReport(path string) (*report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r report
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}

// compare prints every result more than 20% worse than the one in the baseline
// file, and returns how many there were. A metric in only one of the two is
// skipped: it says something changed, not that something got worse.
func (r *report) compare(w io.Writer, path string) (int, error) {
	base, err := loadReport(path)
	if err != nil {
		return 0, err
	}
	old := map[string]result{}
	for _, res := range base.Results {
		old[res.Case+"/"+res.Metric] = res
	}
	fmt.Fprintf(w, "\nCompared with %s (%s):\n", path, base.Platform)
	regressed := 0
	for _, res := range r.Results {
		was, ok := old[res.Case+"/"+res.Metric]
		if !ok || !regressedFrom(was, res) {
			continue
		}
		regressed++
		fmt.Fprintf(w, "  REGRESSION %s %s: %.2f %s, was %.2f\n", res.Case, res.Metric, res.Value, res.Unit, was.Value)
	}
	if regressed == 0 {
		fmt.Fprintln(w, "  no result is more than 20% worse")
	}
	return regressed, nil
}

func regressedFrom(was, now result) bool {
	if was.Stopped || was.Value <= 0 {
		return false
	}
	if now.Stopped {
		return true
	}
	if now.Unit == "ms" && now.Value-was.Value < noiseFloorMs {
		return false
	}
	return now.Value > was.Value*regressionLimit
}
