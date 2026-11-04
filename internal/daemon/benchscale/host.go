package main

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// newHost is how a launch process takes a session's writer, from the daemon's saved
// summaries if summaries names them.
func newHost(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease, summaries string) (*api.Host, error) {
	return api.NewHostFrom(ctx, id, log, lease, summaries)
}

// summaryFile is where the daemon on home saves its summaries.
func summaryFile(home string) string { return daemon.SummaryFile(home) }
