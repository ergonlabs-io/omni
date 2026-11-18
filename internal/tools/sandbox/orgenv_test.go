package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// L1: what an org excludes no layer below it can set back, and its inherit allow-list
// holds for the sandbox's own list too. Config is loaded as the daemon loads it, and
// what it gives is what a command gets.
func TestOrgEnvHoldsAgainstSetAndTheSandboxsOwnList(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte("[sandbox.env]\ninherit = [\"KEPT\"]\n[sandbox.env.set]\nCORP_PROXY = \"http://proxy\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := org.ForTests(filepath.Join(root, "org"), filepath.Join(home, "org"), root)
	if err := os.Mkdir(src.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	policy := "org = \"acme\"\nversion = 1\n[allow]\n\"sandbox.env.inherit\" = [\"PATH\", \"KEPT\"]\n[require]\n\"sandbox.env.exclude\" = [\"CORP_*\"]\n"
	if err := os.WriteFile(filepath.Join(src.Dir, org.MDMFile), []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	eff, err := config.LoadFromWith(home, "native", config.AgentDefaults{}, config.LoadOptions{Org: &src})
	if err != nil {
		t.Fatal(err)
	}
	s := &Sandbox{scratch: "/scratch", env: eff.SandboxEnv()}
	got := envMap(s.stripEnv([]string{"PATH=/bin", "EDITOR=vi", "LANG=C", "KEPT=1"}))
	if _, ok := got["CORP_PROXY"]; ok {
		t.Error("sandbox.env.set gave a command a variable the org excludes")
	}
	for _, name := range []string{"EDITOR", "LANG"} {
		if _, ok := got[name]; ok {
			t.Errorf("%s, on the sandbox's own list, got past the org's allow-list", name)
		}
	}
	if got["PATH"] != "/bin" || got["KEPT"] != "1" {
		t.Errorf("allowed variables went: %v", got)
	}
}
