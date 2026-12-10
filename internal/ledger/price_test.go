package ledger_test

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

func n(v int64) *int64 { return &v }

// after is a time when every entry in the built-in table is in effect.
var after = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

// wantUSD compares a cost with the dollars worked out by hand in each test.
func wantUSD(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s: no cost, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", name, *got, want)
	}
}

func TestCostByCacheClass(t *testing.T) {
	const million = 1_000_000
	tests := []struct {
		name            string
		row             ledger.Row
		effective, list float64
		flags           []string
	}{
		{
			name: "anthropic classes at their own rates",
			row: ledger.Row{Model: "claude-sonnet-4-6", Tokens: ledger.Tokens{
				Uncached:     n(million),
				CacheWrite:   n(3 * million),
				CacheWrite5m: n(million),
				CacheWrite1h: n(2 * million),
				CacheRead:    n(10 * million),
				Output:       n(million),
			}},
			// 3 + 3.75 + 2*6 + 10*0.30 + 15
			effective: 36.75,
			// 14*3 + 15
			list: 57,
		},
		{
			name: "cache read multiple that isn't a tenth",
			row: ledger.Row{Model: "claude-opus-5-5", Tokens: ledger.Tokens{
				Uncached: n(0), CacheWrite: n(0), CacheRead: n(million), Output: n(0),
			}},
			effective: 0.20,
			list:      4,
		},
		{
			name: "write with no lifetime is priced at the shortest",
			row: ledger.Row{Model: "claude-sonnet-4-6", Tokens: ledger.Tokens{
				Uncached: n(0), CacheWrite: n(million), CacheRead: n(0), Output: n(0),
			}},
			effective: 3.75,
			list:      3,
			flags:     []string{ledger.CostWriteLifetimeAssumed},
		},
		{
			name: "split that covers part of the writes",
			row: ledger.Row{Model: "claude-sonnet-4-6", Tokens: ledger.Tokens{
				Uncached: n(0), CacheWrite: n(2 * million), CacheWrite1h: n(million), CacheRead: n(0), Output: n(0),
			}},
			effective: 9.75,
			list:      6,
			flags:     []string{ledger.CostWriteLifetimeAssumed},
		},
		{
			name: "openai lifetimes",
			row: ledger.Row{Model: "gpt-6.1-sol", Tokens: ledger.Tokens{
				Uncached:      n(10_000),
				CacheWrite:    n(30_000),
				CacheWrite30m: n(10_000),
				CacheWrite12h: n(20_000),
				CacheRead:     n(10_000),
				Output:        n(10_000),
			}},
			// 0.02 + 0.025 + 2*0.05 + 0.001 + 0.10
			effective: 0.246,
			// 5*0.02 + 0.10
			list: 0.20,
		},
		{
			name: "openai model with no write price and no write count",
			row: ledger.Row{Model: "gpt-5.4", Tokens: ledger.Tokens{
				Uncached: n(100_000), CacheRead: n(100_000), Output: n(0),
			}},
			effective: 0.275,
			list:      0.5,
		},
		{
			name: "class the model doesn't sell",
			row: ledger.Row{Model: "gpt-5.4-pro", Tokens: ledger.Tokens{
				Uncached: n(100_000), CacheRead: n(100_000), Output: n(0),
			}},
			effective: 3,
			list:      6,
			flags:     []string{ledger.CostPartial},
		},
		{
			name: "nil class is unknown, so the figure is a floor",
			row: ledger.Row{Model: "claude-sonnet-4-6", Tokens: ledger.Tokens{
				Uncached: n(million), CacheWrite: n(0), Output: n(0),
			}},
			effective: 3,
			list:      3,
			flags:     []string{ledger.CostPartial},
		},
		{
			name: "cut stream is a floor",
			row: ledger.Row{Model: "claude-sonnet-4-6", Flags: []string{ledger.FlagIncomplete}, Tokens: ledger.Tokens{
				Uncached: n(million), CacheWrite: n(0), CacheRead: n(0), Output: n(0),
			}},
			effective: 3,
			list:      3,
			flags:     []string{ledger.CostPartial},
		},
		{
			name: "prompt size counts cached tokens toward long rates",
			row: ledger.Row{Model: "claude-haiku-5-5", Tokens: ledger.Tokens{
				Uncached: n(1000), CacheWrite: n(0), CacheRead: n(100_000), Output: n(1000),
			}},
			// long rates on everything: 0.50, 0.05, 2.50
			effective: 0.0005 + 0.005 + 0.0025,
			list:      0.0505 + 0.0025,
		},
		{
			name: "prompt at the limit keeps short rates",
			row: ledger.Row{Model: "claude-haiku-5-5", Tokens: ledger.Tokens{
				Uncached: n(1000), CacheWrite: n(0), CacheRead: n(99_000), Output: n(0),
			}},
			effective: 0.0001 + 0.00099,
			list:      0.01,
		},
		{
			name: "openai long context",
			row: ledger.Row{Model: "gpt-6.1-sol", Tokens: ledger.Tokens{
				Uncached: n(1000), CacheWrite: n(0), CacheRead: n(272_000), Output: n(1000),
			}},
			// 4, 0.20, 15 per million
			effective: 0.004 + 0.0544 + 0.015,
			list:      1.092 + 0.015,
		},
		{
			name: "fast tier",
			row: ledger.Row{Model: "claude-opus-5-5", Tier: ledger.TierFast, Tokens: ledger.Tokens{
				Uncached: n(million), CacheWrite: n(0), CacheRead: n(million), Output: n(million),
			}},
			effective: 48.4,
			list:      56,
		},
		{
			name: "us inference scales every class",
			row: ledger.Row{Model: "claude-sonnet-4-6", InferenceGeo: "us", Tokens: ledger.Tokens{
				Uncached: n(million), CacheWrite: n(0), CacheRead: n(0), Output: n(million),
			}},
			effective: 19.8,
			list:      19.8,
		},
		{
			name: "dated snapshot of an openai model",
			row: ledger.Row{Model: "gpt-5.4-2026-03-05", Tokens: ledger.Tokens{
				Uncached: n(100_000), CacheRead: n(0), Output: n(0),
			}},
			effective: 0.25,
			list:      0.25,
		},
		{
			name: "alias",
			row: ledger.Row{Model: "claude-sonnet-4-5", Tokens: ledger.Tokens{
				Uncached: n(million), CacheWrite: n(0), CacheRead: n(0), Output: n(0),
			}},
			effective: 3,
			list:      3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.row.Time = after
			got := ledger.DefaultPrices().Cost(tt.row)
			wantUSD(t, "effective", got.Effective, tt.effective)
			wantUSD(t, "list", got.List, tt.list)
			if !slices.Equal(got.Flags, tt.flags) {
				t.Errorf("flags = %v, want %v", got.Flags, tt.flags)
			}
		})
	}
}

