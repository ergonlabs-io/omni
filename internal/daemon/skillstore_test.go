package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

func TestDaemonMaterializesGeneratedPracticeOriginWithoutEditingPlan(t *testing.T) {
	home := t.TempDir()
	store := skillrec.NewStore(home)
	project := event.ProjectID("prj_fake")
	id := "rec_0123456789abcdef"
	origin := "http://127.0.0.1:12345"
	dir, err := store.Dir(project)
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, id)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	trace := skillrec.Trace{TraceSchema: 1, ID: id, Skill: "portfolio", Origin: origin, State: "recorded"}
	for name, v := range map[string]any{"meta.json": skillrec.Meta{TraceSchema: 1, ID: id, Project: project, Skill: trace.Skill, Origin: origin, State: trace.State}, "trace.json": trace} {
		b, _ := json.Marshal(v)
		if err = os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	key := []byte("fake-identity-key-for-this-test-only")
	p := &skillrun.Plan{IRSchema: 1, Name: trace.Skill, Origins: []string{skillrun.LogicalOrigin}, Identity: &skillrun.Identity{Account: &skillrun.Account{Source: skillrun.Source{StepID: "s1", Kind: "path", Pattern: "/accounts/{account}"}, IDHMAC: skillrun.IdentityHMAC(key, origin, string(project), "fake-account"), ShownAs: "Fake account", ConfirmedBy: "person"}, Bootstrap: []string{"s1"}}, Steps: []skillrun.Step{{StepID: "s1", Op: skillrun.OpNavigate, Path: "/accounts", Class: "navigate"}, {StepID: "s2", Op: skillrun.OpExtractValue, Label: "Balance", Output: "balance"}}}
	v := &skillstore.View{Name: trace.Skill, Plan: p}
	v.Meta.Source.Recordings = []string{id}
	hash := skillgen.PlanHash(p)
	r := &Recordings{Store: store}
	resolved, err := r.runPlan(&skillstore.RunLease{Project: project, View: v})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Origins[0] != origin || resolved.Identity.Account.IDHMAC != p.Identity.Account.IDHMAC {
		t.Fatal("runtime origin lost the recorded identity binding")
	}
	if p.Origins[0] != skillrun.LogicalOrigin || skillgen.PlanHash(p) != hash {
		t.Fatal("origin substitution edited the stored plan")
	}
	v.Name = "different-skill"
	if _, err = r.runPlan(&skillstore.RunLease{Project: project, View: v}); err == nil {
		t.Fatal("used another skill's recording")
	}
	if _, err = r.runPlan(&skillstore.RunLease{Project: "prj_other", View: &skillstore.View{Name: trace.Skill, Plan: p, Meta: v.Meta}}); err == nil {
		t.Fatal("resolved through another workspace's recording")
	}
}
