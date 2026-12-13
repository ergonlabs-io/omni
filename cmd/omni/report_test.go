package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

var updateReport = flag.Bool("update-report", false, "rewrite report golden files")

func reportFixtureHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join("testdata", "report", "recordings")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		target := filepath.Join(home, "sessions", rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return home
}

type reportFile struct {
	Content string
	Mode    fs.FileMode
	ModTime time.Time
}

func reportSnapshot(t *testing.T, root string) map[string]reportFile {
	t.Helper()
	out := map[string]reportFile{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var b []byte
		if !d.IsDir() {
			b, err = os.ReadFile(path)
		}
		out[path] = reportFile{string(b), info.Mode(), info.ModTime()}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReportGolden(t *testing.T) {
	home := reportFixtureHome(t)
	t.Setenv(config.HomeEnvVar, home)
	before := reportSnapshot(t, home)
	for _, tt := range []struct {
		name string
		args []string
		now  string
	}{
		{"window", nil, "2026-11-05T00:00:00Z"},
		{"window-json", []string{"--json"}, "2026-11-05T00:00:00Z"},
		{"session", []string{"--session", "miss"}, "2026-11-05T00:00:00Z"},
		{"session-json", []string{"--session=misses", "--json"}, "2026-11-05T00:00:00Z"},
		{"outside-session", []string{"--session", "outside"}, "2026-11-05T00:00:00Z"},
		{"since", []string{"--since", "30m"}, "2026-11-04T12:15:00Z"},
		{"stale", nil, "2026-12-02T00:00:00Z"},
		{"stale-json", []string{"--json"}, "2026-12-02T00:00:00Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, err := parseReportArgs(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := buildReport(context.Background(), filepath.Join(home, "sessions"), a, now, ledger.DefaultPrices())
			if err != nil {
				t.Fatal(err)
			}
			var out, diagnostics bytes.Buffer
			if err := printReport(&out, &diagnostics, doc, a.json); err != nil {
				t.Fatal(err)
			}
			ext := ".txt"
			if a.json {
				ext = ".json"
				if diagnostics.Len() != 0 {
					t.Fatal("JSON warnings went to stderr")
				}
				var decoded reportDocument
				if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || !reflect.DeepEqual(decoded, doc) {
					t.Fatalf("JSON round trip: %v", err)
				}
			} else {
				for _, line := range strings.Split(out.String(), "\n") {
					if len([]rune(line)) > 80 {
						t.Errorf("line exceeds 80 columns: %q", line)
					}
				}
			}
			checkReportGolden(t, tt.name+ext, out.Bytes())
			checkReportGolden(t, tt.name+".stderr", diagnostics.Bytes())
			if tt.name == "window" {
				if len(doc.Sessions) != 4 || doc.Sessions[0].ID != "misses" || doc.Sessions[3].ID != "unpriced" {
					t.Fatalf("sessions weren't filtered or sorted: %+v", doc.Sessions)
				}
				if got := *doc.Total.CostUSD; math.Abs(got-.0423) > 1e-9 {
					t.Errorf("known total %v, want .0423", got)
				}
				if doc.Total.CostComplete || doc.Sessions[3].CostUSD != nil {
					t.Error("unpriced usage was counted as free")
				}
				// TTL's one large miss costs more than two first-call misses.
				if doc.Total.MissCauses[0].Cause != "ttl_gap" {
					t.Error("causes were ranked by count rather than dollars")
				}
			}
		})
	}
	if after := reportSnapshot(t, home); !reflect.DeepEqual(before, after) {
		t.Fatal("report changed recording bytes, modes, timestamps or directory entries")
	}
}

func checkReportGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "report", "golden", name)
	if *updateReport {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("differs from %s\ngot:\n%s\nwant:\n%s", path, got, want)
	}
}

func TestReportArguments(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"7d", "24h", "30m", "1h30m", "1ns"} {
		a, err := parseReportArgs([]string{"--since=" + text})
		if err != nil || a.since <= 0 {
			t.Errorf("%s: %+v, %v", text, a, err)
		}
	}
	for _, args := range [][]string{
		{"--since", "0"}, {"--since", "-1h"}, {"--since", "-1d"}, {"--since", "0d"},
		{"--since", "999999999d"}, {"--since", "1.5d"}, {"--since", "forever"}, {"--since"},
		{"--session"}, {"--session="}, {"--session", "--json"}, {"--json=true"}, {"extra"},
		{"--by"}, {"--by="}, {"--by", "model"}, {"--by=peer", "--by=tree"},
		{"--since", "1d", "--session", "s"}, {"--since=1h", "--since=2h"}, {"--session=s", "--session=t"},
	} {
		if _, err := parseReportArgs(args); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func TestReportCLI(t *testing.T) {
	t.Parallel()
	home := reportFixtureHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	for _, tt := range []struct {
		args []string
		code int
	}{
		{[]string{"--help"}, 0},
		{[]string{"--since=bad"}, exitUsage},
		{[]string{"--session", "missing"}, exitNoInput},
		{[]string{"--session", "cached"}, 0},
		{[]string{"--session", "cached", "--json"}, 0},
	} {
		out, diagnostics, err := omni(t, env, append([]string{"report"}, tt.args...)...)
		if code := exitCode(t, err); code != tt.code {
			t.Fatalf("%q: code %d, want %d: %s", tt.args, code, tt.code, diagnostics)
		}
		if tt.code != 0 && (out != "" || diagnostics == "") {
			t.Errorf("%q: result/diagnostic streams: %q / %q", tt.args, out, diagnostics)
		}
		if tt.code == 0 && out == "" {
			t.Errorf("%q: empty result", tt.args)
		}
	}
}

func TestReportMissingRecordingAndUnknownUsage(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	root := filepath.Join(home, "sessions")
	if err := os.MkdirAll(filepath.Join(root, "unrecorded"), 0700); err != nil {
		t.Fatal(err)
	}
	a, _ := parseReportArgs(nil)
	doc, err := buildReport(context.Background(), root, a, time.Now(), ledger.DefaultPrices())
	if err != nil || len(doc.Warnings) != 1 || doc.Total.CostUSD != nil || doc.Total.CostComplete {
		t.Fatalf("missing recording should not be free: %+v, %v", doc, err)
	}
	row := ledger.Row{Model: "claude-sonnet-4-6", Time: time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC), Tokens: ledger.Tokens{Output: new(int64)}}
	total := totalReport(ledger.DefaultPrices(), []ledger.Row{row})
	if total.CostComplete || total.TokensComplete || total.CacheHitRate != nil {
		t.Fatalf("missing usage reported as complete: %+v", total)
	}
}
