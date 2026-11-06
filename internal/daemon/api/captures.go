package api

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// DefaultCaptureRetention is how long a capture is kept when nothing says otherwise:
// config.DefaultCaptureRetentionDays.
const DefaultCaptureRetention = 7 * 24 * time.Hour

// capturesExpired marks a session some of whose captures have gone, so the stored
// requests that carried them to its model have to go too, once nothing runs it. It
// is in the captures folder, so it goes when the session does.
const capturesExpired = ".expired"

// CaptureSweep is what one sweep of captures removed.
type CaptureSweep struct {
	Captures int // capture files
	Requests int // sessions whose stored requests went with them
}

func (s *Server) captureRetention() time.Duration {
	keep := DefaultCaptureRetention
	if s.cfg.CaptureRetention != nil {
		if r := s.cfg.CaptureRetention(); r >= 0 {
			keep = r
		}
	}
	if r, on := s.retention(); on {
		keep = min(keep, r)
	}
	return keep
}

// SweepCaptures removes every capture older than the capture retention, and the
// stored requests of each session that had one, as they carried it to the model.
//
// A capture goes whatever the session is doing: its model is told it has gone, and
// can read the page again. A session's stored requests go only once nothing runs or
// follows it, as a writer adds to them; until then the session is marked, and the
// next sweep finishes. With a retention of 0 a session's captures go as soon as
// nothing runs it, and not before.
//
// A session can't resume from the requests that are gone: its next request is built
// from the log as always, with each capture that went in omni's words instead.
func (s *Server) SweepCaptures(ctx context.Context) (CaptureSweep, error) {
	var out CaptureSweep
	if s.cfg.SessionFiles == "" {
		return out, nil
	}
	keep := s.captureRetention()
	cutoff := s.now().Add(-keep)
	all, err := s.cfg.Sessions.List(ctx, event.SessionFilter{})
	if err != nil {
		return out, err
	}
	var errs []error
	for _, meta := range all {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		n, swept, err := s.sweepSession(ctx, meta.ID, cutoff, keep == 0)
		out.Captures += n
		if swept {
			out.Requests++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return out, errors.Join(errs...)
}

// sweepSession is SweepCaptures for one session. swept says its stored requests went.
func (s *Server) sweepSession(ctx context.Context, id event.SessionID, cutoff time.Time, whenIdle bool) (removed int, swept bool, err error) {
	dir, err := sessionlog.Dir(s.cfg.SessionFiles, id)
	if err != nil {
		return 0, false, nil
	}
	captures := filepath.Join(dir, tools.CapturesDir)
	entries, err := os.ReadDir(captures)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var hold sessionlog.Hold
	if whenIdle {
		hold, err = s.cfg.Sessions.Hold(ctx, id)
		if errors.Is(err, sessionlog.ErrLeaseHeld) {
			return 0, false, nil // it runs, so it keeps them for now
		}
		if err != nil {
			return 0, false, err
		}
		defer hold.Release()
	}
	marked := false
	for _, e := range entries {
		if e.Name() == capturesExpired {
			marked = true
			continue
		}
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !whenIdle && !info.ModTime().Before(cutoff) {
			continue
		}
		if !marked {
			// The mark goes first: a crash between the two still leaves the
			// requests to go next time.
			if err := os.WriteFile(filepath.Join(captures, capturesExpired), nil, 0o600); err != nil {
				return removed, false, err
			}
			marked = true
		}
		if err := os.Remove(filepath.Join(captures, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, false, err
		}
		removed++
	}
	if !marked {
		return removed, false, nil
	}
	if hold == nil {
		hold, err = s.cfg.Sessions.Hold(ctx, id)
		if errors.Is(err, sessionlog.ErrLeaseHeld) {
			return removed, false, nil // the next sweep, once nothing runs it
		}
		if err != nil {
			return removed, false, err
		}
		defer hold.Release()
	}
	if err := os.RemoveAll(filepath.Join(dir, "requests")); err != nil {
		return removed, false, err
	}
	if err := os.Remove(filepath.Join(captures, capturesExpired)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return removed, true, err
	}
	return removed, true, nil
}
