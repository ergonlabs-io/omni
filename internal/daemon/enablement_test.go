package daemon

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/provider"
)

const browserServer = firstparty.Prefix + "browser-test"

// browserCatalog is one server at the practice-site level. Nothing is installed:
// whether it's offered is all that's in question.
func browserCatalog() []firstparty.Definition {
	return []firstparty.Definition{{Name: browserServer, Program: "browser-test", SHA256: strings.Repeat("0", 64), Level: enablement.Mock}}
}

// allowedNow are the levels the code allows today: practice sites and real websites.
var allowedNow = map[string]bool{enablement.Mock.String(): true, enablement.PublicSites.String(): true}

func TestStatusListsEveryBrowserLevel(t *testing.T) {
	got := readiness(t, usingLocal).Status()
	if !got.Ready {
		t.Fatalf("%+v", got)
	}
	if len(got.Browser) != len(enablement.Levels) {
		t.Fatalf("%d levels: %+v", len(got.Browser), got.Browser)
	}
	for i, l := range got.Browser {
		if l.Level != enablement.Levels[i].String() || l.Title == "" {
			t.Errorf("%+v", l)
		}
		if allowedNow[l.Level] {
			if !l.Allowed || l.Problem != "" || len(l.Missing) != 0 || l.ReasonCode != "" {
				t.Errorf("%s: %+v", l.Level, l)
			}
			continue
		}
		if l.Allowed || l.ReasonCode != api.LevelControlsMissing || len(l.Missing) == 0 {
			t.Errorf("%+v", l)
		}
		if !strings.Contains(l.Problem, "no setting turns this on") {
			t.Errorf("%s doesn't say nothing lifts it: %q", l.Level, l.Problem)
		}
		for _, m := range l.Missing {
			if !strings.Contains(l.Problem, m) {
				t.Errorf("%s doesn't say it waits for %q", l.Level, m)
			}
		}
	}
}

// A config that can't be read stops a session, and says nothing about what the code
// allows, so the levels are still there.
func TestStatusListsLevelsWithoutConfig(t *testing.T) {
	got := readiness(t, "[native\n").Status()
	if got.Model.ReasonCode != api.ReasonConfig || len(got.Browser) != len(enablement.Levels) {
		t.Fatalf("%+v", got)
	}
}

// native.allow_real_credentials lifts the hold on provider keys, and nothing else. With
// it on, a session on a hosted model runs, and the browser is just as refused: in
// daemon.status, in what a run is offered, and in a launch.
func TestAllowRealCredentialsDoesntLiftTheBrowser(t *testing.T) {
	base := "[native]\nmodel = \"gpt-test\"\nfirst_party_servers = [\"" + browserServer + "\"]\n"
	held := readiness(t, base)
	lifted := readiness(t, base+allowReal)
	t.Setenv(provider.OpenAIKeyEnv, fakeKey)

	if held.Status().Model.Ready || !lifted.Status().Model.Ready {
		t.Fatal("the override isn't what lets a hosted model run")
	}
	if a, b := held.Status().Browser, lifted.Status().Browser; !reflect.DeepEqual(a, b) {
		t.Fatalf("the override changed the browser:\n%+v\n%+v", a, b)
	}
	for _, l := range lifted.Status().Browser {
		if l.Allowed != allowedNow[l.Level] {
			t.Errorf("%+v", l)
		}
	}

	// The run the override lets start is on a real model, and is offered no server,
	// though omni.conf turns one on and the same server is offered to a local model.
	_, reach, err := lifted.Models.Provider(event.SessionMeta{Model: "gpt-test"})
	if err != nil || !reach.Overridden || !reach.Hosted {
		t.Fatalf("%v %v", reach, err)
	}
	launcher := firstparty.New(firstparty.Options{Catalog: browserCatalog(), Enabled: lifted.Models.FirstParty})
	if got := launcher.Enabled(); !slices.Equal(got, []string{browserServer}) {
		t.Fatalf("not turned on: %v", got)
	}
	n := &Native{FirstParty: launcher, Capacity: capacity.New(capacity.Options{})}
	run := n.config(api.NativeSession{}, familyOnly{}, reach, nil, nil, nil, "").FirstParty
	if got := run.Enabled(); len(got) != 0 {
		t.Fatalf("offered on a real model: %v", got)
	}
	_, err = run.Launch(t.Context(), browserServer)
	if err == nil || !strings.Contains(err.Error(), "native.allow_real_credentials in omni.conf doesn't change this") {
		t.Fatalf("%v", err)
	}
	if got := n.config(api.NativeSession{}, familyOnly{}, Reach{}, nil, nil, nil, "").FirstParty.Enabled(); !slices.Equal(got, []string{browserServer}) {
		t.Fatalf("a local model's run: %v", got)
	}
}

// The first launch needs real websites, signed-in sites and a real model. daemon.status
// says real websites are allowed, now that captures go on time and records are removed
// on a schedule. Signed-in sites and a real model are refused, each saying what it
// waits for: signed-in sites for keyed sign-ins and the independent review of omni's
// browser, and a real model for that review.
func TestStatusSaysWhatTheLaunchLevelsWaitFor(t *testing.T) {
	got := map[string]api.LevelStatus{}
	for _, l := range readiness(t, usingLocal).Status().Browser {
		got[l.Level] = l
	}
	if l := got[enablement.PublicSites.String()]; !l.Allowed || l.ReasonCode != "" || l.Problem != "" || len(l.Missing) != 0 {
		t.Errorf("public sites: %+v", l)
	}
	const (
		keyed  = "sign-ins kept under a key your computer holds, listed and removed site by site"
		review = "an independent security review of omni's browser"
	)
	for level, want := range map[enablement.Level][]string{
		enablement.SignedIn:  {keyed, review},
		enablement.RealModel: {review},
	} {
		l, ok := got[level.String()]
		if !ok || l.Allowed || l.ReasonCode != api.LevelControlsMissing {
			t.Errorf("%s: %+v", level, l)
			continue
		}
		if !slices.Equal(l.Missing, want) {
			t.Errorf("%s waits for %q, want %q", level, l.Missing, want)
		}
		for _, w := range want {
			if !strings.Contains(l.Problem, w) {
				t.Errorf("%s doesn't say it waits for %q: %q", level, w, l.Problem)
			}
		}
		if !strings.Contains(l.Problem, "no setting turns this on") {
			t.Errorf("%s doesn't say nothing lifts it: %q", level, l.Problem)
		}
	}
}
