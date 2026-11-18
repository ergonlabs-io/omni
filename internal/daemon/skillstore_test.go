package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/practicesite"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

// The stored plan keeps {origin}. A run starts the practice site again by name, on a
// port of its own, so the live origin differs from the recorded one; the identity
// check still uses the origin the account was recorded and bound on.
func TestRunSitesKeepTheLogicalOriginAndBindToTheRecordedOne(t *testing.T) {
	home := t.TempDir()
	store := skillrec.NewStore(home)
	project := event.ProjectID("prj_fake")
	id := "rec_0123456789abcdef"
	fixtures := &skillrun.Fixtures{}
	// The site the recording was made on, still running on its port.
	old, err := fixtures.Start(http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	recorded := old.Origin()
	dir, err := store.Dir(project)
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, id)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(site string) {
		t.Helper()
		trace := skillrec.Trace{TraceSchema: 1, ID: id, Skill: "portfolio", Origin: recorded, Site: site, State: "recorded"}
		meta := skillrec.Meta{TraceSchema: 1, ID: id, Project: project, Skill: trace.Skill, Origin: recorded, Site: site, State: trace.State}
		for name, v := range map[string]any{"meta.json": meta, "trace.json": trace} {
			b, _ := json.Marshal(v)
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(practicesite.Portfolio)
	p := &skillrun.Plan{IRSchema: 1, Name: "portfolio", Origins: []string{skillrun.LogicalOrigin}, Steps: []skillrun.Step{{StepID: "s1", Op: skillrun.OpNavigate, Path: "/accounts", Class: "navigate"}}}
	v := &skillstore.View{Name: "portfolio", Plan: p}
	v.Meta.Source.Recordings = []string{id}
	hash := skillgen.PlanHash(p)
	served := 0
	r := &Recordings{On: func() bool { return true }, Keys: keychaintest.New(), Store: store, Fixtures: fixtures,
		Site: func(name string) (http.Handler, error) { served++; return http.NotFoundHandler(), nil }}
	lease := &skillstore.RunLease{Project: project, View: v}

	sites, stop, err := r.runSites(lease)
	if err != nil {
		t.Fatal(err)
	}
	live := sites.Origins[skillrun.LogicalOrigin]
	if served != 1 || live == "" || live == recorded || sites.Bound[skillrun.LogicalOrigin] != recorded {
		t.Fatalf("the live site or the bound origin is wrong: %+v (recorded %s)", sites, recorded)
	}
	if !fixtures.Running(live) {
		t.Fatal("the run's site isn't running")
	}
	stop()
	if fixtures.Running(live) {
		t.Fatal("the run's site outlived its stop")
	}
	if p.Origins[0] != skillrun.LogicalOrigin || skillgen.PlanHash(p) != hash {
		t.Fatal("resolving the site edited the stored plan")
	}

	// A recording with no site name is refused, even though something runs on its
	// old port: a port is no site's identity.
	write("")
	if _, _, err = r.runSites(lease); err == nil || !strings.Contains(err.Error(), "practice://portfolio/") {
		t.Fatalf("ran on whatever holds the recorded port: %v", err)
	}
	write(practicesite.Portfolio)

	v.Name = "different-skill"
	if _, _, err = r.runSites(lease); err == nil {
		t.Fatal("used another skill's recording")
	}
	v.Name = "portfolio"
	if _, _, err = r.runSites(&skillstore.RunLease{Project: "prj_other", View: v}); err == nil {
		t.Fatal("resolved through another workspace's recording")
	}
	if left := fixtures.Origins(); len(left) != 1 || left[0] != recorded {
		t.Fatalf("sites left running: %v", left)
	}
}
