package config

import (
	"fmt"
	"net/url"
	"path/filepath"
)

// Audit is omni.conf's [audit] table. It is global only, and off by default.
type Audit struct {
	// Source is where the table was read from; empty when omni.conf has none.
	Source string
	// Enabled turns the export on. Nothing is sent or written without it.
	Enabled bool
	// OTLPEndpoint is the full URL of a collector's OTLP/HTTP logs endpoint, such as
	// https://collector.example/v1/logs. Empty means no OTLP sink.
	OTLPEndpoint string
	// JSONLDir is a directory of rotated JSON Lines files. Empty means no file sink.
	JSONLDir string
	// JSONLRotateBytes starts a new file when one would pass this size. 0 means never
	// for size.
	JSONLRotateBytes int64
	// JSONLDaily starts a new file each day.
	JSONLDaily bool
	// IncludeContent sends message bodies and the words of approvals and taints along
	// with their metadata. Off means only metadata and sizes leave.
	IncludeContent bool
	// BufferEvents bounds the events held for a collector that is slow or down. Past
	// it, events are dropped and counted.
	BufferEvents int
}

// Defaults for the keys of [audit] that have one.
const (
	DefaultAuditRotateMB = 64
	DefaultAuditBuffer   = 10000
)

func builtinAudit() Audit {
	return Audit{JSONLRotateBytes: DefaultAuditRotateMB << 20, JSONLDaily: true, BufferEvents: DefaultAuditBuffer}
}

// applyAudit overlays [audit] onto e. A value that is out of range is reported and
// turns the export off: an audit trail that goes somewhere other than where the table
// says is worse than none, and the report says so.
func applyAudit(e *Effective, r rawAudit, loc locator, issues *[]Issue) {
	a := builtinAudit()
	if r == (rawAudit{}) {
		e.Audit = a
		return
	}
	a.Source = loc("audit")
	bad := false
	refuse := func(path, why string) {
		bad = true
		*issues = append(*issues, Issue{Path: path, Message: why + ", so the audit export stays off", Source: loc(path), Level: LevelError})
	}
	if r.Enabled != nil {
		a.Enabled = *r.Enabled
	}
	if r.IncludeContent != nil {
		a.IncludeContent = *r.IncludeContent
	}
	if r.JSONLDaily != nil {
		a.JSONLDaily = *r.JSONLDaily
	}
	if r.OTLPEndpoint != nil && *r.OTLPEndpoint != "" {
		u, err := url.Parse(*r.OTLPEndpoint)
		switch {
		case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
			refuse("audit.otlp_endpoint", "otlp_endpoint isn't an http or https address")
		case u.User != nil:
			refuse("audit.otlp_endpoint", "otlp_endpoint holds a user name or password, which omni.conf is no place for")
		default:
			a.OTLPEndpoint = *r.OTLPEndpoint
		}
	}
	if r.JSONLDir != nil && *r.JSONLDir != "" {
		if !filepath.IsAbs(*r.JSONLDir) {
			refuse("audit.jsonl_dir", fmt.Sprintf("jsonl_dir %q isn't an absolute path", *r.JSONLDir))
		} else {
			a.JSONLDir = filepath.Clean(*r.JSONLDir)
		}
	}
	if r.JSONLRotateMB != nil {
		if *r.JSONLRotateMB < 0 {
			refuse("audit.jsonl_rotate_mb", fmt.Sprintf("%d is out of range (want 0 or more)", *r.JSONLRotateMB))
		} else {
			a.JSONLRotateBytes = *r.JSONLRotateMB << 20
		}
	}
	if r.BufferEvents != nil {
		if *r.BufferEvents < 1 {
			refuse("audit.buffer_events", fmt.Sprintf("%d is out of range (want 1 or more)", *r.BufferEvents))
		} else {
			a.BufferEvents = *r.BufferEvents
		}
	}
	if bad {
		a.Enabled = false
	}
	if a.Enabled && a.OTLPEndpoint == "" && a.JSONLDir == "" {
		*issues = append(*issues, Issue{Path: "audit.enabled", Message: "audit.enabled is true but neither otlp_endpoint nor jsonl_dir is set, so nothing is exported", Source: loc("audit.enabled"), Level: LevelWarning})
	}
	e.Audit = a
}