func TestCostUnpriced(t *testing.T) {
	tokens := ledger.Tokens{Uncached: n(100), CacheWrite: n(0), CacheRead: n(0), Output: n(100)}
	tests := []struct {
		name string
		row  ledger.Row
		flag string
	}{
		{"unknown model", ledger.Row{Model: "vendor/fixture-open", Time: after, Tokens: tokens}, ledger.CostUnknownModel},
		{"no model", ledger.Row{Time: after, Tokens: tokens}, ledger.CostUnknownModel},
		{"prefix of a known model", ledger.Row{Model: "gpt-5.5-mini", Time: after, Tokens: tokens}, ledger.CostUnknownModel},
		{"known model's longer name", ledger.Row{Model: "claude-opus-5-5-preview", Time: after, Tokens: tokens}, ledger.CostUnknownModel},
		{"before the first price", ledger.Row{Model: "gpt-5.6-sol", Time: after.AddDate(-1, 0, 0), Tokens: tokens}, ledger.CostUnknownModel},
		{"no time", ledger.Row{Model: "gpt-5.6-sol", Tokens: tokens}, ledger.CostUnknownModel},
		{"tier with no price", ledger.Row{Model: "gpt-5.4", Tier: "flex", Time: after, Tokens: tokens}, ledger.CostUnknownTier},
		{"fast on a model without it", ledger.Row{Model: "claude-sonnet-4-6", Tier: ledger.TierFast, Time: after, Tokens: tokens}, ledger.CostUnknownTier},
		{"fast with no long rates", ledger.Row{Model: "gpt-5.5", Tier: ledger.TierFast, Time: after, Tokens: ledger.Tokens{
			Uncached: n(300_000), CacheRead: n(0), Output: n(0),
		}}, ledger.CostUnknownTier},
		{"no tokens", ledger.Row{Model: "gpt-5.4", Time: after}, ledger.FlagNoUsage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ledger.DefaultPrices().Cost(tt.row)
			if got.Effective != nil || got.List != nil {
				t.Errorf("got a cost for an unpriced row: %+v", got)
			}
			if !slices.Equal(got.Flags, []string{tt.flag}) {
				t.Errorf("flags = %v, want %s", got.Flags, tt.flag)
			}
		})
	}
}

