package apikeys_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
)

// Fake keys only. None of these is a real key, and no test here reaches a real
// keychain.
const (
	fakeAnthropic = "sk-ant-api03-FAKE-not-a-real-key-0001"
	fakeOpenAI    = "sk-proj-FAKE-not-a-real-key-0002"
)

func newStore(t *testing.T) (*apikeys.Store, *keychaintest.Fake, *[]string) {
	t.Helper()
	k := keychaintest.New()
	var seen []string
	return &apikeys.Store{Home: t.TempDir(), K: k, Seen: func(v string) { seen = append(seen, v) }}, k, &seen
}

// homeText is every file under home, which is where the record goes.
func homeText(t *testing.T, home string) string {
	t.Helper()
	var b strings.Builder
	filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := os.ReadFile(path)
			b.Write(data)
		}
		return nil
	})
	return b.String()
}

func TestAKeyGoesToTheKeychainAndTheRecordHoldsNone(t *testing.T) {
	s, k, seen := newStore(t)
	e, first, err := s.Add(apikeys.Anthropic, fakeAnthropic, apikeys.Scope{Projects: []event.ProjectID{"prj_b", "prj_a", "prj_a"}})
	if err != nil || !first {
		t.Fatalf("%v %v", first, err)
	}
	if got := k.Items()[apikeys.Anthropic]; got != fakeAnthropic {
		t.Fatalf("the keychain holds %q", got)
	}
	if len(e.Scope.Projects) != 2 || e.Scope.Projects[0] != "prj_a" {
		t.Fatalf("scope = %+v", e.Scope)
	}
	if strings.Contains(homeText(t, s.Home), fakeAnthropic) {
		t.Fatal("the key is in a file")
	}
	if len(*seen) == 0 || (*seen)[0] != fakeAnthropic {
		t.Fatal("the redactors weren't told of the key")
	}
	if _, first, err := s.Add(apikeys.OpenAI, fakeOpenAI, apikeys.Scope{All: true}); err != nil || first {
		t.Fatalf("a second key is first: %v %v", first, err)
	}
	list, err := s.List()
	if err != nil || len(list) != 2 || list[0].Family != apikeys.Anthropic || !list[1].Scope.All {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestAKeyCoversOnlyTheProjectsItWasEnabledFor(t *testing.T) {
	s, k, _ := newStore(t)
	if _, _, err := s.For(apikeys.Anthropic, "prj_a"); !errors.Is(err, apikeys.ErrNoKey) {
		t.Fatalf("no key: %v", err)
	}
	if _, _, err := s.Add(apikeys.Anthropic, fakeAnthropic, apikeys.Scope{Projects: []event.ProjectID{"prj_a"}}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.For(apikeys.Anthropic, "prj_a"); err != nil || got != fakeAnthropic {
		t.Fatalf("%q %v", got, err)
	}
	before := k.Calls
	for _, other := range []event.ProjectID{"prj_b", ""} {
		got, _, err := s.For(apikeys.Anthropic, other)
		if !errors.Is(err, apikeys.ErrNotEnabled) || got != "" {
			t.Fatalf("%q: %q %v", other, got, err)
		}
	}
	if k.Calls != before {
		t.Error("a project the key doesn't cover read the keychain")
	}
	if _, err := s.SetScope(apikeys.Anthropic, apikeys.Scope{All: true, Projects: []event.ProjectID{"prj_x"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.For(apikeys.Anthropic, "prj_b"); err != nil {
		t.Fatalf("every project: %v", err)
	}
	if _, err := s.SetScope(apikeys.OpenAI, apikeys.Scope{All: true}); err == nil {
		t.Error("a key that isn't there was given a scope")
	}
}

func TestRemovingAKeyTakesItOutOfTheKeychain(t *testing.T) {
	s, k, _ := newStore(t)
	if _, _, err := s.Add(apikeys.OpenAI, fakeOpenAI, apikeys.Scope{All: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(apikeys.OpenAI); err != nil {
		t.Fatal(err)
	}
	if len(k.Items()) != 0 {
		t.Fatalf("left in the keychain: %v", len(k.Items()))
	}
	if _, ok := s.Has(apikeys.OpenAI); ok {
		t.Fatal("still listed")
	}
	if err := s.Remove(apikeys.OpenAI); err != nil {
		t.Fatalf("removing nothing: %v", err)
	}
}

// What can't be a key is refused, and the refusal never says what it was given.
func TestCheckRefusesWhatIsntAnAPIKeyWithoutQuotingIt(t *testing.T) {
	for name, c := range map[string]struct{ family, value string }{
		"claude subscription": {apikeys.Anthropic, "sk-ant-oat01-FAKE-subscription-token"},
		"claude refresh":      {apikeys.Anthropic, "sk-ant-ort01-FAKE-subscription-token"},
		"a jwt sign-in":       {apikeys.OpenAI, "eyJhbGciOiJSUzI1NiJ9.FAKE.FAKE"},
		"wrong provider":      {apikeys.OpenAI, fakeAnthropic},
		"space":               {apikeys.Anthropic, "sk-ant-api03 FAKE-with-space"},
		"newline":             {apikeys.Anthropic, "sk-ant-api03-FAKE\nsecond"},
		"short":               {apikeys.Anthropic, "sk-1"},
		"empty":               {apikeys.Anthropic, ""},
		"unknown provider":    {fakeAnthropic, fakeAnthropic},
	} {
		t.Run(name, func(t *testing.T) {
			err := apikeys.Check(c.family, c.value)
			if err == nil {
				t.Fatal("taken")
			}
			if c.value != "" && strings.Contains(err.Error(), c.value[:min(8, len(c.value))]) {
				t.Errorf("the error quotes it: %v", err)
			}
			s, k, _ := newStore(t)
			if _, _, err := s.Add(c.family, c.value, apikeys.Scope{All: true}); err == nil || len(k.Items()) != 0 {
				t.Fatal("added")
			}
		})
	}
	if err := apikeys.Check(apikeys.Anthropic, fakeAnthropic); err != nil {
		t.Fatal(err)
	}
}

// A keychain that fails, however it fails, gives an error with no key in it, and a
// failed add leaves no record of a key.
func TestAFailingKeychainLeavesNoKeyInItsErrors(t *testing.T) {
	for _, fail := range []error{keychain.ErrNoKeychain, errors.New("the keychain tool failed with code 1")} {
		s, k, _ := newStore(t)
		k.Fail = fail
		_, _, err := s.Add(apikeys.Anthropic, fakeAnthropic, apikeys.Scope{All: true})
		if err == nil || strings.Contains(err.Error(), fakeAnthropic) {
			t.Fatalf("%v", err)
		}
		if _, ok := s.Has(apikeys.Anthropic); ok {
			t.Fatal("listed with no key kept")
		}
	}
}

func TestAKeyMissingFromTheKeychainSaysToAddItAgain(t *testing.T) {
	s, k, _ := newStore(t)
	if _, _, err := s.Add(apikeys.Anthropic, fakeAnthropic, apikeys.Scope{All: true}); err != nil {
		t.Fatal(err)
	}
	k.Delete(apikeys.Anthropic)
	if _, _, err := s.For(apikeys.Anthropic, "prj"); err == nil || !strings.Contains(err.Error(), "omni key add anthropic") {
		t.Fatalf("%v", err)
	}
	// One put there by something else, that isn't a key, isn't used either.
	k.Put(apikeys.Anthropic, "sk-ant-oat01-FAKE-subscription-token")
	if got, _, err := s.For(apikeys.Anthropic, "prj"); err == nil || got != "" || strings.Contains(err.Error(), "oat01") {
		t.Fatalf("%q %v", got, err)
	}
}

func TestATestBinaryNeverGetsARealKeychain(t *testing.T) {
	s := apikeys.New(t.TempDir(), nil)
	if _, _, err := s.Add(apikeys.Anthropic, fakeAnthropic, apikeys.Scope{All: true}); !errors.Is(err, keychain.ErrNoKeychain) {
		t.Fatalf("%v", err)
	}
}

// A key that can't be listed isn't kept, and the one it was replacing stays.
func TestAFailedSaveKeepsTheOldKey(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	s, k, _ := newStore(t)
	const old, replacement = "sk-ant-api03-the-old-key", "sk-ant-api03-the-new-key"
	if _, _, err := s.Add(apikeys.Anthropic, old, apikeys.Scope{All: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.Home, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(s.Home, 0o700) })
	if _, _, err := s.Add(apikeys.Anthropic, replacement, apikeys.Scope{All: true}); err == nil {
		t.Fatal("want the save to fail")
	}
	if got, err := k.Get(apikeys.Anthropic); err != nil || got != old {
		t.Errorf("the old key is gone (have the new one: %v): %v", got == replacement, err)
	}
	// With none before, the new one is taken out again.
	if _, _, err := s.Add(apikeys.OpenAI, "sk-proj-another-key", apikeys.Scope{All: true}); err == nil {
		t.Fatal("want the save to fail")
	}
	if _, err := k.Get(apikeys.OpenAI); !errors.Is(err, keychain.ErrNoItem) {
		t.Errorf("an unlisted key was left in the keychain: %v", err)
	}
}
