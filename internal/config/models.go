package config

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/glob"
)

// The values each API takes for reasoning_effort, weakest first.
var (
	AnthropicEfforts = []string{"low", "medium", "high", "xhigh", "max"}
	OpenAIEfforts    = []string{"none", "minimal", "low", "medium", "high", "xhigh"}
)

// reasoningEfforts are the values reasoning_effort takes across providers. Which of
// them a model takes is the session's to find out: a glob can span providers.
var reasoningEfforts = func() []string {
	all := slices.Clone(OpenAIEfforts)
	for _, e := range AnthropicEfforts {
		if !slices.Contains(all, e) {
			all = append(all, e)
		}
	}
	return all
}()

// ModelRule is one [models.<glob>] table, with provenance per key. A key the table
// doesn't set has an empty Source.
//
// Unlike a [[route]] these are a TOML table and have no order, so the most specific
// glob that sets a key wins it. See moreSpecific.
type ModelRule struct {
	ContextWindow   Value[int64]
	MaxOutputTokens Value[int]
	ReasoningEffort Value[string]
	Thinking        Value[bool]
	Images          Value[bool]
	// The table's price, in dollars per million tokens. See ModelPrice.
	PriceInput      Value[float64]
	PriceOutput     Value[float64]
	PriceCacheRead  Value[float64]
	PriceCacheWrite Value[float64]
}

// source is where the table was set, for an issue about the table itself.
func (r ModelRule) source() string {
	return cmp.Or(r.ContextWindow.Source, r.MaxOutputTokens.Source, r.ReasoningEffort.Source, r.Thinking.Source, r.Images.Source,
		r.PriceInput.Source, r.PriceOutput.Source, r.PriceCacheRead.Source, r.PriceCacheWrite.Source)
}

// priceKey is one of a table's price keys and its value.
type priceKey struct {
	key string
	v   *Value[float64]
}

// prices are the table's price keys, in the order config show lists them.
func (r *ModelRule) prices() []priceKey {
	return []priceKey{
		{"price_input", &r.PriceInput},
		{"price_output", &r.PriceOutput},
		{"price_cache_read", &r.PriceCacheRead},
		{"price_cache_write", &r.PriceCacheWrite},
	}
}

// pricesSome reports whether the table sets any price key.
func (r ModelRule) pricesSome() bool {
	for _, p := range r.prices() {
		if p.v.Source != "" {
			return true
		}
	}
	return false
}

// ModelPrice is what a person said a model costs, in dollars per million tokens, from
// a [models.<glob>] table's price_* keys. It takes the place of omni's own price for
// every model the glob matches, on every date. A nil cache rate means the model's
// tokens of that class aren't sold, so a call that has some is priced as a floor.
type ModelPrice struct {
	Glob       string
	Input      float64
	Output     float64
	CacheRead  *float64
	CacheWrite *float64
	Source     string
}

// ModelPrices are the prices [models] sets, most specific glob first, which is the
// order they apply in. A price is a whole table's: one glob's price_input never goes
// with another's price_output.
func (e *Effective) ModelPrices() []ModelPrice {
	var out []ModelPrice
	for _, pattern := range slices.SortedFunc(maps.Keys(e.Models), moreSpecific) {
		r := e.Models[pattern]
		if r.PriceInput.Source == "" || r.PriceOutput.Source == "" {
			continue // checkModels says why
		}
		p := ModelPrice{Glob: pattern, Input: r.PriceInput.V, Output: r.PriceOutput.V, Source: r.PriceInput.Source}
		if r.PriceCacheRead.Source != "" {
			v := r.PriceCacheRead.V
			p.CacheRead = &v
		}
		if r.PriceCacheWrite.Source != "" {
			v := r.PriceCacheWrite.V
			p.CacheWrite = &v
		}
		out = append(out, p)
	}
	return out
}

// ModelSettings is what [models] says about one model. A zero field means nothing
// does, and the session keeps its default.
type ModelSettings struct {
	ContextWindow   int64
	MaxOutputTokens int
	ReasoningEffort string
	// Thinking says whether a model that takes adaptive thinking is asked for it. Nil
	// leaves it on.
	Thinking *bool
	// Images says whether the model takes images. Nil leaves it to what omni knows
	// of the name.
	Images *bool
}

// moreSpecific orders globs, most specific first: the one with more literal
// characters, then the one with fewer wildcards, so a name beats the same name with a
// `*` on it, then the first by byte order, so a tie resolves the same way every run.
func moreSpecific(a, b string) int {
	literals := func(s string) int { return len(s) - wildcards(s) }
	return cmp.Or(
		cmp.Compare(literals(b), literals(a)),
		cmp.Compare(wildcards(a), wildcards(b)),
		cmp.Compare(a, b),
	)
}

func wildcards(s string) int { return strings.Count(s, "*") + strings.Count(s, "?") }

// ModelSettings resolves [models] for one model, a key at a time: a specific table
// that doesn't set a key leaves it to a broader one.
func (e *Effective) ModelSettings(model string) ModelSettings {
	var out ModelSettings
	for _, pattern := range slices.SortedFunc(maps.Keys(e.Models), moreSpecific) {
		if !glob.Match(pattern, model) {
			continue
		}
		r := e.Models[pattern]
		if out.ContextWindow == 0 {
			out.ContextWindow = r.ContextWindow.V
		}
		if out.MaxOutputTokens == 0 {
			out.MaxOutputTokens = r.MaxOutputTokens.V
		}
		if out.ReasoningEffort == "" {
			out.ReasoningEffort = r.ReasoningEffort.V
		}
		if out.Thinking == nil && r.Thinking.Source != "" {
			on := r.Thinking.V
			out.Thinking = &on
		}
		if out.Images == nil && r.Images.Source != "" {
			takes := r.Images.V
			out.Images = &takes
		}
	}
	return out
}

