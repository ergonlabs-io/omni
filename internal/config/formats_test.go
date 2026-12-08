package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func issuesOn(e *Effective, path string) []Issue {
	var out []Issue
	for _, is := range e.allIssues() {
		if is.Path == path {
			out = append(out, is)
		}
	}
	return out
}

// A key from a newer omni is a warning in a file for a newer schema, so going back a
// release doesn't stop every launch. In a file for this schema it is still a typo.
func TestAKeyFromANewerSchemaIsAWarning(t *testing.T) {
	testCWD(t)
	for name, tc := range map[string]struct {
		file  string
		level Level
	}{
		"no schema":    {"[native]\nlater_thing = true\n", LevelError},
		"this schema":  {"schema = 1\n[native]\nlater_thing = true\n", LevelError},
		"newer schema": {"schema = 2\n[native]\nlater_thing = true\n", LevelWarning},
	} {
		t.Run(name, func(t *testing.T) {
			home := testHome(t)
			writeTestFile(t, GlobalConfigPath(home), tc.file)
			e, err := LoadFrom(home, "claude", AgentDefaults{})
			if err != nil {
				t.Fatal(err)
			}
			got := issuesOn(e, "native.later_thing")
			if len(got) != 1 || got[0].Level != tc.level {
				t.Fatalf("issues %+v, want one at %v", got, tc.level)
			}
			if tc.level == LevelWarning {
				if e.HasErrors() {
					t.Errorf("errors in a newer file: %+v", e.allIssues())
				}
				if !strings.Contains(got[0].Message, "schema 2") || !strings.Contains(got[0].Message, "ignored") {
					t.Errorf("message %q", got[0].Message)
				}
				schema := issuesOn(e, "schema")
				if len(schema) != 1 || schema[0].Level != LevelWarning || !strings.Contains(schema[0].Message, "this omni reads schema 1") {
					t.Errorf("schema issues %+v", schema)
				}
			}
		})
	}
}

func TestANewerSchemaStillAppliesWhatItKnows(t *testing.T) {
	testCWD(t)
	home := testHome(t)
	writeTestFile(t, GlobalConfigPath(home), "schema = 3\n[defaults]\nredact = false\nlater = 1\n[later_table]\nx = 1\n")
	e, err := LoadFrom(home, "claude", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if e.Redact.V {
		t.Error("redact = false wasn't applied")
	}
	if e.HasErrors() {
		t.Errorf("errors: %+v", e.allIssues())
	}
	if len(issuesOn(e, "later_table")) != 1 || len(issuesOn(e, "defaults.later")) != 1 {
		t.Errorf("issues %+v", e.allIssues())
	}
}

func TestABadSchemaIsAnError(t *testing.T) {
	testCWD(t)
	for _, v := range []string{`"1"`, "0", "-1", "1.5"} {
		home := testHome(t)
		writeTestFile(t, GlobalConfigPath(home), "schema = "+v+"\n")
		e, err := LoadFrom(home, "claude", AgentDefaults{})
		if err != nil {
			t.Fatal(err)
		}
		if got := issuesOn(e, "schema"); len(got) != 1 || got[0].Level != LevelError {
			t.Errorf("schema = %s: %+v", v, got)
		}
	}
}

func TestTheTemplateNamesThisSchema(t *testing.T) {
	testCWD(t)
	home := testHome(t)
	if _, err := Init(home); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(omniConfTemplate), "\nschema = 1\n") || ConfigSchema != 1 {
		t.Error("the template doesn't write the current schema")
	}
	e, err := LoadFrom(home, "claude", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if got := issuesOn(e, "schema"); len(got) != 0 {
		t.Errorf("the template's schema: %+v", got)
	}
}

func TestInitMarksTheHome(t *testing.T) {
	home := testHome(t)
	created, err := Init(home)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(HomeMarkerPath(home))
	if err != nil || strings.TrimSpace(string(data)) != `{"layout":1}` {
		t.Fatalf("marker %q, %v", data, err)
	}
	found := false
	for _, p := range created {
		found = found || p == HomeMarkerPath(home)
	}
	if !found {
		t.Errorf("Init didn't say it made the marker: %v", created)
	}
	if again, err := Init(home); err != nil || len(again) != 0 {
		t.Errorf("a second Init made %v, %v", again, err)
	}
}

// A home from before the marker gets one, quietly.
func TestAnUnmarkedHomeIsMarked(t *testing.T) {
	home := testHome(t)
	if _, err := Init(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(HomeMarkerPath(home)); err != nil {
		t.Fatal(err)
	}
	created, err := Init(home)
	if err != nil || len(created) != 0 {
		t.Fatalf("Init of an existing home made %v, %v", created, err)
	}
	if _, err := os.Stat(HomeMarkerPath(home)); err != nil {
		t.Error(err)
	}
}

func TestANewerHomeIsRefused(t *testing.T) {
	home := testHome(t)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, HomeMarkerPath(home), `{"layout":2,"later":true}`+"\n")
	err := CheckHome(home)
	if !errors.Is(err, ErrNewerHome) || !strings.Contains(err.Error(), "layout 2") || !strings.Contains(err.Error(), "update omni") {
		t.Fatalf("CheckHome: %v", err)
	}
	created, err := Init(home)
	if !errors.Is(err, ErrNewerHome) {
		t.Fatalf("Init: %v", err)
	}
	if len(created) != 0 {
		t.Errorf("Init wrote %v into a newer home", created)
	}
	if _, err := os.Stat(GlobalConfigPath(home)); !os.IsNotExist(err) {
		t.Errorf("omni.conf was written: %v", err)
	}
	// What a newer omni wrote is left as it was.
	if data, _ := os.ReadFile(HomeMarkerPath(home)); !strings.Contains(string(data), `"layout":2`) {
		t.Errorf("marker is now %s", data)
	}
}

func TestABadMarkerIsRefused(t *testing.T) {
	home := testHome(t)
	for _, content := range []string{"", "{", `{"layout":0}`, `{"layout":"1"}`} {
		writeTestFile(t, HomeMarkerPath(home), content)
		if err := CheckHome(home); err == nil || errors.Is(err, ErrNewerHome) {
			t.Errorf("%q: %v", content, err)
		}
	}
	if err := os.Remove(HomeMarkerPath(home)); err != nil {
		t.Fatal(err)
	}
	if err := CheckHome(filepath.Join(home)); err != nil {
		t.Fatal(err)
	}
}
