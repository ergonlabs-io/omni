package ledger

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/glob"
	"github.com/ergonlabs-io/omni/internal/modelname"
)

// TierFast is the [Row.Tier] of a call served at a provider's fast rates:
// Anthropic's fast mode, or OpenAI's fast tier, formerly priority.
const TierFast = "fast"

// Cost flags say why a [Cost] can't be taken at face value.
const (
	// CostUnknownModel: the table has no price for this model on this date,
	// so the row has no cost. It is never treated as free.
	CostUnknownModel = "unknown_model"
	// CostUnknownTier: the model is known, but not at this tier or prompt size,
	// so the row has no cost.
	CostUnknownTier = "unknown_tier"
	// CostPartial: some of the call's tokens couldn't be priced, or the row is
	// itself flagged, so the figures are a floor.
	CostPartial = "partial"
	// CostWriteLifetimeAssumed: cache writes didn't say how long they were
	// cached, so they were priced at the shortest lifetime, which is a floor.
	CostWriteLifetimeAssumed = "write_lifetime_assumed"
)

//go:embed prices.json
var pricesJSON []byte

// builtinPrices is the price table built into omni.
var builtinPrices = sync.OnceValue(func() *PriceTable {
	t, err := LoadPrices(pricesJSON)
	if err != nil {
		panic(err) // the embedded table is checked by the package's tests
	}
	return t
})

// configured is the built-in table with omni.conf's prices and gateways' listed ones
// over it, or nil if there are neither.
var configured atomic.Pointer[PriceTable]

// over is what configured was made from.
var over struct {
	sync.Mutex
	custom []config.ModelPrice
	listed map[string]config.ListedPrice
}

// DefaultPrices returns the price table: the one built into omni, with the prices the
// latest UseListedPrices and UseConfigPrices were given over it.
func DefaultPrices() *PriceTable {
	if t := configured.Load(); t != nil {
		return t
	}
	return builtinPrices()
}

// UseConfigPrices puts the prices omni.conf's [models] tables set over the built-in
// table, for every DefaultPrices after it, in place of any it was given before. Whoever
// reads omni.conf calls it, so a price a person changes applies from the next read.
// The table's Version changes with the prices, so what was worked out by the old ones
// is worked out again.
func UseConfigPrices(prices []config.ModelPrice) {
	over.Lock()
	defer over.Unlock()
	over.custom = prices
	usePrices()
}

// UseListedPrices puts what gateways' lists said their models cost over the built-in
// table, under omni.conf's, in place of any it was given before. A listed name is
// matched whole and priced the same on every date. They change the table's Stamp and
// not its Version: a list changes with the provider's, and a route's receipt made with
// the built-in and omni.conf prices still stands.
func UseListedPrices(prices map[string]config.ListedPrice) {
	over.Lock()
	defer over.Unlock()
	over.listed = prices
	usePrices()
}

// usePrices makes configured from over, which the caller has locked.
func usePrices() {
	if len(over.custom) == 0 && len(over.listed) == 0 {
		configured.Store(nil)
		return
	}
	t := builtinPrices()
	if len(over.custom) > 0 {
		t = WithConfigPrices(t, over.custom)
	}
	if len(over.listed) > 0 {
		t = WithListedPrices(t, over.listed)
	}
	if old := configured.Load(); old == nil || old.Stamp() != t.Stamp() {
		configured.Store(t)
	}
}

