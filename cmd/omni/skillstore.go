package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

type skillStoreCmd struct {
	op, name, version, project, path string
	params                           map[string]string
}

func parseSkillStoreArgs(args []string) (skillStoreCmd, error) {
	c := skillStoreCmd{params: map[string]string{}}
	if len(args) == 0 {
		return c, errors.New("skill needs a command")
	}
	c.op = args[0]
	if !slices.Contains([]string{"list", "show", "review", "try", "run", "accept", "reject", "rollback", "archive", "purge"}, c.op) {
		return c, fmt.Errorf("unknown skill command %q", c.op)
	}
	var rest []string
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--project", "--version", "--param":
			if i+1 == len(args) {
				return c, fmt.Errorf("%s needs a value", a)
			}
			i++
			switch a {
			case "--project":
				c.project = args[i]
			case "--version":
				c.version = args[i]
			case "--param":
				k, v, ok := strings.Cut(args[i], "=")
				if !ok || k == "" {
					return c, errors.New("--param is name=value")
				}
				c.params[k] = v
			}
		default:
			if strings.HasPrefix(a, "-") {
				return c, fmt.Errorf("unknown flag %s", a)
			}
			rest = append(rest, a)
		}
	}
	if c.op == "list" {
		if len(rest) != 0 {
			return c, errors.New("list takes no skill name")
		}
	} else {
		if len(rest) != 1 {
			return c, errors.New("this command takes one skill name")
		}
		c.name = rest[0]
	}
	if c.op == "rollback" && c.version == "" {
		return c, errors.New("rollback needs --version v<N>")
	}
	if c.op == "run" && c.version == "" {
		c.version = "active"
	}
	if c.op == "try" || c.op == "accept" || c.op == "review" || c.op == "reject" {
		if c.version != "" && c.version != "pending" {
			return c, errors.New("this command uses the pending version")
		}
		c.version = "pending"
	}
	if len(c.params) > 0 && c.op != "try" && c.op != "run" {
		return c, errors.New("--param is for try and run")
	}
	return c, nil
}
func runSkillStore(args []string) int {
	c, err := parseSkillStoreArgs(args)
	if err != nil {
		return report(err)
	}
	c.path, err = os.Getwd()
	if err != nil {
		return report(err)
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	if err = skillStoreCLI(ctx, d, c, os.Stdin, os.Stdout); err != nil {
		return report(err)
	}
	return exitOK
}
func skillStoreCLI(ctx context.Context, d keyCaller, c skillStoreCmd, in io.Reader, out io.Writer) error {
	var auth api.AuthenticateResult
	if err := d.call(ctx, "approval.authenticate", api.Empty{}, &auth); err != nil {
		return err
	}
	ref := api.SkillRef{Path: c.path, Name: c.name, Version: c.version, Token: auth.Token}
	if c.project != "" {
		ref.Path = ""
		ref.ProjectID = event.ProjectID(c.project)
	}
	if c.op == "list" {
		var rows api.SkillListResult
		if err := d.call(ctx, "skill.list", ref, &rows); err != nil {
			return err
		}
		for _, s := range rows.Skills {
			stranded := ""
			if s.Stranded {
				stranded = "  stranded: show or purge it"
			}
			fmt.Fprintf(out, "%s  active=%s  pending=%s  latest=%s %s%s\n", clean(s.Name), clean(s.Active), clean(s.Pending), clean(s.Latest), clean(s.State), stranded)
		}
		return nil
	}
	var v skillstore.View
	if err := whileBusy(ctx, func() error { return d.call(ctx, "skill.show", ref, &v) }); err != nil {
		return err
	}
	ref.Version = v.Ref
	if v.Stranded != "" {
		fmt.Fprintf(out, "%s has no version omni can show: %s\nInventory: %s\n", clean(v.Name), strings.Join(fullLines(v.Stranded), " "), clean(v.Inventory))
		if c.op != "show" && c.op != "purge" {
			return errors.New("only omni skill purge can change this skill")
		}
		v.Plan = &skillrun.Plan{}
	} else {
		fmt.Fprintf(out, "%s %s · %s\nPlan hash: %s\nInventory: %s\n", clean(v.Name), clean(v.Ref), clean(v.Meta.State), clean(v.Meta.PlanHash), clean(v.Inventory))
		printPlan(out, v.SkillMD, v.Plan)
	}
	if v.Plan == nil {
		if v.Meta.Tombstone == "" {
			return errors.New("daemon returned no skill plan")
		}
		if c.op != "show" && c.op != "purge" {
			return errors.New("this version was scrubbed")
		}
		v.Plan = &skillrun.Plan{}
	}
	if v.Plan.Identity != nil && v.Plan.Identity.Account != nil {
		a := v.Plan.Identity.Account
		fmt.Fprintf(out, "Account %s; binding %s; identifier source %s at step %s.\n", fromPage(a.ShownAs), clean(a.ConfirmedBy), clean(a.Source.Kind), clean(a.Source.StepID))
	}
	if len(v.Plan.Steps) > 0 {
		fmt.Fprintf(out, "Start page: %s. Change the start page or a link confirmation with omni skill generate's recorded choices.\n", fromPage(v.Plan.Steps[0].Path))
	}
	for _, st := range v.Plan.Steps {
		if st.Value != nil && st.Value.Output != "" {
			fmt.Fprintf(out, "Step %s uses the confirmed link from output %s.\n", clean(st.StepID), clean(st.Value.Output))
		}
	}
	if v.Trial != nil {
		fmt.Fprintf(out, "Trial: %s (plan %s).\n", clean(v.Trial.State), clean(v.Trial.PlanHash))
	}
	if c.op == "show" {
		return nil
	}
	lines := bufio.NewReader(in)
	readLine := func(prompt string) (string, error) {
		fmt.Fprint(out, prompt)
		s, err := lines.ReadString('\n')
		if err != nil {
			return "", errors.New("no answer was given; nothing changed")
		}
		return strings.TrimSpace(s), nil
	}
	yes := func(prompt string) error {
		s, err := readLine(prompt + " [y/N] ")
		if err != nil {
			return err
		}
		if s != "y" && s != "yes" {
			return errors.New("not confirmed; nothing changed")
		}
		return nil
	}
	mutation := api.SkillMutation{SkillRef: ref, PlanHash: v.Meta.PlanHash, Active: v.Active, Inventory: v.Inventory}
	if c.op == "review" {
		chips := map[string]skillrun.Param{}
		keys := make([]string, 0, len(v.Plan.Params))
		for k := range v.Plan.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			p := v.Plan.Params[k]
			mode, err := readLine(fmt.Sprintf("Input %s (%s): Enter keeps it; a asks each run; c sets a constant; t derives today's date: ", clean(k), clean(p.Type)))
			if err != nil {
				return err
			}
			switch mode {
			case "":
				continue
			case "a":
				p.Value = ""
				p.Derive = ""
				p.TZ = ""
			case "c":
				value, err := readLine("Constant (kept in this skill): ")
				if err != nil {
					return err
				}
				p.Value = value
				p.Derive = ""
				p.TZ = ""
			case "t":
				if p.Type != "date" {
					return errors.New("today needs a date input")
				}
				p.Value = ""
				p.Derive = "today"
				p.TZ = "person"
			default:
				return errors.New("unknown input chip")
			}
			chips[k] = p
		}
		answers := make([]string, len(v.Questions))
		for i, q := range v.Questions {
			a, err := readLine(clean(q.Text) + " ")
			if err != nil {
				return err
			}
			answers[i] = a
		}
		if err := yes("Save this review of plan " + v.Meta.PlanHash + "?"); err != nil {
			return err
		}
		var reviewed skillstore.View
		if err := d.call(ctx, "skill.review", api.SkillReviewParams{SkillMutation: mutation, Chips: chips, Answers: answers}, &reviewed); err != nil {
			return err
		}
		fmt.Fprintf(out, "Reviewed plan %s. Try this plan before accepting it.\n", clean(reviewed.Meta.PlanHash))
		return nil
	}
	if c.op == "try" || c.op == "run" {
		keys := make([]string, 0, len(v.Plan.Params))
		for k := range v.Plan.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			p := v.Plan.Params[k]
			if p.Derive != "" || p.Value != "" {
				continue
			}
			if _, ok := c.params[k]; ok {
				continue
			}
			a, err := readLine("Value for " + clean(k) + ": ")
			if err != nil {
				return err
			}
			c.params[k] = a
		}
		if err := yes("Start " + c.op + " of plan " + v.Meta.PlanHash + "?"); err != nil {
			return err
		}
		var run api.SkillRunResult
		if err := d.call(ctx, "skill."+c.op, api.SkillRunParams{SkillMutation: mutation, Params: c.params}, &run); err != nil {
			return err
		}
		fmt.Fprintf(out, "Session %s. Answer its questions with omni approve in another terminal.\n", clean(string(run.SessionID)))
		for {
			var result api.SkillResult
			err := d.call(ctx, "skill.result", api.SkillResultParams{SkillRef: ref, SessionID: run.SessionID}, &result)
			if skillBusy(err) {
				// Another change holds the skill for now; the run goes on regardless.
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(250 * time.Millisecond):
				}
				continue
			}
			if err != nil {
				return err
			}
			if result.Record.State != "running" {
				fmt.Fprintf(out, "%s: %s\n", c.op, clean(result.Record.State))
				if result.Evidence != nil {
					printOutputs(out, result.Evidence.Outputs)
				}
				if result.Record.State != skillrun.Passed {
					return fmt.Errorf("skill %s ended %s", c.op, clean(result.Record.State))
				}
				if c.op == "try" {
					if result.Evidence == nil {
						return errors.New("trial captures expired: try again before accepting")
					}
					if err := yes("Are these outputs correct for the account and period shown?"); err != nil {
						return err
					}
					confirm := api.SkillConfirmTrialParams{SkillMutation: mutation, SessionID: run.SessionID, CaptureHash: result.Record.CaptureHash}
					// A busy skill is waited out: the result is fetched again, which
					// shows the same captures afresh, and the confirmation is retried
					// bound to the hash the person just confirmed.
					err := whileBusy(ctx, func() error {
						err := d.call(ctx, "skill.trial.confirm", confirm, &api.Empty{})
						if !skillBusy(err) {
							return err
						}
						var again api.SkillResult
						if e := whileBusy(ctx, func() error {
							return d.call(ctx, "skill.result", api.SkillResultParams{SkillRef: ref, SessionID: run.SessionID}, &again)
						}); e != nil {
							return e
						}
						if again.Evidence == nil || again.Record.CaptureHash != confirm.CaptureHash {
							return errors.New("the trial's outputs changed or expired while omni waited: try again before accepting")
						}
						return err
					})
					if err != nil {
						return err
					}
					fmt.Fprintln(out, "Trial outputs confirmed. Use omni skill accept to activate this plan.")
				}
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	prompt := c.op + " plan " + v.Meta.PlanHash + "?"
	if c.op == "purge" {
		prompt = "Permanently purge this skill, all its versions, recordings, captures and identity key (inventory " + v.Inventory + ")?"
	}
	if err := yes(prompt); err != nil {
		return err
	}
	if err := d.call(ctx, "skill."+c.op, mutation, &api.Empty{}); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s completed for %s.\n", c.op, clean(v.Name))
	return nil
}
