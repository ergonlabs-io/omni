package daemon

import (
	"context"
	"time"

	"github.com/ergonlabs-io/omni/internal/policy/org"
	"github.com/ergonlabs-io/omni/internal/relay"
)

// orgPolicyEvery is how often a connected relay is asked for the org's policy, which
// has to come well inside the time a policy is good for.
const orgPolicyEvery = 15 * time.Minute

// watchOrgPolicy asks the relay for the org's policy when it connects and every
// orgEvery after, until the connection ends. A device that isn't enrolled never asks.
// The relay is no authority on it: org.Install keeps a policy only if the org's key
// signed it and it isn't older than the one here.
func (l *relayLink) watchOrgPolicy(ctx context.Context, c *relay.Client) {
	opts := l.p.opts
	t := time.NewTicker(opts.orgEvery)
	defer t.Stop()
	for {
		if org.Load(*opts.org).Enrolled {
			l.fetchOrgPolicy(ctx, c)
		}
		select {
		case <-ctx.Done():
			return
		case <-c.Done():
			return
		case <-t.C:
		}
	}
}

func (l *relayLink) fetchOrgPolicy(ctx context.Context, c *relay.Client) {
	opts := l.p.opts
	if opts.orgFetched != nil {
		defer opts.orgFetched()
	}
	ctx, cancel := context.WithTimeout(ctx, opts.sendTimeout)
	defer cancel()
	signed, err := c.OrgPolicy(ctx)
	if err != nil || signed == nil {
		return
	}
	before := org.Load(*opts.org).Policy
	p, err := org.Install(*opts.org, signed)
	if err != nil {
		opts.Log.Warn("org policy from relay refused", "relay", l.url, "reason", err.Error())
		return
	}
	if before == nil || before.Version != p.Version || before.Via != p.Via {
		opts.Log.Info("org policy from relay", "relay", l.url, "org", p.Org, "version", p.Version)
	}
}