// WithListedPrices is t with prices over its own, by whole model name. A cache price
// the list didn't give is taken to be the input price.
func WithListedPrices(t *PriceTable, prices map[string]config.ListedPrice) *PriceTable {
	out := *t
	out.listed = make(map[string]*Price, len(prices))
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(prices)) {
		p := prices[name]
		input := p.Input
		rates := &Rates{Input: p.Input, Output: p.Output, CacheRead: cmp.Or(p.CacheRead, &input),
			CacheWrite5m: cmp.Or(p.CacheWrite, &input), CacheWrite1h: cmp.Or(p.CacheWrite, &input),
			CacheWrite30m: cmp.Or(p.CacheWrite, &input), CacheWrite12h: cmp.Or(p.CacheWrite, &input)}
		out.listed[name] = &Price{Model: name, Effective: listedEffective, Source: listedEffective, Standard: rates}
		fmt.Fprintf(h, "%q %v %v %s %s\n", name, p.Input, p.Output, rateText(p.CacheRead), rateText(p.CacheWrite))
	}
	out.stamp = "+listed." + hex.EncodeToString(h.Sum(nil))[:12]
	return &out
}

// listedEffective is what a price from a gateway's list has for its date.
const listedEffective = "model list"

// Stamp names every price the table holds, listed ones included: what was worked out
// under another Stamp is worked out again.
func (t *PriceTable) Stamp() string { return t.Version + t.stamp }

// WithConfigPrices is t with prices over it, in their order: the first whose glob
// matches a model's name, as written, is its price on every date.
func WithConfigPrices(t *PriceTable, prices []config.ModelPrice) *PriceTable {
	out := *t
	out.custom = nil
	h := sha256.New()
	for _, p := range prices {
		rates := &Rates{Input: p.Input, Output: p.Output, CacheRead: p.CacheRead, CacheWrite5m: p.CacheWrite}
		out.custom = append(out.custom, customPrice{glob: p.Glob, price: &Price{
			Model: p.Glob, Effective: configEffective, Source: p.Source, Standard: rates,
		}})
		fmt.Fprintf(h, "%q %v %v %s %s\n", p.Glob, p.Input, p.Output, rateText(p.CacheRead), rateText(p.CacheWrite))
	}
	out.Version = t.Version + "+conf." + hex.EncodeToString(h.Sum(nil))[:12]
	return &out
}

// rateText writes a rate for a hash, with none apart from a rate of zero.
func rateText(f *float64) string {
	if f == nil {
		return "-"
	}
	return fmt.Sprint(*f)
}

// configEffective is what a price from omni.conf has for its date: it holds on every one.
const configEffective = "omni.conf"

// customPrice is a price omni.conf sets for the models a glob matches.
type customPrice struct {
	glob  string
	price *Price
}

// Rates are one tier's prices in dollars per million tokens. A nil rate means
// the provider doesn't sell that class on this model, which is not a price of
// zero. Each rate is a total, not a surcharge on Input.
type Rates struct {
	Input         float64  `json:"input"`
	CacheRead     *float64 `json:"cache_read"`
	CacheWrite5m  *float64 `json:"cache_write_5m"`
	CacheWrite1h  *float64 `json:"cache_write_1h"`
	CacheWrite30m *float64 `json:"cache_write_30m"`
	CacheWrite12h *float64 `json:"cache_write_12h"`
	Output        float64  `json:"output"`
}

// Price is a model's list prices from one date until the next entry for that
// model. Effective is the date they took effect, Verified the date they were
// last checked against Source, and EffectiveSource where the date comes from.
//
// Above LongAbove input tokens, counting cached ones, a call pays the Long
// rates on all of its tokens. Zero means the model has no such split.
type Price struct {
	Model           string   `json:"model"`
	Aliases         []string `json:"aliases"`
	Provider        string   `json:"provider"`
	Effective       string   `json:"effective"`
	Verified        string   `json:"verified"`
	Source          string   `json:"source"`
	EffectiveSource string   `json:"effective_source"`
	Note            string   `json:"note"`
	LongAbove       int64    `json:"long_above"`
	Standard        *Rates   `json:"standard"`
	StandardLong    *Rates   `json:"standard_long"`
	Fast            *Rates   `json:"fast"`
	FastLong        *Rates   `json:"fast_long"`

	from time.Time
}

