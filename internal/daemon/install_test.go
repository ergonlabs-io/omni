package daemon

import (
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plistStrings returns every <string> in a plist, unescaped. Decoding it proves
// the XML is well formed even with hostile paths in it.
func plistStrings(t *testing.T, doc string) []string {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(doc))
	dec.Strict = true
	var out []string
	inString := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("plist does not parse: %v\n%s", err, doc)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			inString = tok.Name.Local == "string"
		case xml.EndElement:
			inString = false
		case xml.CharData:
			if inString {
				out = append(out, string(tok))
			}
		}
	}
}

func TestInstallLaunchd(t *testing.T) {
	user := t.TempDir()
	home := filepath.Join(t.TempDir(), "a&b <c>")
	exe := "/Applications/O&M Ni/omni"

	svc, err := Install("darwin", user, home, exe)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(user, "Library", "LaunchAgents", "io.ergonlabs.omni.plist"); svc.Path != want {
		t.Errorf("path %s, want %s", svc.Path, want)
	}
	if !strings.Contains(svc.Activate, "launchctl bootstrap") || !strings.Contains(svc.Activate, svc.Path) {
		t.Errorf("activate: %s", svc.Activate)
	}

	body, err := os.ReadFile(svc.Path)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(plistStrings(t, string(body)), "\n")
	for _, want := range []string{"io.ergonlabs.omni", exe, "serve", home, PathsFor(home).Log} {
		if !strings.Contains(got, want) {
			t.Errorf("plist strings lack %q:\n%s", want, got)
		}
	}
	// launchd opens the log itself, and won't create a directory for it.
	if fi, err := os.Stat(PathsFor(home).Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("run dir: %v %v", fi, err)
	}
}

func TestInstallLaunchdRestartsOnlyOnFailure(t *testing.T) {
	doc := launchdPlist("/bin/omni", "/h", "/h/run/daemon.log")
	want := "<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>"
	if !strings.Contains(doc, want) {
		t.Errorf("a clean exit must stay down:\n%s", doc)
	}
}

func TestInstallSystemd(t *testing.T) {
	user := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")

	svc, err := Install("linux", user, "/srv/omni", "/opt/omni/bin/omni")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(user, ".config", "systemd", "user", "omni.service"); svc.Path != want {
		t.Errorf("path %s, want %s", svc.Path, want)
	}
	if !strings.Contains(svc.Activate, "systemctl --user enable --now omni.service") {
		t.Errorf("activate: %s", svc.Activate)
	}
	body, err := os.ReadFile(svc.Path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ExecStart="/opt/omni/bin/omni" serve`,
		`Environment="OMNI_HOME=/srv/omni"`,
		"WorkingDirectory=/srv/omni",
		"Restart=on-failure",
		"WantedBy=default.target",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("unit lacks %q:\n%s", want, body)
		}
	}
}

// A headless session outlives a daemon restart, as it does under launchd.
func TestInstallSystemdLeavesHeadlessSessionsRunning(t *testing.T) {
	_, service, ok := strings.Cut(systemdService("/bin/omni", "/h"), "[Service]\n")
	service, _, _ = strings.Cut(service, "[Install]")
	if !ok || !strings.Contains(service, "\nKillMode=process\n") {
		t.Errorf("the service section doesn't set KillMode=process:\n%s", service)
	}
}

func TestInstallSystemdHonoursXDGConfigHome(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	svc, err := Install("linux", t.TempDir(), "/srv/omni", "/bin/omni")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(xdg, "systemd", "user", "omni.service"); svc.Path != want {
		t.Errorf("path %s, want %s", svc.Path, want)
	}
}

func TestSystemdQuotesHostilePaths(t *testing.T) {
	unit := systemdService(`/opt/my $tool/100%/"omni"`, `/home/a b%c`)
	for _, want := range []string{
		`ExecStart="/opt/my $$tool/100%%/\"omni\"" serve`,
		`Environment="OMNI_HOME=/home/a b%%c"`,
		`WorkingDirectory=/home/a b%%c`,
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %s:\n%s", want, unit)
		}
	}
}

func TestInstallReplacesAnEarlierDefinition(t *testing.T) {
	user := t.TempDir()
	home := t.TempDir()
	if _, err := Install("linux", user, home, "/old/omni"); err != nil {
		t.Fatal(err)
	}
	svc, err := Install("linux", user, home, "/new/omni")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(svc.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "/old/omni") || !strings.Contains(string(body), "/new/omni") {
		t.Errorf("binary path not updated:\n%s", body)
	}
}

func TestInstallUnsupportedPlatform(t *testing.T) {
	user := t.TempDir()
	if _, err := Install("plan9", user, t.TempDir(), "/bin/omni"); err == nil {
		t.Fatal("no error")
	}
	if entries, _ := os.ReadDir(user); len(entries) != 0 {
		t.Errorf("wrote %v", entries)
	}
}
