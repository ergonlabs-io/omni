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

// Practice sites and real websites are allowed now; every level above waits.
func TestPracticeSitesAndRealWebsitesAreAllowedNow(t *testing.T) {
	for _, l := range Levels {
		err := Check(l)
		if l == Mock || l == PublicSites {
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
// it. Signed-in sites still wait for keyed sign-ins and the browser review, and a real
// model for the browser review, and nothing else.
func TestRealWebsitesAreAllowedAndTheLevelsAboveWaitForWhatTheyNeed(t *testing.T) {
	if captures.in != "internal/daemon/api/captures.go" || retention.in != "internal/daemon/api/retention.go" {
		t.Fatalf("captures in %q, retention in %q", captures.in, retention.in)
	}
	if err := Check(PublicSites); err != nil {
		t.Fatal(err)
	}
	for l, want := range map[Level][]Control{
		SignedIn:  {keyedSignIns, browserReview},
		RealModel: {browserReview},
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
// might expect to have lifted, so it says it hasn't.
func TestTheRealModelLevelSaysTheOverrideDoesntApply(t *testing.T) {
	if err := Check(RealModel); err == nil || !strings.Contains(err.Error(), "native.allow_real_credentials in omni.conf doesn't change this") {
		t.Fatal(err)
	}
}

// Building a control is what lifts a level: no level is lifted by anything else, and
// each is lifted once all it builds on and needs is there.
func TestBuildingTheControlsLiftsALevel(t *testing.T) {
	saved := map[*Control]Control{}
	for _, c := range controls() {
		saved[c] = *c
	}
	t.Cleanup(func() {
		for c, was := range saved {
			*c = was
		}
	})
	build := func(l Level) {
		for _, c := range rules[l].needs {
			if !c.Exists() {
				c.in = "built in this test"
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
	// Signed-in sites wait for the browser review, which is all a real model waited for.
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
	if browserReview.Exists() {
		t.Fatal("the browser review has closed: this test no longer shows signed-in sites waiting for it")
	}
	for _, l := range []Level{PublicSites, SignedIn} {
		for _, c := range rules[l].needs {
			if c != &browserReview && !c.Exists() {
				c.in = "built in this test"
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
	browserReview.reviewed = "a day in this test"
	if err := Check(SignedIn); err != nil {
		t.Fatal(err)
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