// rates picks the rates for a tier and prompt size, or nil if there are none.
func (p *Price) rates(tier string, input int64) *Rates {
	long := p.LongAbove > 0 && input > p.LongAbove
	switch {
	case tier == "" && long:
		return p.StandardLong
	case tier == "":
		return p.Standard
	case tier == TierFast && long:
		return p.FastLong
	case tier == TierFast:
		return p.Fast
	}
	return nil
}

// PriceTable is a versioned set of list prices. Rows are priced as of when they
// were sent, so old sessions keep the prices they ran under and a price change
// is a new entry, never an edit.
type PriceTable struct {
	Version string `json:"version"`
	// InferenceGeoMultipliers scale every price of a call that ran in a
	// region with a premium.
	InferenceGeoMultipliers map[string]float64 `json:"inference_geo_multipliers"`
	Prices                  []*Price           `json:"prices"`

	byModel map[string][]*Price // newest first
	custom  []customPrice       // omni.conf's, which come first
	listed  map[string]*Price   // gateways' lists', which come next
	stamp   string              // names the listed prices
}

// LoadPrices parses a price table, rejecting one that could misprice a row.
func LoadPrices(data []byte) (*PriceTable, error) {
	t := &PriceTable{byModel: map[string][]*Price{}}
	if err := json.Unmarshal(data, t); err != nil {
		return nil, fmt.Errorf("ledger: reading prices: %w", err)
	}
	if t.Version == "" {
		return nil, errors.New("ledger: price table has no version")
	}
	for _, p := range t.Prices {
		if err := p.load(); err != nil {
			return nil, fmt.Errorf("ledger: price for %q: %w", p.Model, err)
		}
		for _, name := range append([]string{p.Model}, p.Aliases...) {
			t.byModel[name] = append(t.byModel[name], p)
		}
	}
	for name, ps := range t.byModel {
		slices.SortFunc(ps, func(a, b *Price) int { return b.from.Compare(a.from) })
		for i := 1; i < len(ps); i++ {
			if ps[i].from.Equal(ps[i-1].from) {
				return nil, fmt.Errorf("ledger: two prices for %q from %s", name, ps[i].Effective)
			}
		}
	}
	return t, nil
}

func (p *Price) load() error {
	var err error
	if p.from, err = time.Parse(time.DateOnly, p.Effective); err != nil {
		return fmt.Errorf("effective date: %w", err)
	}
	if p.Source == "" || p.Verified == "" {
		return errors.New("no source or verified date")
	}
	if p.Standard == nil {
		return errors.New("no standard rates")
	}
	if p.LongAbove > 0 && p.StandardLong == nil {
		return errors.New("long_above without standard_long")
	}
	for _, r := range []*Rates{p.Standard, p.StandardLong, p.Fast, p.FastLong} {
		if r == nil {
			continue
		}
		rates := []*float64{&r.Input, &r.Output, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h, r.CacheWrite30m, r.CacheWrite12h}
		for _, rate := range rates {
			if rate != nil && *rate <= 0 {
				return errors.New("a rate that isn't positive")
			}
		}
	}
	return nil
}

// lookup finds the price of a model on a date. A price omni.conf sets comes first,
// then one a gateway's list gave the name as written. Then the name as given wins, then the
// model's own name, by modelname.Parse: a gateway's anthropic/claude-opus-4.6, Vertex's
// claude-haiku-4-5@20251001 and Bedrock's us.anthropic.claude-opus-5-5-v1:0 are priced
// as their makers price them, dated name first. Only whole names match, since model
// names nest: gpt-5 is not gpt-5.5, and claude-opus-5 is not claude-opus-5-5. A name
// with a gateway's tag, such as :free, is priced by its whole name only, since the
// tag can change the price. A date before the model's first entry finds nothing.
func (t *PriceTable) lookup(model string, at time.Time) *Price {
	for _, c := range t.custom {
		if glob.Match(c.glob, model) {
			return c.price
		}
	}
	if p := t.listed[model]; p != nil {
		return p
	}
	names := []string{model}
	if id := modelname.Parse(model); id.Variant == "" || id.Route == modelname.RouteBedrock {
		names = append(names, id.Dated(), id.Base)
	}
	var ps []*Price
	for _, name := range names {
		if ps = t.byModel[name]; ps != nil {
			break
		}
	}
	for _, p := range ps {
		if !at.Before(p.from) {
			return p
		}
	}
	return nil
}

