package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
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

// fakeRecordDaemon answers omni skill record's calls and records them.
type fakeRecordDaemon struct{ calls []string }

func (f *fakeRecordDaemon) call(_ context.Context, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	f.calls = append(f.calls, method+" "+string(raw))
	switch o := out.(type) {
	case *api.AuthenticateResult:
		o.Token = "tok"
	case *api.SkillRecordStatus:
		o.RecordingID = "rec_0123456789abcdef"
		o.Seq = 4
	case *api.SkillRecordSummary:
		*o = api.SkillRecordSummary{RecordingID: "rec_0123456789abcdef", State: "recorded", Steps: 9, WriteSteps: []int{7}, Proposed: []int{3, 4}, Outputs: []string{"portfolio_total"}, IdentityShown: "Brokerage ••4821", IdentitySource: "path", Frames: 1}
	}
	return nil
}

// The goal comes first, then the keys, each a control, and Enter stops and says what
// the recording holds, the write step first among it.
func TestSkillRecordConversation(t *testing.T) {
	d := &fakeRecordDaemon{}
	in := strings.NewReader("Read my portfolio total\nn the total is at the top\no portfolio_total\nm\np\np\nx\n\n")
	var out bytes.Buffer
	cmd, err := parseRecordArgs([]string{"read-portfolio", "http://127.0.0.1:5000/promo", "--from", "link"})
	if err != nil {
		t.Fatal(err)
	}
	cmd.path = "/work"
	if err := skillRecord(context.Background(), d, cmd, in, &out); err != nil {
		t.Fatal(err)
	}
	var methods []string
	for _, c := range d.calls {
		m, _, _ := strings.Cut(c, " ")
		methods = append(methods, m)
	}
	want := "approval.authenticate,skill.record.start,skill.record.control,skill.record.control,skill.record.control,skill.record.control,skill.record.control,skill.record.stop"
	if strings.Join(methods, ",") != want {
		t.Fatalf("calls: %v", methods)
	}
	start := d.calls[1]
	for _, s := range []string{`"goal":"Read my portfolio total"`, `"how":"link_from_outside"`, `"token":"tok"`, `"path":"/work"`, `"name":"read-portfolio"`} {
		if !strings.Contains(start, s) {
			t.Fatalf("start lacks %s: %s", s, start)
		}
	}
	for i, s := range []string{`"op":"note","text":"the total is at the top"`, `"op":"output","name":"portfolio_total"`, `"op":"mistake"`, `"op":"pause"`, `"op":"resume"`} {
		if !strings.Contains(d.calls[2+i], s) {
			t.Fatalf("control %d: %s", i, d.calls[2+i])
		}
	}
	said := out.String()
	for _, s := range []string{"what is this workflow for", "Step 7 sent a change to the site", "steps 3, 4 were detours", "portfolio_total", "Brokerage ••4821", "Paused", "Recording again"} {
		if !strings.Contains(said, s) {
			t.Fatalf("output lacks %q:\n%s", s, said)
		}
	}
}

func TestSkillRecordArgs(t *testing.T) {
	for _, bad := range [][]string{{"x"}, {"x", "u", "extra"}, {"x", "u", "--from", "carrier-pigeon"}, {"x", "u", "--nope"}, {"x", "u", "--site"}} {
		if _, err := parseRecordArgs(bad); err == nil {
			t.Errorf("%v parsed", bad)
		}
	}
	cmd, err := parseRecordArgs([]string{"--site", "http://127.0.0.1:2", "x", "http://127.0.0.1:1/a"})
	if err != nil || cmd.how != "typed" || len(cmd.sites) != 1 || cmd.name != "x" {
		t.Fatalf("%+v %v", cmd, err)
	}
}
