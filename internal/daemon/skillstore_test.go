package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

// The stored plan keeps {origin}. A run goes to the practice site live now, and the
// identity check uses the origin the account was recorded and bound on.
func TestRunSitesKeepTheLogicalOriginAndBindToTheRecordedOne(t *testing.T) {
	home := t.TempDir()
	store := skillrec.NewStore(home)
	project := event.ProjectID("prj_fake")
	id := "rec_0123456789abcdef"
	fixtures := &skillrun.Fixtures{}
	old, err := fixtures.Start(http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	recorded := old.Origin()
	dir, err := store.Dir(project)
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, id)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	trace := skillrec.Trace{TraceSchema: 1, ID: id, Skill: "portfolio", Origin: recorded, State: "recorded"}
	for name, v := range map[string]any{"meta.json": skillrec.Meta{TraceSchema: 1, ID: id, Project: project, Skill: trace.Skill, Origin: recorded, State: trace.State}, "trace.json": trace} {
		b, _ := json.Marshal(v)
		if err = os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := &skillrun.Plan{IRSchema: 1, Name: trace.Skill, Origins: []string{skillrun.LogicalOrigin}, Steps: []skillrun.Step{{StepID: "s1", Op: skillrun.OpNavigate, Path: "/accounts", Class: "navigate"}}}
	v := &skillstore.View{Name: trace.Skill, Plan: p}
	v.Meta.Source.Recordings = []string{id}
	hash := skillgen.PlanHash(p)
	r := &Recordings{Store: store, Fixtures: fixtures}
	lease := &skillstore.RunLease{Project: project, View: v}

	sites, err := r.runSites(lease)
	if err != nil {
		t.Fatal(err)
	}
	if sites.Origins[skillrun.LogicalOrigin] != recorded || sites.Bound[skillrun.LogicalOrigin] != recorded {
		t.Fatalf("%+v", sites)
	}
	if p.Origins[0] != skillrun.LogicalOrigin || skillgen.PlanHash(p) != hash {
		t.Fatal("resolving the site edited the stored plan")
	}

	// The site started again on another port: without someone to say which live site
	// it is, the run refuses rather than guess.
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = r.runSites(lease); err == nil {
		t.Fatal("ran against a practice site that isn't running")
	}
	again, err := fixtures.Start(http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	r.PracticeSite = func(event.ProjectID, string, string) (string, error) { return again.Origin(), nil }
	sites, err = r.runSites(lease)
	if err != nil {
		t.Fatal(err)
	}
	if sites.Origins[skillrun.LogicalOrigin] != again.Origin() || sites.Bound[skillrun.LogicalOrigin] != recorded {
		t.Fatalf("the live site or the bound origin is wrong: %+v", sites)
	}

	v.Name = "different-skill"
	if _, err = r.runSites(lease); err == nil {
		t.Fatal("used another skill's recording")
	}
	v.Name = trace.Skill
	if _, err = r.runSites(&skillstore.RunLease{Project: "prj_other", View: v}); err == nil {
		t.Fatal("resolved through another workspace's recording")
	}
}