// Cost is what one row cost. Both figures are at list price, so they are an
// estimate for a session on a subscription, which pays no per-token price.
type Cost struct {
	// Effective is the call's cost with each token class at its own rate.
	// List is what the same tokens would cost with no prompt cache, which is
	// the figure to compare with a backend that has none. Nil means unknown,
	// and Flags says why.
	Effective *float64 `json:"effective_usd,omitempty"`
	List      *float64 `json:"list_usd,omitempty"`
	// PriceDate is the Effective date of the [Price] used.
	PriceDate string   `json:"price_date,omitempty"`
	Flags     []string `json:"flags,omitempty"`
}

func (c *Cost) flag(f string) {
	if !slices.Contains(c.Flags, f) {
		c.Flags = append(c.Flags, f)
	}
}

// Priced reports whether a model has a price on a date. It says nothing of a tier, so a
// call can still come back without a cost.
func (t *PriceTable) Priced(model string, at time.Time) bool {
	return t.lookup(model, at) != nil
}

// UsageCost prices what a model used, as a row made from the same usage item would be.
func (t *PriceTable) UsageCost(u event.ModelUsage, at time.Time) Cost {
	call := Call{Agent: NativeAgent, Start: at, Provider: u.Provider, Model: u.Model, Status: http.StatusOK}
	return t.Cost(call.UsageRow(u, nil))
}

// Cost prices one row as of when it was sent. A row with no tokens, or no
// price, has no cost rather than a cost of zero.
func (t *PriceTable) Cost(row Row) Cost {
	var c Cost
	if row.Tokens == (Tokens{}) {
		c.flag(FlagNoUsage)
		return c
	}
	price := t.lookup(row.Model, row.Time)
	if price == nil {
		c.flag(CostUnknownModel)
		return c
	}
	rates := price.rates(row.Tier, row.inputTokens())
	if rates == nil && price.Effective == listedEffective && row.Tier != TierFast {
		// A gateway's list gives one price for a model, whatever it calls the tier
		// that served a call, so a tier it names that omni has no surcharge for is
		// priced at the listed rates, rather than left with no cost.
		rates = price.Standard
	}
	if rates == nil {
		c.flag(CostUnknownTier)
		return c
	}
	c.PriceDate = price.Effective

	cached, list := rates.sum(row.Tokens, &c)
	output := float64(deref(row.Output)) * rates.Output
	if row.Uncached == nil || row.Output == nil {
		c.flag(CostPartial)
	}
	for _, f := range row.Flags {
		if f == FlagDroppedFrames || f == FlagIncomplete || f == FlagMalformed {
			c.flag(CostPartial)
		}
	}
	scale := 1e-6
	if m, ok := t.InferenceGeoMultipliers[row.InferenceGeo]; ok {
		scale *= m
	}
	effective := (cached + output) * scale
	listed := (list + output) * scale
	c.Effective, c.List = &effective, &listed
	return c
}

