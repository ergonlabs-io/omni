package daemon

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/ergonlabs-io/omni/internal/audit"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// auditState is where the audit tap keeps its place in each log.
const auditState = "audit-state.json"

// startAudit starts the audit export if omni.conf's [audit] table turns it on, and
// returns what the sessions' logs report to and the function that ends it. With the
// export off, which is the default, it does nothing and the hook is nil. A trail that
// can't start is logged, and the daemon runs without it: a session must not depend on
// somebody's collector. Stopping flushes what can be flushed in a few seconds.
func startAudit(ctx context.Context, home string, models Models, secrets *tools.Secrets, store sessionlog.Store, logger *log.Logger) (func(event.SessionID), func()) {
	cfg := models.Audit()
	if !cfg.Enabled || (cfg.OTLPEndpoint == "" && cfg.JSONLDir == "") {
		return nil, func() {}
	}
	device, _, _ := identity.DeviceName(home)
	x, err := audit.New(audit.Options{
		Settings: audit.Settings{OTLPEndpoint: cfg.OTLPEndpoint, JSONLDir: cfg.JSONLDir, JSONLRotateBytes: cfg.JSONLRotateBytes,
			JSONLDaily: cfg.JSONLDaily, IncludeContent: cfg.IncludeContent, BufferEvents: cfg.BufferEvents},
		Device: device, Redact: secrets.Redact, Logf: logger.Printf,
	})
	if err != nil {
		logger.Printf("audit export is off: %v", err)
		return nil, func() {}
	}
	tap := audit.NewTap(store, x, cfg.IncludeContent, filepath.Join(home, auditState), logger.Printf, nil)
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go tap.Run(runCtx)
	logger.Printf("audit export is on (content %s)", map[bool]string{true: "included", false: "excluded"}[cfg.IncludeContent])
	return tap.Touched, func() {
		cancel()
		tap.Wait()
		flush, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = x.Close(flush)
		if n := x.Dropped(); n > 0 {
			logger.Printf("audit: %d events were dropped in all", n)
		}
	}
}
