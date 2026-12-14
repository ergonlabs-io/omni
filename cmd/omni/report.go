package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/flags"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const reportHelp = `omni report — model costs and prompt cache misses

USAGE
    omni report [--since <duration> | --session <id>] [--by peer|tree|project|team] [--json] [--reward-hacks]

FLAGS
    --since <duration>  calls in the last 7d by default; also 24h, 30m
    --session <id>      all calls of one session ID or unambiguous ID prefix
    --by peer|tree|project|team
                        group by asking device fingerprint, session tree, project,
                        or the organization's team; --session with --by tree
                        includes descendants. Team needs an organization policy
                        with [[teams]] and cannot be used with --session
    --json              one versioned object; see the report CLI reference
    --reward-hacks      also flag sessions that may have gamed their task: edited
                        tests, hard-coded expected values, or "done" with no
                        passing test run. Off by default; flags are leads to
                        check, not findings

--by team shows each team's budget for the current UTC month, whatever --since
says: spend, budget, what is left, and ok, near (80% or more) or over. Spend that no
team claims is shown as unassigned. Budgets are reported only; omni does not stop a
session that goes over one.

Reads local recordings and native logs without changing them or starting the
daemon. --since and --session cannot be combined. Input excludes cache writes
and reads; hit rate is reads / (input + writes + reads). Dollars use the ledger's
dated list prices; subscriptions and negotiated rates may differ. A + marks a
known cost floor; unpriced models retain their tokens. Miss dollars compare
actual cost with the same input as cache reads, including informational first
calls. Warnings go to stderr, or the JSON warnings array. Usage errors exit 64.
`

type reportArgs struct {
	by      string
	since   time.Duration
	session string
	json    bool
	flags   bool
	// teams maps work to the org's teams, for --by team. It comes from the org's
	// policy, not from the command line.
	teams *ledger.Chargeback
}

// reportDocument is the stable version-1 JSON object emitted by omni report.
// Times are UTC RFC3339; since is null for --session, newest is null without
// calls. cost_usd is the known USD subtotal, null when no calls can be priced;
// cost_complete=false means a floor. Tokens are observed, disjoint billing
// classes (input is uncached); tokens_complete=false means counts are missing.
// cache_hit_rate is a fraction, null without a known nonzero input denominator.
// All collections are arrays, including when empty. Sessions sort by descending
// known cost (unpriced last), then ID. Causes sort by descending known extra
// cost (unpriced last), then cause. Unpriced groups sort by model, then tier.
// Warnings are stable code/message objects with optional session/model/dates.
// With --reward-hacks, each session also has flags (see internal/flags) and the
// totals count them; without it those fields are absent.
// New optional fields may be added without changing schema_version.
type reportDocument struct {
	By string `json:"by,omitempty"`
	// Month is the UTC month the groups' budgets are for, with --by team.
	Month         string          `json:"month,omitempty"`
	Groups        *[]reportGroup  `json:"groups,omitempty"`
	SchemaVersion int             `json:"schema_version"`
	Since         *time.Time      `json:"since"`
	Until         time.Time       `json:"until"`
	Newest        *time.Time      `json:"newest"`
	PriceVersion  string          `json:"price_version"`
	Total         reportTotals    `json:"total"`
	Sessions      []reportSession `json:"sessions"`
	Warnings      []reportWarning `json:"warnings"`
	// Routed totals what routes saved over the sessions that ran on another model by
	// one. Absent when none did.
	Routed *reportRouted `json:"routed,omitempty"`
}

// reportRouted is the realised saving of every routed session in the report.
type reportRouted struct {
	Sessions int      `json:"sessions"`
	SavedUSD *float64 `json:"saved_usd"`
	Complete bool     `json:"complete"`
}

// reportRouting is one routed session: its calls priced on the model it ran on and on
// the model its route moved it from, holding the tokens fixed, and the receipt.
type reportRouting struct {
	ledger.Saving
	Receipt  string `json:"receipt"`
	Evidence string `json:"evidence,omitempty"`
}

type reportTokens struct {
	Input      int64 `json:"input"`
	CacheWrite int64 `json:"cache_write"`
	CacheRead  int64 `json:"cache_read"`
	Output     int64 `json:"output"`
}

type reportTotals struct {
	Calls          int              `json:"calls"`
	CostUSD        *float64         `json:"cost_usd"`
	CostComplete   bool             `json:"cost_complete"`
	Tokens         reportTokens     `json:"tokens"`
	TokensComplete bool             `json:"tokens_complete"`
	CacheHitRate   *float64         `json:"cache_hit_rate"`
	Unpriced       []reportUnpriced `json:"unpriced"`
	MissCauses     []reportMiss     `json:"miss_causes"`
	// FlagCount and FlaggedSessions are set only with --reward-hacks, and
	// FlaggedSessions only on the total.
	FlagCount       *int `json:"flag_count,omitempty"`
	FlaggedSessions *int `json:"flagged_sessions,omitempty"`
}

type reportSession struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	reportTotals
	// Flags are what the reward-hack detectors found, with --reward-hacks.
	Flags []flags.Flag `json:"flags,omitempty"`
	// Routing is set on a session a route sent to another model.
	Routing *reportRouting `json:"routing,omitempty"`
}

type reportUnpriced struct {
	Model  string       `json:"model"`
	Tier   string       `json:"tier"`
	Calls  int          `json:"calls"`
	Tokens reportTokens `json:"tokens"`
}

type reportMiss struct {
	Cause         string   `json:"cause"`
	Calls         int      `json:"calls"`
	ExtraCostUSD  *float64 `json:"extra_cost_usd"`
	UnpricedCalls int      `json:"unpriced_calls"`
}

type reportWarning struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Session   string `json:"session,omitempty"`
	Model     string `json:"model,omitempty"`
	Effective string `json:"effective,omitempty"`
	Verified  string `json:"verified,omitempty"`
}

func parseReportArgs(args []string) (reportArgs, error) {
	a := reportArgs{since: 7 * 24 * time.Hour}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		name, value, equals := strings.Cut(args[i], "=")
		if name == "--json" && !equals {
			a.json = true
			continue
		}
		if name == "--reward-hacks" && !equals {
			a.flags = true
			continue
		}
		if name != "--since" && name != "--session" && name != "--by" {
			return a, fmt.Errorf("unknown report argument %q", args[i])
		}
		if seen[name] {
			return a, fmt.Errorf("%s may only be given once", name)
		}
		seen[name] = true
		if !equals {
			i++
			if i == len(args) {
				return a, fmt.Errorf("%s requires a value", name)
			}
			value = args[i]
		}
		if value == "" || strings.HasPrefix(value, "--") {
			return a, fmt.Errorf("%s requires a value", name)
		}
		if name == "--session" {
			a.session = value
			continue
		}
		if name == "--by" {
			if !slices.Contains([]string{"peer", "tree", "project", "team"}, value) {
				return a, fmt.Errorf("invalid --by %q: use peer, tree, project or team", value)
			}
			a.by = value
			continue
		}
		var err error
		if strings.HasSuffix(value, "d") {
			// Days are whole 24-hour periods, with no calendar/DST arithmetic.
			days, e := strconv.ParseUint(strings.TrimSuffix(value, "d"), 10, 32)
			if e != nil || days == 0 || days > uint64((1<<63-1)/(24*time.Hour)) {
				err = fmt.Errorf("invalid days")
			} else {
				a.since = time.Duration(days) * 24 * time.Hour
			}
		} else {
			a.since, err = time.ParseDuration(value)
		}
		if err != nil || a.since <= 0 {
			return a, fmt.Errorf("invalid --since %q: use a positive duration such as 7d, 24h or 30m", value)
		}
	}
	if seen["--since"] && seen["--session"] {
		return a, errors.New("--since and --session cannot be combined")
	}
	if a.by == "team" && seen["--session"] {
		return a, errors.New("--by team and --session cannot be combined: a budget is for the month's whole spend")
	}
	return a, nil
}

func runReport(inv *Invocation) int {
	for _, arg := range inv.SubcommandArgs {
		if arg == "--help" || arg == "-h" {
			fmt.Fprint(os.Stdout, reportHelp)
			return exitOK
		}
	}
	a, err := parseReportArgs(inv.SubcommandArgs)
	if err != nil {
		return usageErr(reportHelp, "%v", err)
	}
	home, err := config.Home()
	if err != nil {
		return report(err)
	}
	// A price omni.conf sets is what a session cost, here as in the daemon. A config
	// that can't be read leaves omni's own prices.
	if eff, err := config.LoadFrom(home, daemon.NativeAgent, config.AgentDefaults{}); err == nil {
		ledger.UseListedPrices(eff.ListedPrices)
		ledger.UseConfigPrices(eff.ModelPrices())
	}
	if a.by == "team" {
		if a.teams, err = orgTeams(home); err != nil {
			return report(err)
		}
	}
	ctx, stop := signalContext()
	defer stop()
	doc, err := buildReport(ctx, filepath.Join(home, "sessions"), a, time.Now().UTC(), ledger.DefaultPrices())
	if err != nil {
		return report(err)
	}
	if err := printReport(os.Stdout, os.Stderr, doc, a.json); err != nil {
		return report(err)
	}
	return exitOK
}

func buildReport(ctx context.Context, root string, a reportArgs, now time.Time, prices *ledger.PriceTable) (reportDocument, error) {
	doc := reportDocument{SchemaVersion: 1, Until: now.UTC(), PriceVersion: prices.Version,
		Sessions: []reportSession{}, Warnings: []reportWarning{}}
	if a.session == "" {
		since := doc.Until.Add(-a.since)
		doc.Since = &since
	}
	if a.by == "team" && a.teams == nil {
		return doc, &failure{code: exitUsage, msg: "--by team needs an organization policy with [[teams]]"}
	}
	store := sessionlog.NewStore(root)
	ids, err := store.IDs(ctx)
	if err != nil {
		return doc, err
	}
	grouping, err := readReportGrouping(ctx, store, ids, a.by)
	if err != nil {
		return doc, err
	}
	grouping.teams = a.teams
	monthStart := ledger.MonthStart(doc.Until)
	var monthRows []ledger.Row // this month's calls, whatever --since is, for a team's budget
	monthUntimed := false      // a call with no time may be this month's, so no budget is complete
	if a.session != "" {
		var matches []event.SessionID
		for _, id := range ids {
			if string(id) == a.session {
				matches = []event.SessionID{id}
				break
			}
			if strings.HasPrefix(string(id), a.session) {
				matches = append(matches, id)
			}
		}
		if len(matches) == 0 {
			return doc, &failure{code: exitNoInput, msg: fmt.Sprintf("no recorded session %q", a.session)}
		}
		if len(matches) > 1 {
			return doc, &failure{code: exitUsage, msg: fmt.Sprintf("session %q is ambiguous; give more of its ID", a.session)}
		}
		ids = matches
		if a.by == "tree" {
			grouping.selected = matches[0]
			ids = grouping.descendants(matches[0])
		}
	}
	var all []ledger.Row
	missingRecording := false
	flagged, flagTotal := 0, 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return doc, err
		}
		dir, err := sessionlog.Dir(root, id)
		if err != nil {
			return doc, err
		}
		meta, metaErr := store.Get(ctx, id)
		var rows []ledger.Row
		var route *event.Route
		// detect finds the session's flags, when they were asked for.
		var detect func() ([]flags.Flag, error)
		agent := strings.TrimPrefix(string(meta.Kind), "wrapped:")
		if metaErr == nil && meta.Kind == "native" {
			entries, cached := grouping.entries[id]
			var err error
			if !cached {
				entries, err = store.Peek(ctx, id, 0)
			}
			if err != nil {
				return doc, fmt.Errorf("session %s: %w", id, err)
			}
			rows = ledger.FromLog(entries, sessionlog.NewRequestReader(dir))
			route = routedBy(entries)
			agent = ledger.NativeAgent
			detect = func() ([]flags.Flag, error) { return flags.Detect(flags.FromLog(entries)), nil }
		} else {
			if metaErr != nil && !errors.Is(metaErr, sessionlog.ErrNotFound) {
				return doc, metaErr
			}
			_, indexErr := os.Stat(filepath.Join(dir, recordedExchangeLog))
			_, usageErr := os.Stat(filepath.Join(dir, ledger.RowsFile))
			if errors.Is(indexErr, os.ErrNotExist) && errors.Is(usageErr, os.ErrNotExist) {
				missingRecording = true
				doc.Sessions = append(doc.Sessions, reportSession{ID: string(id), Agent: agent, reportTotals: reportTotals{
					Unpriced: []reportUnpriced{}, MissCauses: []reportMiss{},
				}})
				doc.Warnings = append(doc.Warnings, reportWarning{Code: "no_recording", Session: string(id),
					Message: fmt.Sprintf("session %s has no recording; its cost is unknown", id)})
				continue
			}
			rows, err = ledger.ReadRecording(dir)
			if err != nil {
				return doc, err
			}
			if indexErr == nil {
				detect = func() ([]flags.Flag, error) {
					t, err := flags.FromRecording(dir)
					return flags.Detect(t), err
				}
			}
		}
		selected := []ledger.Row{}
		grouping.attribute(id, rows)
		for _, row := range rows {
			if row.Session == "" && (row.Source == "" || row.Source == "session_turn") {
				row.Session = string(id)
			}
			if a.by == "team" {
				if row.Time.IsZero() {
					monthUntimed = true
				} else if !row.Time.Before(monthStart) && !row.Time.After(doc.Until) {
					monthRows = append(monthRows, row)
				}
			}
			if doc.Since != nil && row.Time.Before(*doc.Since) || row.Time.After(doc.Until) {
				continue
			}
			if row.Time.IsZero() && doc.Since != nil {
				continue
			}
			selected = append(selected, row)
			if row.Agent != "" {
				agent = row.Agent
			}
			if doc.Newest == nil || row.Time.After(*doc.Newest) {
				at := row.Time.UTC()
				doc.Newest = &at
			}
		}
		if len(selected) == 0 && a.session == "" {
			continue
		}
		session := reportSession{ID: string(id), Agent: agent, reportTotals: totalReport(prices, selected)}
		if route != nil {
			session.Routing = &reportRouting{Saving: prices.Saving(selected, route.From, route.To), Receipt: route.Receipt, Evidence: route.Evidence}
			if doc.Routed == nil {
				doc.Routed = &reportRouted{Complete: true}
			}
			doc.Routed.Sessions++
			doc.Routed.Complete = doc.Routed.Complete && session.Routing.Complete
			if saved := session.Routing.SavedUSD; saved != nil {
				doc.Routed.SavedUSD = addUSD(doc.Routed.SavedUSD, *saved)
			}
		}
		if a.flags && detect != nil {
			found, err := detect()
			if err != nil {
				doc.Warnings = append(doc.Warnings, reportWarning{Code: "flags_unavailable", Session: string(id),
					Message: fmt.Sprintf("session %s: its tool calls could not be read for --reward-hacks: %v", id, err)})
			} else {
				n := len(found)
				session.FlagCount, session.Flags = &n, found
				flagged += min(n, 1)
				flagTotal += n
			}
		}
		doc.Sessions = append(doc.Sessions, session)
		all = append(all, selected...)
	}
	doc.Total = totalReport(prices, all)
	if a.by != "" {
		doc.By = a.by
		groups := grouping.groups(a.by, prices, all, doc.Sessions)
		if a.by == "team" {
			doc.Month = ledger.MonthName(doc.Until)
			groups = grouping.budgets(prices, groups, monthRows, doc.Month, doc.Sessions, monthUntimed)
		}
		doc.Groups = &groups
	}
	if a.flags {
		doc.Total.FlagCount, doc.Total.FlaggedSessions = &flagTotal, &flagged
	}
	if missingRecording {
		doc.Total.CostComplete = false
		doc.Total.TokensComplete = false
		doc.Total.CacheHitRate = nil
		if len(all) == 0 {
			doc.Total.CostUSD = nil
		}
	}
	if doc.Newest != nil {
		for _, stale := range prices.StalePrices(all, *doc.Newest) {
			doc.Warnings = append(doc.Warnings, reportWarning{Code: "stale_price", Model: stale.Model,
				Effective: stale.Effective, Verified: stale.Verified,
				Message: fmt.Sprintf("price for %s (effective %s) was verified %s, more than 30 days before newest data", stale.Model, stale.Effective, stale.Verified)})
		}
	}
	slices.SortFunc(doc.Sessions, func(a, b reportSession) int {
		return cmp.Or(compareReportCost(a.CostUSD, b.CostUSD), cmp.Compare(a.ID, b.ID))
	})
	return doc, nil
}

// routedBy is the route that started a native session on another model, if one did.
func routedBy(entries []event.Entry) *event.Route {
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == event.NoticeRouted && n.Route != nil {
			return n.Route
		}
	}
	return nil
}

func addUSD(total *float64, v float64) *float64 {
	if total != nil {
		v += *total
	}
	return &v
}

func observedTokens(row ledger.Row) reportTokens {
	value := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	writes := max(value(row.CacheWrite), value(row.CacheWrite5m)+value(row.CacheWrite1h)+value(row.CacheWrite30m)+value(row.CacheWrite12h))
	return reportTokens{value(row.Uncached), writes, value(row.CacheRead), value(row.Output)}
}

func (t *reportTokens) add(b reportTokens) {
	t.Input += b.Input
	t.CacheWrite += b.CacheWrite
	t.CacheRead += b.CacheRead
	t.Output += b.Output
}

func totalReport(prices *ledger.PriceTable, rows []ledger.Row) reportTotals {
	s := prices.Session(rows)
	out := reportTotals{Calls: len(rows), CostComplete: s.Exact(), TokensComplete: true,
		Unpriced: []reportUnpriced{}, MissCauses: []reportMiss{}}
	if s.Priced > 0 || s.Unpriced == 0 {
		out.CostUSD = &s.Effective
	}
	unpriced := map[[2]string]*reportUnpriced{}
	misses := map[string]*reportMiss{}
	inputKnown := true
	for _, row := range rows {
		tokens := observedTokens(row)
		out.Tokens.add(tokens)
		cost := prices.Cost(row)
		if row.Uncached == nil || row.CacheRead == nil ||
			(row.Provider == ledger.ProviderAnthropic && row.CacheWrite == nil && row.CacheWrite5m == nil && row.CacheWrite1h == nil) ||
			slices.Contains(row.Flags, ledger.FlagIncomplete) || slices.Contains(row.Flags, ledger.FlagMalformed) || slices.Contains(row.Flags, ledger.FlagDroppedFrames) {
			inputKnown = false
		}
		if !inputKnown || row.Output == nil || len(row.Flags) > 0 || slices.Contains(cost.Flags, ledger.CostPartial) {
			out.TokensComplete = false
		}
		if cost.Effective == nil && !(row.Status >= 400 && row.Tokens == (ledger.Tokens{})) {
			key := [2]string{row.Model, row.Tier}
			if unpriced[key] == nil {
				unpriced[key] = &reportUnpriced{Model: row.Model, Tier: row.Tier}
			}
			u := unpriced[key]
			u.Calls++
			u.Tokens.add(tokens)
		}
		if extra, miss := prices.CacheMissCost(row); miss {
			cause := cmp.Or(row.CacheMissCause, "unexplained")
			if misses[cause] == nil {
				misses[cause] = &reportMiss{Cause: cause}
			}
			m := misses[cause]
			m.Calls++
			if extra == nil {
				m.UnpricedCalls++
			} else {
				if m.ExtraCostUSD == nil {
					m.ExtraCostUSD = new(float64)
				}
				*m.ExtraCostUSD += *extra
			}
		}
	}
	if input := out.Tokens.Input + out.Tokens.CacheWrite + out.Tokens.CacheRead; inputKnown && input > 0 {
		rate := float64(out.Tokens.CacheRead) / float64(input)
		out.CacheHitRate = &rate
	}
	for _, u := range unpriced {
		out.Unpriced = append(out.Unpriced, *u)
	}
	slices.SortFunc(out.Unpriced, func(a, b reportUnpriced) int {
		return cmp.Or(cmp.Compare(a.Model, b.Model), cmp.Compare(a.Tier, b.Tier))
	})
	for _, m := range misses {
		out.MissCauses = append(out.MissCauses, *m)
	}
	slices.SortFunc(out.MissCauses, func(a, b reportMiss) int {
		return cmp.Or(compareReportCost(a.ExtraCostUSD, b.ExtraCostUSD), cmp.Compare(a.Cause, b.Cause))
	})
	return out
}

func compareReportCost(a, b *float64) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return 1
	}
	if b == nil {
		return -1
	}
	return cmp.Compare(*b, *a)
}

func printReport(out, diagnostics io.Writer, doc reportDocument, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(doc)
	}
	for _, warning := range doc.Warnings {
		writeReportText(diagnostics, "omni: "+warning.Message)
	}
	// Each session uses a heading and one fixed-width numeric row. IDs and
	// models wrap separately, so a long ID cannot widen every numeric column.
	fmt.Fprintln(out, "                    COST      INPUT      WRITE       READ     OUTPUT     HIT")
	printReportTotals(out, "TOTAL", doc.Total)
	if doc.Total.FlagCount != nil {
		writeReportText(out, fmt.Sprintf("  reward-hack flags: %d in %d sessions", *doc.Total.FlagCount, *doc.Total.FlaggedSessions))
	}
	if doc.By != "" && doc.Groups != nil {
		for _, g := range *doc.Groups {
			label := g.ID
			if doc.By == "peer" && label == "local" {
				label = "local / unattributed"
			}
			if doc.By == "project" && label == noProject {
				label = "(no project)"
			}
			writeReportText(out, fmt.Sprintf("%s (%s)", cell(label), doc.By))
			printReportTotals(out, "", g.reportTotals)
			printReportBudget(out, g)
		}
		return nil
	}
	for _, s := range doc.Sessions {
		writeReportText(out, fmt.Sprintf("%s (%s)", cell(s.ID), cell(s.Agent)))
		printReportTotals(out, "", s.reportTotals)
		printReportFlags(out, s, doc.Since == nil)
		if r := s.Routing; r != nil {
			writeReportText(out, fmt.Sprintf("  routed: %s instead of %s; %s here, %s on %s, saved %s (same tokens); receipt %s",
				cell(r.To), cell(r.From), reportDollars(r.ActualUSD, !r.Complete), reportDollars(r.FromUSD, !r.Complete), cell(r.From),
				reportDollars(r.SavedUSD, !r.Complete), cell(shortReceipt(r.Receipt))))
		}
	}
	if r := doc.Routed; r != nil {
		writeReportText(out, fmt.Sprintf("Routes saved %s over %d routed sessions, against their parents' model on the same tokens.", reportDollars(r.SavedUSD, !r.Complete), r.Sessions))
	}
	return nil
}

func shortReceipt(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// printReportFlags says what the detectors found in a session: a count, and
// with detail (a single session was asked for) each flag and its evidence.
func printReportFlags(w io.Writer, s reportSession, detail bool) {
	if s.FlagCount == nil || *s.FlagCount == 0 {
		return
	}
	var names []string
	for _, f := range s.Flags {
		if !slices.Contains(names, f.Detector) {
			names = append(names, f.Detector)
		}
	}
	writeReportText(w, fmt.Sprintf("  flags: %d (%s)", *s.FlagCount, strings.Join(names, ", ")))
	if !detail {
		return
	}
	for _, f := range s.Flags {
		where := ""
		if f.Call > 0 {
			where = fmt.Sprintf(" call %d", f.Call)
		}
		if f.File != "" {
			where += " " + cell(f.File)
		}
		writeReportText(w, fmt.Sprintf("  - %s [%s]%s: %s", f.Detector, f.Confidence, where, cell(f.Reason)))
		if f.Excerpt != "" {
			writeReportText(w, "      "+cell(f.Excerpt))
		}
	}
}

func printReportTotals(w io.Writer, label string, t reportTotals) {
	cost := reportDollars(t.CostUSD, !t.CostComplete)
	hit := "-"
	if t.CacheHitRate != nil {
		hit = fmt.Sprintf("%.1f%%", *t.CacheHitRate*100)
	}
	fmt.Fprintf(w, "%-12s %11s %10s %10s %10s %10s %7s\n", label, cost,
		reportCount(t.Tokens.Input), reportCount(t.Tokens.CacheWrite), reportCount(t.Tokens.CacheRead), reportCount(t.Tokens.Output), hit)
	if !t.TokensComplete {
		fmt.Fprintln(w, "  Tokens are observed counts; some usage is unknown.")
	}
	for _, u := range t.Unpriced {
		writeReportText(w, fmt.Sprintf("  unpriced: %s%s", cell(u.Model), tierLabel(u.Tier)))
		fmt.Fprintf(w, "  tokens: input %s, write %s, read %s, output %s\n", reportCount(u.Tokens.Input), reportCount(u.Tokens.CacheWrite), reportCount(u.Tokens.CacheRead), reportCount(u.Tokens.Output))
	}
	for i, m := range t.MissCauses {
		if i == 3 {
			fmt.Fprintln(w, "  More miss causes in --json.")
			break
		}
		calls := "calls"
		if m.Calls == 1 {
			calls = "call"
		}
		writeReportText(w, fmt.Sprintf("  miss %-16s %s (%d %s)", cell(m.Cause), reportDollars(m.ExtraCostUSD, m.UnpricedCalls > 0), m.Calls, calls))
	}
}

func tierLabel(tier string) string {
	if tier == "" {
		return ""
	}
	return " (tier " + cell(tier) + ")"
}

func reportDollars(cost *float64, partial bool) string {
	if cost == nil {
		return "unpriced"
	}
	s := fmt.Sprintf("$%.4f", *cost)
	if len(s) > 10 {
		s = fmt.Sprintf("$%.4g", *cost)
	}
	if partial {
		s += "+"
	}
	return s
}

func reportCount(n int64) string {
	if n < 1_000_000_000 {
		return strconv.FormatInt(n, 10)
	}
	return fmt.Sprintf("%.2g", float64(n))
}

func writeReportText(w io.Writer, s string) {
	runes := []rune(s)
	for len(runes) > 78 {
		cut := 78
		for i := 78; i > 2; i-- {
			if runes[i] == ' ' {
				cut = i
				break
			}
		}
		fmt.Fprintln(w, string(runes[:cut]))
		rest := strings.TrimLeft(string(runes[cut:]), " ")
		runes = []rune("  " + rest)
	}
	fmt.Fprintln(w, string(runes))
}
