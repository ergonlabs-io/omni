package config

import (
	"strings"
	"testing"
)

func TestProjectSharingIsStrictAndLooseningRequiresConfirmation(t *testing.T) {
	home := t.TempDir()
	text := `sharing = [{audience = "client:reviewer", level = "view"}, {audience = "my-devices", level = "control"}]`
	ps, err := ParseProjectSettings(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps.Sharing()) != 2 {
		t.Fatal("sharing entries lost")
	}
	changes, err := ProjectLoosenings(home, "", text)
	if err != nil || len(changes) != 2 {
		t.Fatalf("changes=%v err=%v", changes, err)
	}
	down := strings.ReplaceAll(text, `level = "control"`, `level = "chat"`)
	changes, err = ProjectLoosenings(home, text, down)
	if err != nil || len(changes) != 0 {
		t.Fatalf("downgrade: %v %v", changes, err)
	}
	for _, bad := range []string{
		`sharing = "public"`,
		`sharing = [{audience="client:a", level="admin"}]`,
		`sharing = [{audience="", level="view"}]`,
		`sharing = [{audience="client:a", level="view", public=true}]`,
		`sharing = [{audience="client:a", level="view"}, {audience="client:a", level="chat"}]`,
	} {
		if _, err := ParseProjectSettings(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
