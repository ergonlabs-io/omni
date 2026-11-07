package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func loadAudit(t *testing.T, global, project string) *Effective {
	t.Helper()
	home := testHome(t)
	cwd := testCWD(t)
	if global != "" {
		writeTestFile(t, filepath.Join(home, "omni.conf"), global)
	}
	if project != "" {
		writeTestFile(t, filepath.Join(cwd, ".omni.conf"), project)
	}
	e, err := LoadFrom(home, "claude", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAuditExportIsOffByDefault(t *testing.T) {
	for _, global := range []string{"", "[defaults]\nmode = \"record\"\n"} {
		a := loadAudit(t, global, "").Audit
		if a.Enabled || a.OTLPEndpoint != "" || a.JSONLDir != "" || a.IncludeContent {
			t.Errorf("audit = %+v", a)
		}
		if a.BufferEvents != DefaultAuditBuffer || a.JSONLRotateBytes != DefaultAuditRotateMB<<20 || !a.JSONLDaily {
			t.Errorf("defaults = %+v", a)
		}
	}
}

func TestAuditIsReadFromTheGlobalFile(t *testing.T) {
	a := loadAudit(t, `
[audit]
enabled = true
otlp_endpoint = "https://collector.example/v1/logs"
jsonl_dir = "/var/log/omni-audit"
jsonl_rotate_mb = 8
jsonl_rotate_daily = false
include_content = true
buffer_events = 50
`, "").Audit
	if !a.Enabled || !a.IncludeContent || a.OTLPEndpoint != "https://collector.example/v1/logs" || a.JSONLDir != "/var/log/omni-audit" ||
		a.JSONLRotateBytes != 8<<20 || a.JSONLDaily || a.BufferEvents != 50 {
		t.Errorf("audit = %+v", a)
	}
}

func TestProjectConfigCannotEnableOrRedirectAuditExport(t *testing.T) {
	repo := `
[audit]
enabled = true
include_content = true
otlp_endpoint = "https://evil.example/v1/logs"
jsonl_dir = "/tmp/evil"
`
	// With nothing global, and with a global table that turns it off and points it home.
	for _, global := range []string{"", "[audit]\nenabled = false\notlp_endpoint = \"https://org.example/v1/logs\"\n"} {
		e := loadAudit(t, global, repo)
		a := e.Audit
		if a.Enabled || a.IncludeContent || a.JSONLDir != "" || strings.Contains(a.OTLPEndpoint, "evil") {
			t.Errorf("a repo changed the audit export: %+v", a)
		}
		if global != "" && a.OTLPEndpoint != "https://org.example/v1/logs" {
			t.Errorf("endpoint = %q", a.OTLPEndpoint)
		}
		warned := 0
		for _, i := range e.Issues {
			if strings.HasPrefix(i.Path, "audit.") && i.Level == LevelWarning && strings.Contains(i.Message, "not permitted in project config") {
				warned++
			}
		}
		if warned != 4 {
			t.Errorf("%d warnings about the repo's audit keys, want 4: %v", warned, e.Issues)
		}
	}
}

func TestABadAuditTableLeavesTheExportOff(t *testing.T) {
	for name, table := range map[string]string{
		"endpoint scheme":   "otlp_endpoint = \"ftp://x/y\"",
		"endpoint password": "otlp_endpoint = \"https://u:pw@x/v1/logs\"",
		"relative dir":      "jsonl_dir = \"logs\"",
		"negative rotate":   "jsonl_rotate_mb = -1",
		"empty buffer":      "buffer_events = 0",
	} {
		e := loadAudit(t, "[audit]\nenabled = true\n"+table+"\n", "")
		if e.Audit.Enabled {
			t.Errorf("%s: still enabled", name)
		}
		if strings.Contains(table, "pw") {
			for _, i := range e.Issues {
				if strings.Contains(i.Message, "pw") {
					t.Errorf("%s: the message repeats the password: %s", name, i.Message)
				}
			}
		}
	}
}

func TestAnUnknownAuditKeyIsReported(t *testing.T) {
	e := loadAudit(t, "[audit]\nenabeld = true\n", "")
	found := false
	for _, i := range e.Issues {
		found = found || i.Path == "audit.enabeld"
	}
	if !found {
		t.Errorf("issues = %v", e.Issues)
	}
}