// TestCostUsesPriceInForceAtTheTime pins a real price change: a row keeps the
// price it was sent under, and the change lands at midnight UTC.
func TestCostUsesPriceInForceAtTheTime(t *testing.T) {
	row := ledger.Row{Model: "claude-sonnet-5-5", Tokens: ledger.Tokens{
		Uncached: n(0), CacheWrite: n(0), CacheRead: n(1_000_000), Output: n(0),
	}}
	for _, tt := range []struct {
		at   time.Time
		want float64
		date string
	}{
		{time.Date(2026, 10, 6, 23, 59, 59, 0, time.UTC), 0.20, "2026-09-28"},
		{time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC), 0.10, "2026-10-07"},
	} {
		row.Time = tt.at
		got := ledger.DefaultPrices().Cost(row)
		wantUSD(t, tt.at.String(), got.Effective, tt.want)
		if got.PriceDate != tt.date {
			t.Errorf("%v: price date = %s, want %s", tt.at, got.PriceDate, tt.date)
		}
	}
}

func TestSessionCost(t *testing.T) {
	tokens := ledger.Tokens{Uncached: n(1_000_000), CacheWrite: n(0), CacheRead: n(0), Output: n(0)}
	rows := []ledger.Row{
		{Model: "claude-sonnet-4-6", Time: after, Tokens: tokens},
		{Model: "claude-opus-5-5", Time: after, Tokens: tokens},
		{Model: "claude-opus-5-5", Time: after, Flags: []string{ledger.FlagIncomplete}, Tokens: tokens},
		{Model: "vendor/b", Time: after, Tokens: tokens},
		{Model: "vendor/a", Time: after, Tokens: tokens},
		{Model: "vendor/a", Time: after, Tokens: tokens},
		{Model: "claude-opus-5-5", Time: after, Status: 429, Flags: []string{ledger.FlagNoUsage}},
		{Model: "claude-opus-5-5", Time: after, Status: 0, Flags: []string{ledger.FlagIncomplete, ledger.FlagNoUsage}},
	}
	got := ledger.DefaultPrices().Session(rows)
	effective, list := got.Effective, got.List
	wantUSD(t, "effective", &effective, 11)
	wantUSD(t, "list", &list, 11)
	if got.Calls != 8 || got.Priced != 3 || got.Partial != 1 || got.Unpriced != 4 || got.Failed != 1 {
		t.Errorf("counts = %+v", got)
	}
	if !slices.Equal(got.UnknownModels, []string{"vendor/a", "vendor/b"}) {
		t.Errorf("unknown models = %v", got.UnknownModels)
	}
	if got.Exact() {
		t.Error("a session with unpriced rows reported an exact cost")
	}
	if !ledger.DefaultPrices().Session(rows[:2]).Exact() {
		t.Error("a fully priced session reported a floor")
	}
	if !ledger.DefaultPrices().Session(nil).Exact() {
		t.Error("an empty session reported a floor")
	}
}

// TestBuiltInPrices holds the table to what the package promises about it.
func TestBuiltInPrices(t *testing.T) {
	table := ledger.DefaultPrices()
	if len(table.Prices) == 0 {
		t.Fatal("no prices")
	}
	for _, p := range table.Prices {
		for _, url := range []string{p.Source, p.EffectiveSource} {
			if !strings.HasPrefix(url, "https://platform.claude.com/") && !strings.HasPrefix(url, "https://developers.openai.com/") {
				t.Errorf("%s: source %q isn't the provider's own", p.Model, url)
			}
		}
		if p.Effective > p.Verified {
			t.Errorf("%s: effective %s is after verified %s", p.Model, p.Effective, p.Verified)
		}
		if p.Provider != ledger.ProviderAnthropic && p.Provider != ledger.ProviderOpenAI {
			t.Errorf("%s: provider %q", p.Model, p.Provider)
		}
	}
}

