# Re-verifying the ledger price table

The only pricer is `internal/ledger/price.go`, using the embedded
`internal/ledger/prices.json`. Reports never fetch prices. A maintainer performs
this review with network access; the test suite uses synthetic recordings and
never contacts a provider.

1. Read the top-level `version` (the table's last review date) and every price
   row's `effective`, `verified`, `source`, `effective_source`, aliases and notes.
   Use UTC dates in `YYYY-MM-DD` format. Review each dated entry, including
   historical entries, against the pricing that applied during its interval.
2. For **Anthropic**, open each row's own `source` URL (currently the Claude
   pricing documentation). Check uncached input, output, cache reads, 5-minute
   and 1-hour cache writes, fast mode, prompt-size thresholds, long-context
   rates, and any geography multipliers. Check aliases and dated model IDs;
   don't substitute a similarly named model's rates. Use `effective_source`
   (the provider's release notes) to establish when a change took effect.
3. For **OpenAI**, open each row's own `source` URL (currently the API pricing
   documentation). Check standard and fast/priority tiers, long-context
   thresholds and rates, cached input, output, 30-minute and 12-hour cache
   writes where sold, and geography premiums. An absent cache class remains
   `null`/absent, never zero. Use `effective_source` (the provider changelog) to
   establish effective dates. Verify dated snapshots and aliases explicitly.
4. If all prices in an entry remain correct, update only its `verified` date
   after checking it. Historical rates need dated provider evidence or an
   archived provider page; today's price alone doesn't verify an old rate.
   Keep the old verification date if that evidence isn't available. Keep
   `source` pointing to the provider and record any additional evidence in
   `note` or `effective_source`.
5. When a price changes, **append a new dated entry**, copying the model and
   applicable aliases, setting `effective` to the actual start date and
   `verified` to the review date, and recording the provider evidence. Do not
   edit the old rates or effective date. Keep the old entry: the pricer chooses
   the latest effective date at or before each call's timestamp, at midnight
   UTC. If the effective date is uncertain, leave it unresolved rather than
   inventing a date that would reprice historical sessions.
6. Set the top-level `version` to the review date. This describes the table;
   freshness is checked for each **used dated price entry**, not the table as
   a whole. `ledger.PriceFreshnessWindow` is the one documented threshold:
   30 days. A warning is due when the report's newest call is more than that
   duration after the entry's `verified` date at midnight UTC. Re-reading an
   old report later does not itself make prices stale.
7. Run `go test ./internal/ledger` offline with the existing module cache,
   including `TestCostUsesPriceInForceAtTheTime` (which already pins the
   effective-date boundary), and `go test ./cmd/omni -run TestReport`. If
   intentional price changes affect report goldens, regenerate with
   `go test ./cmd/omni -run TestReportGolden -update-report`, inspect every
   changed dollar amount, then rerun without the update flag. Run the normal
   repository checks before merging.

**GPT-5.6 Sol:** its current price is promotional and may end after
**2026-11-21**. Re-check its `source` then. Do not change that price in advance;
if the promotion ends, add a new entry with the confirmed effective date and
retain the promotional entry for old sessions.
