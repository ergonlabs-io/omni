package benchharness

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// DefaultHostedFreeMaxCallsTotal is the campaign-wide call cap a hosted-free run gets
// when --max-calls-total isn't given. OpenRouter's free tier allows 1,000 requests a
// day for the whole account, so a run that stops at 900 leaves room for a retry and
// for anything else using the key. Local and scripted runs have no default.
const DefaultHostedFreeMaxCallsTotal = 900

// CallBudget counts the model calls of a whole campaign, at the gate. Every run's gate
// shares one, so a cap holds across runs and not just within one. It can also hold
// the campaign's spend (see [CallBudget.HoldSpend]).
type CallBudget struct {
	mu   sync.Mutex
	max  int
	used int

	// Spend, if held: the cap, the dearest a call can be, what the campaign's
	// calls have cost so far, and the calls that may not be on the meter yet.
	spendCap float64
	perCall  float64
	spent    func() float64
	open     int
	spendHit bool
	settle   time.Duration
}

// NewCallBudget makes a budget of max calls, with used already spent (a resumed
// campaign's journal). Zero max is no cap.
func NewCallBudget(max, used int) *CallBudget { return &CallBudget{max: max, used: used} }

// HoldSpend holds the campaign to capUSD. spent says what its calls have cost so far,
// read from what the recorder wrote; perCall is the dearest one call can be. A call
// is a cost the meter can't see until its response is recorded, so each call taken
// counts as perCall from Take until a while after [CallBudget.Done]. A call starts
// only if what is spent, plus every call that may not be on the meter yet, plus this
// one, all at perCall, fits under the cap. So the campaign never spends more than the
// cap, however many runs it has going, unless a call costs more than perCall.
func (b *CallBudget) HoldSpend(capUSD, perCall float64, spent func() float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spendCap, b.perCall, b.spent, b.settle = capUSD, perCall, spent, usageSettle+2*time.Second
}

// Take spends one call. It reports false, and spends nothing, if the call cap is
// reached or the call might take spend past its cap.
func (b *CallBudget) Take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max > 0 && b.used >= b.max {
		return false
	}
	if b.spendCap > 0 {
		if b.spendHit || b.spent()+float64(b.open+1)*b.perCall > b.spendCap {
			b.spendHit = true
			return false
		}
		b.open++
	}
	b.used++
	return true
}

// Done says a call taken has had its response, so its cost will soon be on the
// meter. It stays counted at the dearest until the recorder has had time to write it.
func (b *CallBudget) Done() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.spendCap <= 0 {
		return
	}
	time.AfterFunc(b.settle, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.open--
	})
}

// Exhausted says whether no further call can be taken.
func (b *CallBudget) Exhausted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.max > 0 && b.used >= b.max || b.spendHit
}

// Why says which cap was reached, for a refusal.
func (b *CallBudget) Why() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.spendHit {
		return fmt.Sprintf("the campaign is held to $%.2f of model spend, and another call could take it past that", b.spendCap)
	}
	return fmt.Sprintf("the campaign is held to %d model calls in all, and has made them", b.max)
}

// SpendHit says the spend cap stopped the campaign.
func (b *CallBudget) SpendHit() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spendHit
}

// Used is how many calls have been spent, including those from the journal.
func (b *CallBudget) Used() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// Max is the cap, or zero for none.
func (b *CallBudget) Max() int { return b.max }

// SpendMeter prices what a campaign's calls have cost, from the rows the recorder
// writes into each run's wire folder as each response finishes. Every attempt of every
// run counts, a resumed campaign's earlier runs and ones cut short included, because
// each was paid for. A refusal with no usage costs nothing; any other row with no
// price counts as the dearest call.
type SpendMeter struct {
	Out     string
	Prices  *ledger.PriceTable
	PerCall float64

	mu    sync.Mutex
	files map[string]meteredFile
}

type meteredFile struct {
	size int64
	cost float64
}

// Spent is what the campaign's calls have cost so far. A file is read again only
// when it has grown.
func (m *SpendMeter) Spent() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = map[string]meteredFile{}
	}
	paths, _ := filepath.Glob(filepath.Join(m.Out, "runs", "*", "*", "*", "wire", "*", ledger.RowsFile))
	total := 0.0
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		f, ok := m.files[p]
		if !ok || f.size != info.Size() {
			rows, err := readRows(p)
			if err != nil {
				continue
			}
			f = meteredFile{size: info.Size()}
			for _, row := range rows {
				if row.Tokens == (ledger.Tokens{}) && row.Status >= 400 {
					continue // refused, a rate limit say, and not billed
				}
				c := m.Prices.Cost(row)
				switch {
				case c.Effective != nil:
					f.cost += *c.Effective
				case c.List != nil:
					f.cost += *c.List
				default:
					f.cost += m.PerCall
				}
			}
			m.files[p] = f
		}
		total += f.cost
	}
	return total
}
