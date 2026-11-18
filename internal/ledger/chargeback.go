package ledger

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// Chargeback maps work to the org's teams, so spend can be reported by team and held
// against the team's budget. It only reports: nothing here stops a call.
//
// A piece of work belongs to the first team, in the policy's order, that claims its
// project (by ID, or by a folder pattern matching one it could write in), and failing
// that the first that claims the device that asked for it. The project is where the
// work ran, so a team's own projects stay its own whoever asks.
type Chargeback struct {
	teams []org.Team
	// names are the live paired devices' names, by fingerprint, so a team can list a
	// device the way a person knows it. A name is this device's own label for a device:
	// the same name on another device can be another peer.
	names map[string]string
}

// NewChargeback maps to teams. peerNames is this device's name for each live paired
// peer, by fingerprint; it may be nil, and then only fingerprints match.
func NewChargeback(teams []org.Team, peerNames map[string]string) *Chargeback {
	return &Chargeback{teams: teams, names: peerNames}
}

// Teams are the teams in the order the policy declares them.
func (c *Chargeback) Teams() []org.Team { return c.teams }

// Team is the team some work belongs to, and false when none claims it. project is
// the session's project ID, folders the canonical paths it could write, and peer the
// fingerprint of the device that asked for it, if one did.
func (c *Chargeback) Team(project string, folders []string, peer string) (string, bool) {
	for _, t := range c.teams {
		if project != "" && slices.Contains(t.Projects, project) {
			return t.Name, true
		}
		for _, pat := range t.Projects {
			if pat == "" || pat[0] != '/' {
				continue
			}
			if slices.ContainsFunc(folders, func(f string) bool { return org.MatchPath(pat, f) }) {
				return t.Name, true
			}
		}
	}
	if peer != "" {
		for _, t := range c.teams {
			if c.claims(t, peer) {
				return t.Name, true
			}
		}
	}
	return "", false
}

// claims says whether a team lists the peer, by fingerprint or by its name here.
func (c *Chargeback) claims(t org.Team, peer string) bool {
	name := c.names[peer]
	return slices.Contains(t.Peers, peer) || (name != "" && slices.Contains(t.Peers, name))
}

// PeerConflicts are the paired devices that more than one team claims, one by
// fingerprint and another by name: a policy can't know they are one device, so this
// does. Each is a message naming the device and the teams.
func (c *Chargeback) PeerConflicts() []string {
	var out []string
	for _, fp := range slices.Sorted(maps.Keys(c.names)) {
		var owners []string
		for _, t := range c.teams {
			if c.claims(t, fp) {
				owners = append(owners, t.Name)
			}
		}
		if len(owners) > 1 {
			out = append(out, fmt.Sprintf("the device %s (%s) is claimed by teams %s", c.names[fp], fp, strings.Join(owners, " and ")))
		}
	}
	return out
}

// Budget statuses. A team is near its budget from 80% of it, and over it once it has
// spent more than it. Spending exactly the budget leaves nothing, and is near.
const (
	BudgetOK   = "ok"
	BudgetNear = "near"
	BudgetOver = "over"
)

// NearBudgetPercent is where a budget is near.
const NearBudgetPercent = 80

// BudgetStatus says where spent stands against a whole-dollar budget, and what is
// left of it, which is negative when it is over.
func BudgetStatus(spentUSD float64, budgetUSD int64) (status string, remainingUSD float64) {
	budget := float64(budgetUSD)
	remaining := budget - spentUSD
	switch {
	case spentUSD > budget:
		return BudgetOver, remaining
	case spentUSD*100 >= budget*NearBudgetPercent:
		return BudgetNear, remaining
	}
	return BudgetOK, remaining
}

// MonthStart is the first instant of the UTC calendar month t is in, which is when a
// budget starts over; MonthName is how it is written.
func MonthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// MonthName is a UTC month as 2026-11.
func MonthName(t time.Time) string {
	t = t.UTC()
	return fmt.Sprintf("%04d-%02d", t.Year(), int(t.Month()))
}
