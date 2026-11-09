package benchharness

import "sync"

// DefaultHostedFreeMaxCallsTotal is the campaign-wide call cap a hosted-free run gets
// when --max-calls-total isn't given. OpenRouter's free tier allows 1,000 requests a
// day for the whole account, so a run that stops at 900 leaves room for a retry and
// for anything else using the key. Local and scripted runs have no default.
const DefaultHostedFreeMaxCallsTotal = 900

// CallBudget counts the model calls of a whole campaign, at the gate. Every run's gate
// shares one, so a cap holds across runs and not just within one.
type CallBudget struct {
	mu   sync.Mutex
	max  int
	used int
}

// NewCallBudget makes a budget of max calls, with used already spent (a resumed
// campaign's journal). Zero max is no cap.
func NewCallBudget(max, used int) *CallBudget { return &CallBudget{max: max, used: used} }

// Take spends one call. It reports false, and spends nothing, if the cap is reached.
func (b *CallBudget) Take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.max > 0 && b.used >= b.max {
		return false
	}
	b.used++
	return true
}

// Exhausted says whether no further call can be taken.
func (b *CallBudget) Exhausted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.max > 0 && b.used >= b.max
}

// Used is how many calls have been spent, including those from the journal.
func (b *CallBudget) Used() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// Max is the cap, or zero for none.
func (b *CallBudget) Max() int { return b.max }
