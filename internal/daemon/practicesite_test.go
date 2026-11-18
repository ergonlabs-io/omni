package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/practicesite"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

// siteRecording writes a stopped recording made on the shipped practice site, at
// origin, as the recorder leaves one.
func siteRecording(t *testing.T, store *skillrec.Store, project event.ProjectID, origin string) string {
	t.Helper()
	id := "rec_00112233445566aa"
	dir, err := store.Dir(project)
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, id)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := skillrec.Meta{TraceSchema: 1, ID: id, Project: project, Skill: "read-portfolio", Origin: origin, Site: practicesite.Portfolio, State: skillrec.StateRecorded}
	trace := skillrec.Trace{TraceSchema: 1, ID: id, Skill: "read-portfolio", Origin: origin, Site: practicesite.Portfolio, State: skillrec.StateRecorded}
	for name, v := range map[string]any{"meta.json": meta, "trace.json": trace} {
		b, _ := json.Marshal(v)
		if err = os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func answers(origin string) bool {
	c := http.Client{Timeout: time.Second}
	resp, err := c.Get(origin + "/accounts")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode == http.StatusOK && strings.Contains(string(b), practicesite.AccountLabel)
}

// The practice site omni ships starts only with recorded skills on, on loopback, on a
// port of its own, and stops when its recording or run is done with it. A run of a
// skill recorded on it starts it again, wherever it is then, and checks the account
// against the origin it was recorded on.
func TestThePracticeSiteStartsOnDemandOnLoopbackOnly(t *testing.T) {
	on := false
	home := t.TempDir()
	store := skillrec.NewStore(home)
	r := &Recordings{On: func() bool { return on }, Keys: keychaintest.New(), Store: store, Fixtures: &skillrun.Fixtures{}, Home: home}
	project := event.ProjectID("prj_site")
	id := siteRecording(t, store, project, "http://127.0.0.1:9")
	v := &skillstore.View{Name: "read-portfolio", Plan: &skillrun.Plan{Origins: []string{skillrun.LogicalOrigin}}}
	v.Meta.Source.Recordings = []string{id}
	lease := &skillstore.RunLease{Project: project, View: v}

	// Off: neither a recording nor a run starts the site, nor does anything else.
	if _, _, err := r.startPractice(practicesite.Portfolio); !errors.Is(err, skillrun.ErrOff) {
		t.Fatalf("started with recorded skills off: %v", err)
	}
	if _, err := r.Start(context.Background(), project, api.SkillRecordStartParams{Name: "read-portfolio", URL: "practice://portfolio/promo"}); !errors.Is(err, skillrun.ErrOff) {
		t.Fatalf("recording with recorded skills off: %v", err)
	}
	if _, _, err := r.runSites(lease); !errors.Is(err, skillrun.ErrOff) {
		t.Fatalf("a run with recorded skills off: %v", err)
	}
	if left := r.Fixtures.Origins(); len(left) != 0 {
		t.Fatalf("sites started with recorded skills off: %v", left)
	}

	on = true
	if _, _, err := r.startPractice("bank"); err == nil || len(r.Fixtures.Origins()) != 0 {
		t.Fatalf("started a site omni doesn't ship: %v", err)
	}
	origin, stop, err := r.startPractice(practicesite.Portfolio)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(origin)
	if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() || u.Port() == "" || !answers(origin) {
		t.Fatalf("the site isn't on loopback: %s", origin)
	}
	// Bound to loopback, not every interface: no other address of this computer gets it.
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if ip == nil || ip.IsLoopback() || ip.To4() == nil {
				continue
			}
			c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), u.Port()), 300*time.Millisecond)
			if err == nil {
				c.Close()
				t.Fatalf("the site answers on %s", ip)
			}
		}
	}
	stop()
	if left := r.Fixtures.Origins(); len(left) != 0 || answers(origin) {
		t.Fatalf("the site still runs after it was stopped: %v", left)
	}

	// A run starts the site again, on another port, binds the account to the origin
	// it was recorded on, and stops the site when it ends.
	sites, end, err := r.runSites(lease)
	if err != nil {
		t.Fatal(err)
	}
	live := sites.Origins[skillrun.LogicalOrigin]
	if live == "" || live == "http://127.0.0.1:9" || sites.Bound[skillrun.LogicalOrigin] != "http://127.0.0.1:9" || !answers(live) {
		t.Fatalf("%+v", sites)
	}
	end()
	if left := r.Fixtures.Origins(); len(left) != 0 || answers(live) {
		t.Fatalf("the run's site still runs: %v", left)
	}
}
