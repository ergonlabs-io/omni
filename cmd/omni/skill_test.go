package main

import (
	"bytes"
	"strings"
	"testing"
)

// With native.recorded_skills off, which is the default, omni skill refuses in a
// sentence that says how to turn it on.
func TestSkillRefusesWhenOff(t *testing.T) {
	var out bytes.Buffer
	if code := skill(&out, false); code != exitConfig || !strings.Contains(out.String(), "recorded_skills = true under [native] in omni.conf") {
		t.Fatalf("%d %q", code, out.String())
	}
	inv, err := ParseArgs([]string{"skill", "try", "x"})
	if err != nil || inv.Subcommand != "skill" || inv.Agent != "" {
		t.Fatalf("%+v %v", inv, err)
	}
	out.Reset()
	if code := skill(&out, true); code == exitOK {
		t.Fatalf("on: %d %q", code, out.String())
	}
}
