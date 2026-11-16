package address

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestParse(t *testing.T) {
	cases := map[string]Address{
		"priya-mac/shop-api/backend": {"priya-mac", "shop-api", "backend"},
		"priya-mac/ses_1":            {Device: "priya-mac", Session: "ses_1"},
		"backend":                    {Session: "backend"},
		"priya-mac/my shop/backend":  {"priya-mac", "my shop", "backend"},
	}
	for in, want := range cases {
		got, err := Parse(in)
		if got != want || err != nil {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "/", "a//b", "/a", "a/", "a/b/c/d", "a\nb", "a\\b", "a​b"} {
		if _, err := Parse(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", in, err)
		}
	}
	if got := (Address{"d", "p", "s"}).String(); got != "d/p/s" {
		t.Error(got)
	}
	if got := (Address{Device: "d", Session: "s"}).String(); got != "d/s" {
		t.Error(got)
	}
}

func TestNamesSurviveAReopen(t *testing.T) {
	home := t.TempDir()
	s := NewStore(home)
	if err := s.SetName("ses_1", "one"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetName("ses_1", "two"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetName("ses_2", "three"); err != nil {
		t.Fatal(err)
	}
	if err := s.Bury(map[event.SessionID]event.ProjectID{"ses_2": "prj_1"}); err != nil {
		t.Fatal(err)
	}

	s = NewStore(home)
	if got := s.Name("ses_1"); got != "two" {
		t.Errorf("name %q", got)
	}
	if id, stone, err := s.Lookup("one"); id != "ses_1" || stone != nil || err != nil {
		t.Errorf("alias: %q %v %v", id, stone, err)
	}
	for _, name := range []string{"three", "ses_2"} {
		if id, stone, err := s.Lookup(name); id != "" || stone == nil || stone.Session != "ses_2" || stone.Project != "prj_1" || err != nil {
			t.Errorf("%s: %q %+v %v", name, id, stone, err)
		}
	}
	if err := s.SetName("ses_3", "three"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("a dead name: %v", err)
	}
	if err := s.SetName("ses_2", "four"); !errors.Is(err, ErrGone) {
		t.Errorf("naming the dead: %v", err)
	}
	// Burying again is how a delete that died gets finished.
	if err := s.Bury(map[event.SessionID]event.ProjectID{"ses_2": "prj_1"}); err != nil {
		t.Fatal(err)
	}
	if _, stone, _ := s.Lookup("three"); stone == nil {
		t.Error("a second burial lost the name")
	}
}

func TestAStoreThatCantBeReadFreesNothing(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, namesFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewStore(home)
	if err := s.SetName("ses_1", "one"); err == nil {
		t.Error("named over a file it couldn't read")
	}
	if _, _, err := s.Lookup("one"); err == nil {
		t.Error("looked up in a file it couldn't read")
	}
	if got := s.Name("ses_1"); got != "" {
		t.Errorf("name %q", got)
	}
}

// To the message tool, #name is a project channel, so no session takes one.
func TestAChannelAddressIsNotASessionName(t *testing.T) {
	if err := CheckName("#web"); err == nil {
		t.Fatal(`"#web" can name a session`)
	}
	if err := CheckName("web#2"); err != nil {
		t.Fatal(err)
	}
}

func TestPersonIsNotASessionNameButAnOldOneStays(t *testing.T) {
	if err := CheckName("person"); err == nil {
		t.Fatal(`"person" can name a session`)
	}
	if err := CheckName("person-2"); err != nil {
		t.Fatal(err)
	}
}
