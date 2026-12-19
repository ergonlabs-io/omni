package ledger

import (
	"math"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

func TestAListedPriceCostsACall(t *testing.T) {
	read := 0.1
	table := WithListedPrices(builtinPrices(), config.ListedPrices(map[string]config.Gateway{
		"openrouter": {Prices: map[string]config.ListedPrice{
			"maker/model":               {Input: 1, Output: 2, CacheRead: &read, Alias: "maker/model-20260101"},
			"anthropic/claude-opus-5-5": {Input: 7, Output: 9},
		}},
	}))
	n := func(v int64) *int64 { return &v }
	cost := func(table *PriceTable, model string) *float64 {
		return table.UsageCost(event.ModelUsage{Provider: "anthropic", Model: model, InputTokens: n(1_000_000),
			OutputTokens: n(1_000_000), CacheReadTokens: n(1_000_000), CacheWriteTokens: n(0)}, time.Now()).Effective
	}
	for model, want := range map[string]float64{
		"maker/model":               3.1,
		"maker/model-20260101":      3.1,
		"anthropic/claude-opus-5-5": 23, // the list's over the built-in one, its cache read at the input price
	} {
		if got := cost(table, model); got == nil || math.Abs(*got-want) > 1e-9 {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
	if got := cost(table, "maker/other"); got != nil {
		t.Errorf("an unlisted model cost %v", *got)
	}

	// The person's own price still wins.
	mine := WithConfigPrices(table, []config.ModelPrice{{Glob: "maker/*", Input: 10, Output: 10}})
	if got := cost(mine, "maker/model"); got == nil || *got < 20 {
		t.Errorf("omni.conf's price lost to the list's: %v", got)
	}
	// Route receipts go by Version, which a list doesn't change. Saved sums go by Stamp.
	if table.Version != builtinPrices().Version || table.Stamp() == builtinPrices().Stamp() {
		t.Errorf("version %q, stamp %q", table.Version, table.Stamp())
	}
}

func TestListedPricesStandBesideConfigPrices(t *testing.T) {
	t.Cleanup(func() { UseListedPrices(nil); UseConfigPrices(nil) })
	UseListedPrices(map[string]config.ListedPrice{"listed-only/model": {Input: 1, Output: 1}})
	UseConfigPrices(nil) // nothing in omni.conf must not drop the list's
	if !DefaultPrices().Priced("listed-only/model", time.Now()) {
		t.Fatal("the listed price went")
	}
	UseListedPrices(nil)
	if DefaultPrices().Priced("listed-only/model", time.Now()) {
		t.Fatal("a price stayed after its list went")
	}
}

func TestAListedPriceCostsACallWhateverTierServedIt(t *testing.T) {
	table := WithListedPrices(builtinPrices(), map[string]config.ListedPrice{"maker/model": {Input: 1, Output: 2}})
	n := func(v int64) *int64 { return &v }
	cost := func(model, tier, speed string) *float64 {
		return table.UsageCost(event.ModelUsage{Provider: "anthropic", Model: model, InputTokens: n(1_000_000),
			OutputTokens: n(1_000_000), ServiceTier: tier, Speed: speed}, time.Now()).Effective
	}
	// OpenRouter says "asap" for its ordinary service, and a tier omni has never heard
	// of is still the list's one price.
	for _, tier := range []string{"asap", "flex", "somewhere-new"} {
		if got := cost("maker/model", tier, ""); got == nil || math.Abs(*got-3) > 1e-9 {
			t.Errorf("tier %q: %v, want 3", tier, got)
		}
	}
	// The list has no fast rates, so a fast call isn't guessed at.
	if got := cost("maker/model", "", "fast"); got != nil {
		t.Errorf("a fast call cost %v", *got)
	}
	// A built-in price has its own tiers, which "asap" is not one of.
	if got := cost("claude-opus-5-5", "asap", ""); got == nil {
		t.Error("an ordinary call through OpenRouter has no cost")
	}
	if got := cost("claude-opus-5-5", "unheard-of", ""); got != nil {
		t.Errorf("an unknown tier of a built-in price cost %v", *got)
	}
}