func TestLoadPricesRejects(t *testing.T) {
	const good = `{"model":"m","effective":"2026-01-01","verified":"2026-01-02","source":"s",
		"standard":{"input":1,"output":2}}`
	for name, data := range map[string]string{
		"not json":       `{`,
		"no version":     `{"prices":[` + good + `]}`,
		"bad date":       `{"version":"1","prices":[` + strings.Replace(good, "2026-01-01", "soon", 1) + `]}`,
		"no source":      `{"version":"1","prices":[` + strings.Replace(good, `"source":"s",`, "", 1) + `]}`,
		"no rates":       `{"version":"1","prices":[{"model":"m","effective":"2026-01-01","verified":"2026-01-02","source":"s"}]}`,
		"free":           `{"version":"1","prices":[` + strings.Replace(good, `"input":1`, `"input":0`, 1) + `]}`,
		"free cache":     `{"version":"1","prices":[` + strings.Replace(good, `"input":1`, `"input":1,"cache_read":0`, 1) + `]}`,
		"long, no rates": `{"version":"1","prices":[` + strings.Replace(good, `"source":"s"`, `"source":"s","long_above":5`, 1) + `]}`,
		"same date":      `{"version":"1","prices":[` + good + `,` + good + `]}`,
	} {
		if _, err := ledger.LoadPrices([]byte(data)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	if _, err := ledger.LoadPrices([]byte(`{"version":"1","prices":[` + good + `]}`)); err != nil {
		t.Errorf("good table: %v", err)
	}
}

// parsed runs a response body through Parse and into a row.
func parsed(t *testing.T, provider, body string) ledger.Row {
	t.Helper()
	return ledger.Call{Provider: provider}.Row(ledger.Parse(strings.NewReader(body), provider, 200), nil)
}

func TestParseTier(t *testing.T) {
	tests := []struct {
		name, provider, body string
		tier, geo            string
	}{
		{
			name:     "openai says the tier that served it last",
			provider: ledger.ProviderOpenAI,
			body: `data: {"type":"response.created","response":{"service_tier":"auto"}}
data: {"type":"response.completed","response":{"service_tier":"default","usage":{"input_tokens":1,"output_tokens":1}}}
`,
		},
		{
			name:     "openai downgrades a priority request",
			provider: ledger.ProviderOpenAI,
			body: `data: {"type":"response.created","response":{"service_tier":"priority"}}
data: {"type":"response.completed","response":{"service_tier":"default","usage":{"input_tokens":1,"output_tokens":1}}}
`,
		},
		{
			name:     "openai priority is the fast tier",
			provider: ledger.ProviderOpenAI,
			body:     `{"service_tier":"priority","usage":{"input_tokens":1,"output_tokens":1}}`,
			tier:     ledger.TierFast,
		},
		{
			name:     "openai flex stays itself",
			provider: ledger.ProviderOpenAI,
			body:     `{"service_tier":"flex","usage":{"input_tokens":1,"output_tokens":1}}`,
			tier:     "flex",
		},
		{
			name:     "anthropic fast mode",
			provider: ledger.ProviderAnthropic,
			body:     `{"usage":{"input_tokens":1,"output_tokens":1,"service_tier":"standard","speed":"fast","inference_geo":"us"}}`,
			tier:     ledger.TierFast,
			geo:      "us",
		},
		{
			name:     "anthropic fast mode survives a later report",
			provider: ledger.ProviderAnthropic,
			body: `data: {"type":"message_start","message":{"usage":{"input_tokens":1,"speed":"fast"}}}
data: {"type":"message_delta","usage":{"output_tokens":1,"speed":"standard","service_tier":"standard"}}
data: {"type":"message_stop"}
`,
			tier: ledger.TierFast,
		},
		{
			name:     "anthropic priority tier has no list price",
			provider: ledger.ProviderAnthropic,
			body:     `{"usage":{"input_tokens":1,"output_tokens":1,"service_tier":"priority"}}`,
			tier:     "priority",
		},
		{
			name:     "an odd label costs nothing else",
			provider: ledger.ProviderOpenAI,
			body:     `{"service_tier":7,"usage":{"input_tokens":1,"output_tokens":1,"input_tokens_details":{"cached_tokens":0}}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := parsed(t, tt.provider, tt.body)
			if row.Tier != tt.tier || row.InferenceGeo != tt.geo {
				t.Errorf("tier %q geo %q, want %q %q", row.Tier, row.InferenceGeo, tt.tier, tt.geo)
			}
			if row.Output == nil {
				t.Errorf("lost the token counts: %+v", row)
			}
		})
	}
}

func TestParseOpenAIWriteLifetimes(t *testing.T) {
	row := parsed(t, ledger.ProviderOpenAI, `{"usage":{"input_tokens":12000,"output_tokens":5,
		"input_tokens_details":{"cached_tokens":4000,"cache_write_tokens":7000,
		"cache_write_tokens_details":{"ttl_30m_tokens":3000,"ttl_12h_tokens":4000}}}}`)
	for name, got := range map[string]*int64{
		"1000": row.Uncached, "7000": row.CacheWrite, "3000": row.CacheWrite30m, "4000": row.CacheWrite12h,
	} {
		b, _ := json.Marshal(got)
		if string(b) != name {
			t.Errorf("got %s, want %s: %+v", b, name, row.Tokens)
		}
	}
}

// TestUsageRowsPriceThemselves walks the fixtures, so a row shape that the
// golden files cover can't reach the pricing code untested.
func TestUsageRowsPriceThemselves(t *testing.T) {
	table := ledger.DefaultPrices()
	for _, dir := range sessions(t) {
		rows, err := ledger.FromRecording(dir)
		if err != nil {
			t.Fatal(err)
		}
		got := table.Session(rows)
		if got.Calls != got.Priced+got.Unpriced+got.Failed {
			t.Errorf("%s: rows went uncounted: %+v", dir, got)
		}
		if got.Priced != 0 {
			t.Errorf("%s: fixture model was priced: %+v", dir, got)
		}
	}
}

// Claude on Vertex names a dated model with an @ where the first party has a hyphen, and
// is priced as the first party prices it: no regional premium, which the user ruled out.
func TestVertexDatedModelsAreThePricesOfTheFirstParty(t *testing.T) {
	table := ledger.DefaultPrices()
	tokens := ledger.Tokens{Uncached: n(1_000_000), CacheRead: n(1_000_000), Output: n(1_000_000)}
	cost := func(model string) *float64 {
		return table.Cost(ledger.Row{Provider: "anthropic", Model: model, Time: after, Tokens: tokens}).Effective
	}
	// 1 + 0.1 + 5
	for _, model := range []string{"claude-haiku-4-5-20251001", "claude-haiku-4-5", "claude-haiku-4-5@20251001"} {
		wantUSD(t, model, cost(model), 6.1)
	}
	if cost("claude-opus-5-5") == nil {
		t.Error("claude-opus-5-5 has no price")
	}
	if got := table.Cost(ledger.Row{Model: "claude-nothing@20251001", Time: after, Tokens: tokens}); got.Effective != nil {
		t.Errorf("an unknown model was priced: %+v", got)
	}
}

// A gateway's name, or a cloud's, for a model omni knows is priced as its maker prices
// it, so a person with a dollar cap can run it.
func TestGatewayNamesArePricedAsTheirModels(t *testing.T) {
	table := ledger.DefaultPrices()
	tokens := ledger.Tokens{Uncached: n(1_000_000), CacheRead: n(0), CacheWrite: n(0), Output: n(1_000_000)}
	cost := func(model string) *float64 {
		return table.Cost(ledger.Row{Model: model, Time: after, Tokens: tokens}).Effective
	}
	for gateway, own := range map[string]string{
		"anthropic/claude-opus-4.6":                    "claude-opus-4-6",
		"anthropic/claude-haiku-4.5":                   "claude-haiku-4-5",
		"Anthropic/Claude-Sonnet-4-5":                  "claude-sonnet-4-5",
		"openrouter/anthropic/claude-opus-5.5":         "claude-opus-5-5",
		"openai/gpt-5.5":                               "gpt-5.5",
		"openai/gpt-5-2025-08-07":                      "gpt-5",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0": "claude-sonnet-4-5",
		"anthropic.claude-opus-4-20250514-v1:0":        "claude-opus-4-20250514",
		"claude-opus-4@20250514":                       "claude-opus-4-20250514",
	} {
		want := cost(own)
		if want == nil {
			t.Fatalf("%s has no price", own)
		}
		got := cost(gateway)
		if got == nil {
			t.Errorf("%s: no price, want %s's", gateway, own)
			continue
		}
		wantUSD(t, gateway, got, *want)
		if !table.Priced(gateway, after) {
			t.Errorf("%s: not Priced", gateway)
		}
	}
	// A tag can change a price, and a name omni can't place has none.
	for _, model := range []string{"openai/gpt-5.5:free", "qwen/qwen3-coder", "anthropic/claude-nothing-9", "openai/gpt-5.55"} {
		if got := cost(model); got != nil {
			t.Errorf("%s: priced at %v", model, *got)
		}
	}
}

// A price omni.conf sets is a model's on every date, before omni's own, and the most
// specific glob comes first.
func TestConfigPrices(t *testing.T) {
	read, write := 0.03, 0.375
	table := ledger.WithConfigPrices(ledger.DefaultPrices(), []config.ModelPrice{
		{Glob: "qwen/qwen3-coder*", Input: 0.3, Output: 1.2, CacheRead: &read, CacheWrite: &write},
		{Glob: "qwen/*", Input: 0.5, Output: 2},
		{Glob: "anthropic/claude-opus-4.6", Input: 1, Output: 2},
		{Glob: "free/*", Input: 0, Output: 0},
	})
	const m = 1_000_000
	cost := func(model string, tokens ledger.Tokens) ledger.Cost {
		return table.Cost(ledger.Row{Model: model, Time: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), Tokens: tokens})
	}
	all := ledger.Tokens{Uncached: n(m), CacheRead: n(m), CacheWrite: n(m), Output: n(m)}
	got := cost("qwen/qwen3-coder-next", all)
	// 0.3 + 0.03 + 0.375 + 1.2
	wantUSD(t, "the specific glob", got.Effective, 1.905)
	if got.PriceDate != "omni.conf" {
		t.Errorf("price date = %q", got.PriceDate)
	}
	plain := ledger.Tokens{Uncached: n(m), CacheRead: n(0), CacheWrite: n(0), Output: n(m)}
	wantUSD(t, "the broad glob", cost("qwen/qwen3-max", plain).Effective, 2.5)
	wantUSD(t, "over omni's own", cost("anthropic/claude-opus-4.6", plain).Effective, 3)
	wantUSD(t, "a free model", cost("free/x", plain).Effective, 0)
	// A cache read on a price that sells none is a floor.
	if c := cost("qwen/qwen3-max", all); !slices.Contains(c.Flags, ledger.CostPartial) {
		t.Errorf("flags = %v", c.Flags)
	}
	if !table.Priced("qwen/anything", after) || table.Priced("deepseek/x", after) {
		t.Error("Priced doesn't go by the globs")
	}
	if table.Version == ledger.DefaultPrices().Version {
		t.Error("the version didn't change with the prices")
	}
	same := ledger.WithConfigPrices(ledger.DefaultPrices(), []config.ModelPrice{{Glob: "qwen/*", Input: 0.5, Output: 2}})
	other := ledger.WithConfigPrices(ledger.DefaultPrices(), []config.ModelPrice{{Glob: "qwen/*", Input: 0.5, Output: 3}})
	if same.Version == other.Version {
		t.Error("two sets of prices have one version")
	}
}

func TestUseConfigPrices(t *testing.T) {
	builtin := ledger.DefaultPrices()
	t.Cleanup(func() { ledger.UseConfigPrices(nil) })
	ledger.UseConfigPrices([]config.ModelPrice{{Glob: "qwen/*", Input: 0.5, Output: 2}})
	if !ledger.DefaultPrices().Priced("qwen/qwen3-coder", after) {
		t.Fatal("DefaultPrices doesn't have omni.conf's price")
	}
	ledger.UseConfigPrices(nil)
	if ledger.DefaultPrices() != builtin {
		t.Fatal("taking the prices away didn't restore omni's own table")
	}
}
