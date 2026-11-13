package benchharness

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// A daily quota is a rate limit that waiting can't mend within a run. OpenRouter's free
// tier answers 429 with a code like free-models-per-day-high-balance once the day's 1,000
// requests are gone, and every call after that gets the same until the next UTC
// midnight. Holding such a call only burns the run's deadline, so the gate refuses it.
const (
	// quotaMinReset is how far off a reset has to be for "Remaining: 0" alone to mean a
	// daily quota. A per-minute limit resets sooner and is waited out as before.
	quotaMinReset = 10 * time.Minute
	quotaCode     = "free-models-per-day"
)

// StatusQuota is a run stopped because the provider's daily quota is used up. Like
// StatusCallCap it is not a failure, is never scored, and is redone on a resume.
const StatusQuota = "quota-exhausted"

// QuotaReason is what a refused call's note and a stopped run's record say.
const QuotaReason = "quota_exhausted"

// quotaExhausted says whether a 429's headers and body mean a daily quota, and when it
// resets. reset is the zero time if the response didn't say.
func quotaExhausted(h http.Header, body []byte, now time.Time) (reset time.Time, ok bool) {
	if ms, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64); err == nil && ms > 0 {
		reset = time.UnixMilli(ms)
	}
	if strings.Contains(string(body), quotaCode) {
		return reset, true
	}
	if strings.TrimSpace(h.Get("X-RateLimit-Remaining")) == "0" && !reset.IsZero() && reset.Sub(now) > quotaMinReset {
		return reset, true
	}
	return time.Time{}, false
}

// QuotaMessage tells a person when the quota comes back, in local time and in UTC.
func QuotaMessage(reset time.Time) string {
	if reset.IsZero() {
		return "the provider's daily quota is used up, and it didn't say when it resets (OpenRouter's free tier resets at 00:00 UTC)"
	}
	return fmt.Sprintf("the provider's daily quota is used up. It resets at %s (%s)",
		reset.Local().Format("2006-01-02 15:04 MST"), reset.UTC().Format("2006-01-02 15:04 UTC"))
}

func quotaWhy(reset time.Time) string { return QuotaReason + ": " + QuotaMessage(reset) }

// Quota is closed when the provider's daily quota stopped this run.
func (g *Gate) Quota() <-chan struct{} {
	g.quotaOnce.Do(func() { g.quotaC = make(chan struct{}) })
	return g.quotaC
}

func (g *Gate) quotaHit(reset time.Time) {
	g.Quota()
	g.mu.Lock()
	first := !g.quota
	g.quota = true
	g.quotaReset = reset
	if first {
		g.recordRefusal(quotaWhy(reset))
	}
	g.mu.Unlock()
	if first {
		close(g.quotaC)
	}
}