// sum totals a call's input at its own rates and at the uncached rate.
func (r *Rates) sum(t Tokens, c *Cost) (cached, list float64) {
	add := func(tokens int64, rate *float64) {
		list += float64(tokens) * r.Input
		switch {
		case rate != nil:
			cached += float64(tokens) * *rate
		case tokens > 0:
			c.flag(CostPartial)
		}
	}
	add(deref(t.Uncached), &r.Input)

	// A count the provider sells but didn't report may hide tokens. Models
	// with no cache writes report none, and that's no gap.
	if t.CacheRead == nil && r.CacheRead != nil {
		c.flag(CostPartial)
	}
	add(deref(t.CacheRead), r.CacheRead)

	shortest, sold := r.CacheWrite5m, r.CacheWrite5m != nil || r.CacheWrite30m != nil
	if shortest == nil {
		shortest = r.CacheWrite30m
	}
	if t.CacheWrite == nil && sold {
		c.flag(CostPartial)
	}
	var split int64
	for _, w := range []struct {
		tokens *int64
		rate   *float64
	}{
		{t.CacheWrite5m, r.CacheWrite5m},
		{t.CacheWrite1h, r.CacheWrite1h},
		{t.CacheWrite30m, r.CacheWrite30m},
		{t.CacheWrite12h, r.CacheWrite12h},
	} {
		split += deref(w.tokens)
		add(deref(w.tokens), w.rate)
	}
	if rest := deref(t.CacheWrite) - split; rest > 0 {
		add(rest, shortest)
		if sold {
			c.flag(CostWriteLifetimeAssumed)
		}
	}
	return cached, list
}

// inputTokens is the size of the prompt: every input token, cached or not.
func (r Row) inputTokens() int64 {
	writes := deref(r.CacheWrite)
	if split := deref(r.CacheWrite5m) + deref(r.CacheWrite1h) + deref(r.CacheWrite30m) + deref(r.CacheWrite12h); split > writes {
		writes = split
	}
	return deref(r.Uncached) + deref(r.CacheRead) + writes
}

func deref(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// SessionCost is the total of a session's rows.
type SessionCost struct {
	// Effective and List add up the rows that have a cost. See [Cost].
	Effective float64 `json:"effective_usd"`
	List      float64 `json:"list_usd"`

	Calls int `json:"calls"`
	// Priced rows have a cost, and Partial is how many of those are a floor.
	Priced  int `json:"priced"`
	Partial int `json:"partial"`
	// Unpriced rows add nothing to the totals, though they may have cost
	// something. Failed rows are calls an upstream refused, which aren't billed.
	Unpriced int `json:"unpriced"`
	Failed   int `json:"failed"`
	// UnknownModels names the models behind CostUnknownModel rows, sorted.
	UnknownModels []string `json:"unknown_models,omitempty"`
}

// Exact reports whether the totals are the whole session's cost, rather than a
// floor under it.
func (s SessionCost) Exact() bool { return s.Partial == 0 && s.Unpriced == 0 }

// Session totals a session's rows.
func (t *PriceTable) Session(rows []Row) SessionCost {
	var s SessionCost
	for _, row := range rows {
		s.Calls++
		c := t.Cost(row)
		switch {
		case c.Effective != nil:
			s.Priced++
			s.Effective += *c.Effective
			s.List += *c.List
			if slices.Contains(c.Flags, CostPartial) || slices.Contains(c.Flags, CostWriteLifetimeAssumed) {
				s.Partial++
			}
		case row.Status >= 400 && row.Tokens == (Tokens{}):
			s.Failed++
		default:
			s.Unpriced++
			if slices.Contains(c.Flags, CostUnknownModel) && !slices.Contains(s.UnknownModels, row.Model) {
				s.UnknownModels = append(s.UnknownModels, row.Model)
			}
		}
	}
	slices.Sort(s.UnknownModels)
	return s
}

// StepCost is what the calls made during one todo step add up to.
type StepCost struct {
	// Step is the step's text. It is empty for calls made with no step in progress.
	Step string `json:"step"`
	SessionCost
}

// Steps totals a session's rows by todo step, in the order the steps first came up.
// Between them they cover every row, so they add up to [PriceTable.Session].
func (t *PriceTable) Steps(rows []Row) []StepCost {
	var order []string
	groups := map[string][]Row{}
	for _, row := range rows {
		if _, seen := groups[row.Step]; !seen {
			order = append(order, row.Step)
		}
		groups[row.Step] = append(groups[row.Step], row)
	}
	out := make([]StepCost, len(order))
	for i, step := range order {
		out[i] = StepCost{Step: step, SessionCost: t.Session(groups[step])}
	}
	return out
}
