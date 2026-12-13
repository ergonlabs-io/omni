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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// fakeGenerateDaemon answers omni skill generate's calls and records them.
type fakeGenerateDaemon struct {
	calls []string
	prep  api.SkillGeneratePrep
}

func (f *fakeGenerateDaemon) call(_ context.Context, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	f.calls = append(f.calls, method+" "+string(raw))
	switch o := out.(type) {
	case *api.AuthenticateResult:
		o.Token = "tok"
	case *api.SkillGeneratePrep:
		*o = f.prep
	case *api.SkillGenerateResult:
		*o = api.SkillGenerateResult{Dir: "/home/projects/prj_a/skills/read-portfolio/pending", Steps: 7, Outputs: []string{"portfolio_total"},
			SkillMD: "# read-portfolio\n", Questions: []string{"How do you know there are none?"}, Model: "claude-fixture"}
	}
	return nil
}

// Each proposal is asked as a yes or no, page text quoted and marked as the page's,
// and only what the person said yes to goes to the daemon.
func TestSkillGenerateConversation(t *testing.T) {
	t.Parallel()
	d := &fakeGenerateDaemon{prep: api.SkillGeneratePrep{RecordingID: "rec_0123456789abcdef", Skill: "read-portfolio", Start: "/promo/holdings", Model: "claude-fixture",
		Identity:    &api.SkillGenIdentity{ShownAs: "Brokerage ••{n}", Source: "path"},
		Proposed:    []api.SkillGenStep{{Seq: 5, Reason: "undone_by_back", Field: "Activity"}, {Seq: 6, Reason: "back", Field: "/accounts/{account}/holdings"}},
		Starts:      []api.SkillGenStep{{Seq: 2, Field: "/accounts"}},
		Derivations: []api.SkillGenStep{{Seq: 9, Tag: "today", Field: "As of"}},
		Constants:   []api.SkillGenStep{{Seq: 9, Field: "As of"}, {Seq: 12, Field: "Note"}},
		Frames:      []api.SkillGenFrame{{Seq: 2, Path: "/home/x/frames/2.png", SHA256: "abc"}}}}
	// account yes; 5 yes, 6 no; start yes; today yes; step 12 constant no; frames yes.
	in := strings.NewReader("y\ny\nn\ny\ny\nn\ny\n")
	var out bytes.Buffer
	if err := skillGenerate(context.Background(), d, generateCmd{recording: "rec_0123456789abcdef", path: "/work"}, in, &out); err != nil {
		t.Fatal(err)
	}
	if len(d.calls) != 3 || !strings.HasPrefix(d.calls[1], `skill.generate.prepare {"path":"/work","recordingId":"rec_0123456789abcdef","token":"tok"}`) {
		t.Fatalf("%v", d.calls)
	}
	gen := d.calls[2]
	for _, s := range []string{`"marks":[5]`, `"startAt":2`, `"derivations":[{"seq":9,"tag":"today"}]`, `"confirmIdentity":true`, `"frames":["abc"]`, `"token":"tok"`} {
		if !strings.Contains(gen, s) {
			t.Fatalf("generate lacks %s: %s", s, gen)
		}
	}
	if strings.Contains(gen, `"constants"`) || strings.Contains(gen, `"replace"`) {
		t.Fatalf("%s", gen)
	}
	said := out.String()
	for _, s := range []string{`"Brokerage ••{n}" (text from the page)`, `Step 5 ("Activity" (text from the page)) looks like a detour`, `Start the skill at "/accounts" (step 2)`,
		"/home/x/frames/2.png", "Wrote a pending version of read-portfolio, 7 steps", "How do you know there are none?", "It isn't active"} {
		if !strings.Contains(said, s) {
			t.Fatalf("output lacks %q:\n%s", s, said)
		}
	}
	// No to the account, or to replacing a pending version: nothing is generated.
	for _, c := range []struct {
		pending bool
		in      string
	}{{false, "n\n"}, {true, "n\n"}} {
		d := &fakeGenerateDaemon{prep: d.prep}
		d.prep.Pending = c.pending
		if err := skillGenerate(context.Background(), d, generateCmd{recording: "rec_0123456789abcdef"}, strings.NewReader(c.in), &bytes.Buffer{}); err == nil || len(d.calls) != 2 {
			t.Fatalf("%v %v", err, d.calls)
		}
	}
	// A project with no model of its own says so, and asks nothing.
	d = &fakeGenerateDaemon{prep: api.SkillGeneratePrep{ModelProblem: "set native.model in the project's settings"}}
	if err := skillGenerate(context.Background(), d, generateCmd{recording: "rec_0123456789abcdef"}, strings.NewReader(""), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "native.model") {
		t.Fatalf("%v", err)
	}
}

func TestSkillGenerateArgs(t *testing.T) {
	t.Parallel()
	for _, bad := range [][]string{{}, {"a", "b"}, {"a", "--nope"}, {"a", "--project"}} {
		if _, err := parseGenerateArgs(bad); err == nil {
			t.Errorf("%v parsed", bad)
		}
	}
	if cmd, err := parseGenerateArgs([]string{"--project", "prj_a", "rec_0123456789abcdef"}); err != nil || cmd.project != "prj_a" || cmd.recording != "rec_0123456789abcdef" {
		t.Fatalf("%+v %v", cmd, err)
	}
}

// omni skill record takes the shipped practice site's address as it is: the daemon
// starts the site for the recording. With recorded skills off (no omni.conf says so),
// the command refuses before it reaches a daemon, so neither the command nor the site
// is there.
func TestSkillRecordTakesAPracticeAddress(t *testing.T) {
	if !strings.Contains(skillHelp, "practice://portfolio/") {
		t.Fatalf("the help doesn't name the practice site:\n%s", skillHelp)
	}
	d := &fakeRecordDaemon{}
	cmd, err := parseRecordArgs([]string{"read-portfolio", "practice://portfolio/promo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := skillRecord(context.Background(), d, cmd, strings.NewReader("Read my total\n\n"), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.calls[1], `"url":"practice://portfolio/promo"`) {
		t.Fatalf("start: %s", d.calls[1])
	}

	t.Setenv("OMNI_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	inv := &Invocation{Subcommand: "skill", SubcommandArgs: []string{"record", "read-portfolio", "practice://portfolio/promo"}}
	if got := runSkill(inv); got != exitConfig {
		t.Fatalf("with recorded skills off, omni skill record exited %d", got)
	}
}
