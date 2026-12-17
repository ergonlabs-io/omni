package enablement

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// controls is every control a level names.
func controls() []*Control {
	var out []*Control
	for _, l := range Levels {
		for _, c := range rules[l].needs {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// allowedNow are the levels the code allows today: practice sites, real websites, and
// a hosted model driving the browser now that the browser review is recorded.
var allowedNow = []Level{Mock, PublicSites, RealModel}

// Practice sites, real websites and a hosted model are allowed now; every other level
// waits.
func TestPracticeSitesRealWebsitesAndAHostedModelAreAllowedNow(t *testing.T) {
	for _, l := range Levels {
		err := Check(l)
		if slices.Contains(allowedNow, l) {
			if err != nil || len(Missing(l)) != 0 {
				t.Errorf("%s refused: %v", l, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s allowed", l)
			continue
		}
		for _, c := range Missing(l) {
			if !strings.Contains(err.Error(), c.What) {
				t.Errorf("%s doesn't name %q: %s", l, c.What, err)
			}
		}
		if !strings.Contains(err.Error(), "no setting turns this on") {
			t.Errorf("%s doesn't say nothing lifts it: %s", l, err)
		}
	}
}

// Real websites rest on captures and retention, and each points at the code that is
// it. A real model rested on the browser review, which is recorded, so it's allowed.
// Signed-in sites still wait for keyed sign-ins, and nothing else.
func TestRealWebsitesAreAllowedAndTheLevelsAboveWaitForWhatTheyNeed(t *testing.T) {
	if captures.in != "internal/daemon/api/captures.go" || retention.in != "internal/daemon/api/retention.go" {
		t.Fatalf("captures in %q, retention in %q", captures.in, retention.in)
	}
	if err := Check(PublicSites); err != nil {
		t.Fatal(err)
	}
	if !browserReview.Exists() || !sandboxReview.Exists() {
		t.Fatal("a review a real model needs isn't recorded")
	}
	if err := Check(RealModel); err != nil || len(Missing(RealModel)) != 0 {
		t.Fatalf("a real model refused: %v, missing %+v", err, Missing(RealModel))
	}
	for l, want := range map[Level][]Control{
		SignedIn: {keyedSignIns},
	} {
		got := Missing(l)
		if len(got) != len(want) {
			t.Errorf("%s waits for %+v", l, got)
			continue
		}
		err := Check(l)
		for i, c := range want {
			if got[i].What != c.What {
				t.Errorf("%s waits for %q, want %q", l, got[i].What, c.What)
			}
			if err == nil || !strings.Contains(err.Error(), c.What) {
				t.Errorf("%s doesn't say it waits for %q: %v", l, c.What, err)
			}
		}
	}
}

func TestALevelThatDoesntSayIsRefused(t *testing.T) {
	for _, l := range []Level{0, ComputerUse + 1, -1} {
		if Check(l) == nil {
			t.Errorf("%d allowed", l)
		}
	}
}

// A hosted model's level is the one a person setting native.allow_real_credentials
// might expect to have lifted, so while it's refused it says the override hasn't. The
// browser review is recorded now, so this clears it to see the refusal.
func TestTheRealModelLevelSaysTheOverrideDoesntApply(t *testing.T) {
	saved := browserReview
	t.Cleanup(func() { browserReview = saved })
	browserReview.checked = Record{}
	if err := Check(RealModel); err == nil || !strings.Contains(err.Error(), "native.allow_real_credentials in omni.conf doesn't change this") {
		t.Fatal(err)
	}
}

// Building a control is what lifts a level: no level is lifted by anything else, and
// each is lifted once all it builds on and needs is there. It starts from before any
// person's check was recorded, so the reviews that have closed are part of the climb.
func TestBuildingTheControlsLiftsALevel(t *testing.T) {
	saved := map[*Control]Control{}
	for _, c := range controls() {
		saved[c] = *c
		if c.by != built {
			c.checked = Record{}
		}
	}
	t.Cleanup(func() {
		for c, was := range saved {
			*c = was
		}
	})
	build := func(l Level) {
		for _, c := range rules[l].needs {
			if !c.Exists() {
				buildInTest(c)
			}
		}
	}

	build(PublicSites)
	if err := Check(PublicSites); err != nil {
		t.Fatal(err)
	}
	if Check(SignedIn) == nil {
		t.Fatal("signed in allowed with only public sites' controls")
	}
	if Check(RealModel) == nil || Check(RealChrome) == nil {
		t.Fatal("a level allowed with none of its own controls")
	}
	build(RealChrome)
	if Check(RealChrome) == nil {
		t.Fatal("real chrome allowed before signed-in sites and a real model")
	}
	build(SignedIn)
	if err := Check(SignedIn); err != nil {
		t.Fatal(err)
	}
	// Signed-in sites wait for the browser review; a real model waits for the sandbox
	// review as well, and so does your own Chrome, which builds on it.
	if Check(RealModel) == nil || Check(RealChrome) == nil {
		t.Fatal("a real model allowed before the sandbox review")
	}
	build(RealModel)
	if err := Check(RealModel); err != nil {
		t.Fatal(err)
	}
	if err := Check(RealChrome); err != nil {
		t.Fatal(err)
	}
	if Check(ComputerUse) == nil {
		t.Fatal("computer use allowed with none of its own controls")
	}
	build(ComputerUse)
	if err := Check(ComputerUse); err != nil {
		t.Fatal(err)
	}
}

// A site's cookies are real credentials in all but name, so a profile signed in to one
// waits for the independent review of omni's browser, as a real model does. With every
// other control signed-in sites rely on built, they're refused until the review closes.
// The review is recorded now, so this clears it to see them wait.
func TestSignedInSitesWaitForTheBrowserReview(t *testing.T) {
	saved := map[*Control]Control{}
	for _, c := range controls() {
		saved[c] = *c
	}
	t.Cleanup(func() {
		for c, was := range saved {
			*c = was
		}
	})
	if !slices.Contains(rules[SignedIn].needs, &browserReview) {
		t.Fatal("signed-in sites don't name the browser review")
	}
	browserReview.checked = Record{}
	for _, l := range []Level{PublicSites, SignedIn} {
		for _, c := range rules[l].needs {
			if c != &browserReview && !c.Exists() {
				buildInTest(c)
			}
		}
	}
	err := Check(SignedIn)
	if err == nil {
		t.Fatal("signed-in sites allowed before the browser review")
	}
	if missing := Missing(SignedIn); len(missing) != 1 || missing[0].What != browserReview.What || !strings.Contains(err.Error(), browserReview.What) {
		t.Fatalf("missing %+v: %v", missing, err)
	}
	browserReview.checked = Record{On: "2026-12-07", Where: "a review in this test"}
	if err := Check(SignedIn); err != nil {
		t.Fatal(err)
	}
}

// The browser review being recorded lifts nothing but what waited on it alone: signed-in
// sites still wait for sign-ins kept under a key, and say so, and nothing a person
// sets lifts them.
func TestSignedInSitesStillWaitForKeyedSignIns(t *testing.T) {
	if !browserReview.Exists() {
		t.Fatal("the browser review isn't recorded")
	}
	if keyedSignIns.Exists() {
		t.Fatal("keyed sign-ins are measured: this test no longer shows signed-in sites waiting for them")
	}
	err := Check(SignedIn)
	if err == nil {
		t.Fatal("signed-in sites allowed without keyed sign-ins")
	}
	if missing := Missing(SignedIn); len(missing) != 1 || missing[0].What != keyedSignIns.What {
		t.Fatalf("missing %+v", missing)
	}
	for _, want := range []string{keyedSignIns.What, "no setting turns this on"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("doesn't say %q: %s", want, err)
		}
	}
	if strings.Contains(err.Error(), browserReview.What) {
		t.Errorf("still says it waits for the browser review: %s", err)
	}
}

// buildInTest makes c exist, as the work or the check it waits on would.
func buildInTest(c *Control) {
	if c.by != reviewed {
		c.in = "built in this test"
	}
	if c.by != built {
		c.checked = Record{On: "2026-12-07", Where: "checked in this test"}
	}
}

// Signed-in sites wait on two checks a person makes, and each counts only as a record
// of the day it closed and where it was done: not code alone, a date alone or a word.
func TestKeyedSignInsAndTheBrowserReviewNeedARecordedCheck(t *testing.T) {
	if keyedSignIns.by != measured || browserReview.by != reviewed {
		t.Fatalf("keyed sign-ins are %v and the browser review %v", keyedSignIns.by, browserReview.by)
	}
	if keyedSignIns.in == "" {
		t.Fatal("keyed sign-ins don't say where they are built")
	}
	for _, c := range []Control{keyedSignIns, browserReview} {
		for _, r := range []Record{
			{},
			{On: "2026-12-07"},
			{Where: "measured on a mock site"},
			{On: "yes", Where: "measured on a mock site"},
			{On: "2026-12-7", Where: "measured on a mock site"},
			{On: "2026-12-07", Where: "  "},
		} {
			c.checked = r
			if c.Exists() {
				t.Errorf("%q exists on %+v", c.What, r)
			}
		}
		c.checked = Record{On: "2026-12-07", Where: "measured on a mock site on macOS"}
		if !c.Exists() {
			t.Errorf("%q doesn't exist once recorded", c.What)
		}
	}
	// Code alone doesn't make a review: in isn't read for one.
	review := browserReview
	review.checked = Record{}
	review.in = "internal/enablement"
	if review.Exists() {
		t.Error("a review exists on a path to code")
	}
	measure := keyedSignIns
	measure.in = ""
	measure.checked = Record{On: "2026-12-07", Where: "measured on a mock site"}
	if measure.Exists() {
		t.Error("a measurement exists with no code to measure")
	}
}

// Every check recorded is a real day, not after today, and says where in a sentence;
// and only a control that waits on a check has one.
func TestEveryRecordedCheckSaysWhenAndWhere(t *testing.T) {
	for _, c := range controls() {
		if c.by == built {
			if c.checked != (Record{}) {
				t.Errorf("%q is code, and records a check", c.What)
			}
			continue
		}
		if c.checked == (Record{}) {
			continue
		}
		day, err := time.Parse(time.DateOnly, c.checked.On)
		if err != nil {
			t.Errorf("%q: %v", c.What, err)
		} else if day.After(time.Now()) {
			t.Errorf("%q closed after today, on %s", c.What, c.checked.On)
		}
		if w := strings.TrimSpace(c.checked.Where); len(w) < 20 || !strings.HasSuffix(w, ".") {
			t.Errorf("%q: where it was checked isn't a sentence: %q", c.What, w)
		}
		if !c.Exists() {
			t.Errorf("%q has a record and doesn't exist", c.What)
		}
	}
}

func TestALevelWaitsForWhatItBuildsOn(t *testing.T) {
	for _, l := range Levels {
		for _, before := range rules[l].after {
			for _, c := range Missing(before) {
				if !slices.Contains(Missing(l), c) {
					t.Errorf("%s doesn't wait for %q, which %s does", l, c.What, before)
				}
			}
		}
	}
	if len(Missing(ComputerUse)) != len(controls())-countExisting() {
		t.Errorf("computer use waits for %d of %d missing controls", len(Missing(ComputerUse)), len(controls())-countExisting())
	}
}

func countExisting() int {
	n := 0
	for _, c := range controls() {
		if c.Exists() {
			n++
		}
	}
	return n
}

// A control that exists says where, and it has to be there: a control that's moved or
// gone fails here, rather than leaving a level lifted on the strength of it.
func TestEveryControlThatExistsIsThere(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, c := range controls() {
		if c.in == "" {
			continue
		}
		info, err := os.Stat(filepath.Join(root, c.in))
		if err != nil {
			t.Errorf("%q: %v", c.What, err)
			continue
		}
		if info.IsDir() {
			if sources, _ := filepath.Glob(filepath.Join(root, c.in, "*.go")); len(sources) == 0 {
				t.Errorf("%q: %s has no Go files", c.What, c.in)
			}
		}
	}
}

// Nothing a person sets can lift a level, because this package reads nothing that a
// person can set: no config, no environment and no file. Only the standard library's
// formatting is imported.
func TestNothingOutsideTheCodeIsRead(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"fmt", "strings"}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if !slices.Contains(allowed, path) {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}

func TestLevelsHaveNamesAndTitles(t *testing.T) {
	seen := map[string]bool{}
	for _, l := range Levels {
		if l.String() == "" || strings.HasPrefix(l.String(), "level(") || seen[l.String()] {
			t.Errorf("%d: %q", l, l.String())
		}
		seen[l.String()] = true
		if l.Title() == "" {
			t.Errorf("%s has no title", l)
		}
	}
	if len(rules) != len(Levels) {
		t.Errorf("%d rules for %d levels", len(rules), len(Levels))
	}
}
