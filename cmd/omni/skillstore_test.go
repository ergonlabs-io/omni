package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

type storeDaemon struct {
	calls    []string
	mutation api.SkillMutation
}

func (d *storeDaemon) call(_ context.Context, method string, p, out any) error {
	d.calls = append(d.calls, method)
	switch o := out.(type) {
	case *api.AuthenticateResult:
		o.Token = "fake-terminal"
	case *skillstore.View:
		*o = skillstore.View{Name: "portfolio", Ref: "pending", Meta: skillstore.VersionMeta{Meta: skillgen.Meta{State: "pending", PlanHash: strings.Repeat("a", 64)}}, Plan: &skillrun.Plan{Params: map[string]skillrun.Param{"date": {Type: "date"}}}, Questions: []skillgen.Question{{Text: "What shows that it worked?"}}}
	case *api.SkillRunResult:
		*o = api.SkillRunResult{SessionID: "ses_fake", PlanHash: strings.Repeat("a", 64)}
	case *api.SkillResult:
		*o = api.SkillResult{Record: skillstore.Trial{State: skillrun.Passed, CaptureHash: "capture-shown"}, Evidence: &skillstore.Evidence{Outputs: map[string]*skillrun.Output{"total": {Name: "total", Status: skillrun.StatusOK, Value: "fake $42.00"}}}}
	}
	if method == "skill.accept" || method == "skill.purge" {
		b, _ := json.Marshal(p)
		json.Unmarshal(b, &d.mutation)
	}
	return nil
}
func TestSkillStoreCLIShowsHashAndRequiresExplicitConfirmation(t *testing.T) {
	for _, answer := range []string{"", "n\n", "y\n"} {
		t.Run(answer, func(t *testing.T) {
			d := &storeDaemon{}
			var out bytes.Buffer
			err := skillStoreCLI(context.Background(), d, skillStoreCmd{op: "accept", name: "portfolio", path: "/fake"}, strings.NewReader(answer), &out)
			if !strings.Contains(out.String(), strings.Repeat("a", 64)) {
				t.Fatal("plan hash was not displayed")
			}
			changed := len(d.calls) == 3 && d.calls[2] == "skill.accept"
			if answer == "y\n" {
				if err != nil || !changed || d.mutation.PlanHash != strings.Repeat("a", 64) || d.mutation.Token != "fake-terminal" || d.mutation.Version != "pending" {
					t.Fatalf("%v %+v %v", err, d.mutation, d.calls)
				}
			} else if err == nil || changed {
				t.Fatalf("unconfirmed mutation: %v %v", err, d.calls)
			}
		})
	}
}
func TestSkillTrialCLICollectsMissingParamsAndConfirmsCaptureHash(t *testing.T) {
	d := &storeDaemon{}
	var out bytes.Buffer
	err := skillStoreCLI(context.Background(), d, skillStoreCmd{op: "try", name: "portfolio", params: map[string]string{}}, strings.NewReader("2026-11-16\ny\ny\n"), &out)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(d.calls, ","); got != "approval.authenticate,skill.show,skill.try,skill.result,skill.trial.confirm" {
		t.Fatal(got)
	}
	for _, want := range []string{"Value for date", "fake $42.00", "outputs correct", "omni approve", "Trial outputs confirmed"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
}
func TestSkillStoreArgs(t *testing.T) {
	for _, args := range [][]string{{"edit", "portfolio"}, {"rollback", "portfolio"}, {"list", "portfolio"}, {"purge", "portfolio", "--yes"}, {"show", "portfolio", "--param", "x=y"}, {"try", "portfolio", "--version", "v1"}} {
		if _, err := parseSkillStoreArgs(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	c, err := parseSkillStoreArgs([]string{"run", "portfolio", "--project", "prj_fake", "--param", "date=2026-11-16"})
	if err != nil || c.version != "active" || c.params["date"] != "2026-11-16" {
		t.Fatalf("%+v %v", c, err)
	}
}
