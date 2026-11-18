package skillrec

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// A recording at a practice address starts that site, and a recording that can't
// start stops it again: no site outlives the recording it was started for. An
// address for a site omni doesn't ship starts nothing.
func TestARecordingThatFailsToStartStopsItsPracticeSite(t *testing.T) {
	started, stopped := 0, 0
	var names []string
	s := &Service{Store: NewStore(t.TempDir()),
		// A host that won't start a run, as with recorded skills turned off between
		// the site starting and the browser.
		Host: skillrun.NewHost(skillrun.HostOptions{Enabled: func() bool { return false }}),
		Practice: func(name string) (string, func(), error) {
			started++
			names = append(names, name)
			return "http://127.0.0.1:9", func() { stopped++ }, nil
		}}
	_, err := s.Start(context.Background(), StartRequest{Project: "prj_test", Skill: "read-portfolio", URL: "practice://portfolio/promo"})
	if !errors.Is(err, skillrun.ErrOff) || started != 1 || stopped != 1 || names[0] != "portfolio" {
		t.Fatalf("err %v, started %d, stopped %d", err, started, stopped)
	}
	_, err = s.Start(context.Background(), StartRequest{Project: "prj_test", Skill: "read-portfolio", URL: "practice://bank/"})
	if err == nil || !strings.Contains(err.Error(), "practice://portfolio/") || started != 1 {
		t.Fatalf("err %v, started %d", err, started)
	}
	// A further site that isn't one omni ships stops the one already started.
	_, err = s.Start(context.Background(), StartRequest{Project: "prj_test", Skill: "read-portfolio", URL: "practice://portfolio/", Sites: []string{"practice://bank/"}})
	if err == nil || started != 2 || stopped != 2 {
		t.Fatalf("err %v, started %d, stopped %d", err, started, stopped)
	}
	s.Practice = nil
	if _, err = s.Start(context.Background(), StartRequest{Project: "prj_test", Skill: "read-portfolio", URL: "practice://portfolio/"}); err == nil {
		t.Fatal("started a practice address with no way to serve it")
	}
}
