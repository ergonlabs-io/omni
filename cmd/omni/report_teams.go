package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/project"
)

// orgTeams is how this device's org policy maps work to teams. A device with no org,
// or a policy with no teams, has none to report by; one whose policy can't be trusted
// has an answer nobody should rely on, so it is an error as it is everywhere else.
func orgTeams(home string) (*ledger.Chargeback, error) {
	st := org.Load(org.System(home))
	switch {
	case st.Err != nil:
		return nil, &failure{code: exitConfig, msg: st.Err.Error()}
	case st.Policy == nil || len(st.Policy.Teams) == 0:
		return nil, &failure{code: reportUsage, msg: "--by team needs an organization policy with [[teams]]; this device has none"}
	}
	names, err := peerNames(home, time.Now())
	if err != nil {
		return nil, err
	}
	teams, err := canonicalTeams(st.Policy.Teams)
	if err != nil {
		return nil, err
	}
	c := ledger.NewChargeback(teams, names)
	// The policy can't tell that a fingerprint and a name are one device; this can.
	if conflicts := c.PeerConflicts(); len(conflicts) > 0 {
		return nil, &failure{code: exitConfig, msg: "the organization policy's teams overlap: " + strings.Join(conflicts, "; ")}
	}
	return c, nil
}

// canonicalTeams spells each team's folder patterns the way session folders are
// spelled: the part before the first wildcard is resolved, so /tmp/x is
// /private/tmp/x where it is.
func canonicalTeams(in []org.Team) ([]org.Team, error) {
	out := make([]org.Team, len(in))
	for i, t := range in {
		out[i] = t
		out[i].Projects = nil
		for _, v := range t.Projects {
			if !strings.HasPrefix(v, "/") {
				out[i].Projects = append(out[i].Projects, v)
				continue
			}
			segs := strings.Split(strings.TrimPrefix(v, "/"), "/")
			n := slices.IndexFunc(segs, func(s string) bool { return strings.ContainsAny(s, "*?[") })
			if n < 0 {
				n = len(segs)
			}
			base, err := project.Canonical("/" + strings.Join(segs[:n], "/"))
			if err != nil {
				return nil, fmt.Errorf("team %q: %w", t.Name, err)
			}
			out[i].Projects = append(out[i].Projects, filepath.Join(append([]string{base}, segs[n:]...)...))
		}
	}
	return out, nil
}

// peerNames is this device's name for each live pin for each paired peer, by fingerprint, so a team can
// list a device by name. It reads the pins where they are and makes none: a device
// that has paired with nothing has none.
func peerNames(home string, now time.Time) (map[string]string, error) {
	if _, err := os.Stat(filepath.Join(identity.KeyDir(home), "peers")); err != nil {
		return nil, nil
	}
	pins, err := peerproto.OpenPinnedPeers(home)
	if err != nil {
		return nil, fmt.Errorf("paired devices can't be read, so a team's peers can't be told by name: %w", err)
	}
	list, err := pins.List()
	if err != nil {
		return nil, fmt.Errorf("paired devices can't be read, so a team's peers can't be told by name: %w", err)
	}
	return liveNames(list, now), nil
}

// liveNames are the names of the pins that are live. A name is this device's own
// label, and a revoked, replaced or expired pin's is nobody's: a new device given the
// same name would otherwise be charged as the old one.
func liveNames(list []peerproto.Peer, now time.Time) map[string]string {
	names := map[string]string{}
	for _, p := range list {
		if p.Live(now) && p.Name != "" {
			names[identity.Fingerprint(p.Identity)] = p.Name
		}
	}
	return names
}

// printReportBudget is a team's standing under its totals.
func printReportBudget(w io.Writer, g reportGroup) {
	b := g.Budget
	if b == nil {
		return
	}
	spent := reportDollars(&b.SpentUSD, !b.Complete)
	left := fmt.Sprintf("$%.4f left", b.RemainingUSD)
	if b.RemainingUSD < 0 {
		left = fmt.Sprintf("$%.4f over", -b.RemainingUSD)
	}
	writeReportText(w, fmt.Sprintf("  budget %s: %s of $%d, %s, %s", b.Month, spent, b.BudgetUSD, left, b.Status))
}
