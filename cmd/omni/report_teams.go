package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/policy/org"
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
	names, err := peerNames(home)
	if err != nil {
		return nil, err
	}
	return ledger.NewChargeback(st.Policy.Teams, names), nil
}

// peerNames is this device's name for each paired peer, by fingerprint, so a team can
// list a device by name. It reads the pins where they are and makes none: a device
// that has paired with nothing has none.
func peerNames(home string) (map[string]string, error) {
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
	names := map[string]string{}
	for _, p := range list {
		names[identity.Fingerprint(p.Identity)] = p.Name
	}
	return names, nil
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