// TakesImages says whether model can be shown pictures on the backend named, "" for
// a provider's own API: [models] in a person's config says, and otherwise the
// gateway's own list does. Nil means neither says, which leaves it to the model's name.
func (e *Effective) TakesImages(backend, model string) *bool {
	if set := e.ModelSettings(model); set.Images != nil {
		return set.Images
	}
	if takes, ok := e.Backends.V[backend].Sees[model]; ok {
		return &takes
	}
	return nil
}

// applyModels overlays [models] tables onto e, a key at a time. A bad value leaves
// whatever was there.
func applyModels(e *Effective, tables map[string]rawModel, loc locator, issues *[]Issue) {
	for _, pattern := range slices.Sorted(maps.Keys(tables)) {
		r := tables[pattern]
		base := "models." + pattern + "."
		rule := e.Models[pattern]
		if r.ContextWindow != nil {
			if atLeast(*r.ContextWindow, 1, base+"context_window", loc, issues) {
				rule.ContextWindow = Value[int64]{*r.ContextWindow, loc(base + "context_window")}
			}
		}
		if r.MaxOutputTokens != nil {
			if atLeast(*r.MaxOutputTokens, 1, base+"max_output_tokens", loc, issues) {
				rule.MaxOutputTokens = Value[int]{*r.MaxOutputTokens, loc(base + "max_output_tokens")}
			}
		}
		if r.ReasoningEffort != nil {
			path := base + "reasoning_effort"
			if slices.Contains(reasoningEfforts, *r.ReasoningEffort) {
				rule.ReasoningEffort = Value[string]{*r.ReasoningEffort, loc(path)}
			} else {
				*issues = append(*issues, Issue{
					Path:    path,
					Message: fmt.Sprintf("invalid reasoning_effort %q (want one of %s)", *r.ReasoningEffort, strings.Join(reasoningEfforts, ", ")),
					Source:  loc(path),
					Level:   LevelError,
				})
			}
		}
		if r.Thinking != nil {
			rule.Thinking = Value[bool]{*r.Thinking, loc(base + "thinking")}
		}
		if r.Images != nil {
			rule.Images = Value[bool]{*r.Images, loc(base + "images")}
		}
		raw := map[string]*float64{
			"price_input": r.PriceInput, "price_output": r.PriceOutput,
			"price_cache_read": r.PriceCacheRead, "price_cache_write": r.PriceCacheWrite,
		}
		for _, p := range rule.prices() {
			v := raw[p.key]
			if v == nil {
				continue
			}
			path := base + p.key
			if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > maxPrice {
				*issues = append(*issues, Issue{
					Path:    path,
					Message: fmt.Sprintf("%s %v is out of range (want dollars per million tokens, from 0 to %d)", p.key, *v, maxPrice),
					Source:  loc(path),
					Level:   LevelError,
				})
				continue
			}
			*p.v = Value[float64]{*v, loc(path)}
		}
		e.Models[pattern] = rule
	}
}

// maxPrice bounds a price key, in dollars per million tokens: far above any model's,
// and low enough that a slip of the keyboard is caught.
const maxPrice = 10000

// checkModels rejects a table whose reply wouldn't fit in its window, which would
// have a session compacting before every request, and a price with no input or no
// output rate, which would price a call at less than it cost.
func checkModels(e *Effective) {
	for _, pattern := range slices.Sorted(maps.Keys(e.Models)) {
		r := e.Models[pattern]
		if r.pricesSome() {
			for _, p := range r.prices()[:2] {
				if p.v.Source != "" {
					continue
				}
				e.checkIssues = append(e.checkIssues, Issue{
					Path:    "models." + pattern + "." + p.key,
					Message: fmt.Sprintf("a price for %q needs both price_input and price_output, and has no %s, so omni's own price stands", pattern, p.key),
					Source:  r.source(),
					Level:   LevelError,
				})
			}
		}
		if r.ContextWindow.V == 0 || int64(r.MaxOutputTokens.V) < r.ContextWindow.V {
			continue
		}
		e.checkIssues = append(e.checkIssues, Issue{
			Path: "models." + pattern + ".max_output_tokens",
			Message: fmt.Sprintf("max_output_tokens %d doesn't fit in context_window %d",
				r.MaxOutputTokens.V, r.ContextWindow.V),
			Source: r.MaxOutputTokens.Source,
			Level:  LevelError,
		})
	}
}

// ModelNotes says which of the models config names have no context_window, and so
// run on the default. That is fine for a model it suits, so these aren't problems
// with the config: only `config check` prints them, and not every launch.
func (e *Effective) ModelNotes() []Issue {
	named := []struct {
		path, model, source string
	}{
		{"native.model", e.NativeModel.V, e.NativeModel.Source},
		{"native.subagent_model", e.NativeSubagentModel.V, e.NativeSubagentModel.Source},
	}
	if b, ok := e.Backends.V[e.NativeBackend.V]; ok && e.NativeModel.V == "" {
		named[0] = struct{ path, model, source string }{"native.model", b.Model, b.Source}
	}
	var notes []Issue
	for _, n := range named {
		if n.model == "" || e.ModelSettings(n.model).ContextWindow != 0 {
			continue
		}
		notes = append(notes, Issue{
			Path: n.path,
			Message: fmt.Sprintf("no [models] table gives %q a context_window, so its sessions assume %d tokens",
				n.model, DefaultContextWindow),
			Source: n.source,
			Level:  LevelWarning,
		})
	}
	return notes
}
