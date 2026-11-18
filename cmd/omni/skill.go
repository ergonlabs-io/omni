package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

const skillHelp = `omni skill: recorded skills (teach by demonstration)

Usage:
    omni skill record <name> <practice url> [--from typed|link|bookmark] [--site <url>]... [--project <project id>]
    omni skill generate <recording> [--project <project id>]
    omni skill list [--project <project id>]
    omni skill show|review|try|run|accept|reject|archive|purge <name> [--project <id>]
    omni skill rollback <name> --version v<N> [--project <id>]

try and run take --param name=value. Every change shows its plan hash and asks for
your confirmation in your own terminal. Accept needs a passed trial of that plan.

record opens the practice browser in a window at <practice url> and records what you
do there: clicks, typing and where each step went. The practice site omni ships is a
made-up brokerage, practice://portfolio/ (start at practice://portfolio/promo to
start on its offer page). omni serves it on this computer only, for the recording,
and again for each try or run of a skill recorded there; it stops when they end. It asks first,
in one sentence, what the workflow is for. While it records, type one of these and
press Enter:

    n <words>   a note on the last step (n alone asks for the words)
    o <name>    the element you last clicked is an output, called <name>
    m           the last step was a mistake
    p           pause, or resume, recording
    (Enter)     stop

Passwords, card numbers and codes are kept out by best-effort detection, and so is
everything on a sign-in page: pause with p before anything you'd rather omni didn't
see. --from says how you reached <url> (typed by default). --site adds another
practice site the workflow reaches, such as a frame's.

generate makes a pending version of the skill from a recording, with the model this
project's settings name (native.model) and no other. It first asks you to confirm what
omni proposed: the account, the steps that look like detours, where the skill should
start, how each typed value is filled each run, and any masked pictures, which go with
the request only if you say so after looking at them. A model only chooses among what
you recorded, and omni refuses a plan that does anything else. The pending version becomes active only after review, a passed trial, and accept.
Review offers input chips and asks the generated questions. Change start pages and
links through generate; its masked-frame preview is confirmed before model use.
Recorded skills are off unless recorded_skills = true under [native] in omni.conf.
`

// runSkill is omni skill, recorded skills (teach by demonstration). It is off unless
// native.recorded_skills is on in omni.conf: with it off, there is no practice browser,
// no skillrun session and no command.
func runSkill(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprint(os.Stdout, skillHelp)
		return exitOK
	}
	eff, err := loadHere("")
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	if !eff.NativeRecordedSkills.V || len(args) == 0 {
		return skill(os.Stderr, eff.NativeRecordedSkills.V)
	}
	if args[0] != "record" && args[0] != "generate" {
		return runSkillStore(args)
	}
	if args[0] == "generate" {
		return runSkillGenerate(args[1:])
	}
	cmd, err := parseRecordArgs(args[1:])
	if err != nil {
		errorf("%v\n", err)
		fmt.Fprint(os.Stderr, skillHelp)
		return exitUsage
	}
	wd, err := os.Getwd()
	if err != nil {
		return report(err)
	}
	cmd.path = wd
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	if err := skillRecord(ctx, d, cmd, os.Stdin, os.Stdout); err != nil {
		return report(err)
	}
	return exitOK
}

func skill(errOut io.Writer, on bool) int {
	if !on {
		fmt.Fprintf(errOut, "omni: %v.\n", skillrun.ErrOff)
		return exitConfig
	}
	fmt.Fprintln(errOut, "omni: recorded skills are on. Use omni skill --help for record, generate, list, show, review, try, run, accept, reject, rollback, archive and purge.")
	return exitUsage
}

// recordCmd is what omni skill record was asked.
type recordCmd struct {
	name, url, how, project, path string
	sites                         []string
}

func parseRecordArgs(args []string) (recordCmd, error) {
	cmd := recordCmd{how: "typed"}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) || args[i+1] == "" {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch a {
		case "--from":
			var v string
			if v, err = next(); err == nil {
				switch v {
				case "typed":
					cmd.how = "typed"
				case "link":
					cmd.how = "link_from_outside"
				case "bookmark":
					cmd.how = "bookmark"
				default:
					err = fmt.Errorf("--from is typed, link or bookmark, not %q", v)
				}
			}
		case "--site":
			var v string
			if v, err = next(); err == nil {
				cmd.sites = append(cmd.sites, v)
			}
		case "--project":
			cmd.project, err = next()
		default:
			if strings.HasPrefix(a, "-") {
				err = fmt.Errorf("record has no flag %s", a)
			}
			rest = append(rest, a)
		}
		if err != nil {
			return cmd, err
		}
	}
	if len(rest) != 2 {
		return cmd, fmt.Errorf("record takes a skill's name and an address, and got %d words", len(rest))
	}
	cmd.name, cmd.url = rest[0], rest[1]
	return cmd, nil
}

// skillRecord is omni skill record's conversation: the goal, then the keys while the
// person works in the window, then what the recording holds.
func skillRecord(ctx context.Context, d keyCaller, cmd recordCmd, in io.Reader, out io.Writer) error {
	lines := bufio.NewReader(in)
	read := func() (string, bool) {
		s, err := lines.ReadString('\n')
		if err != nil && s == "" {
			return "", false
		}
		return strings.TrimRight(s, "\r\n"), true
	}
	fmt.Fprint(out, "In one sentence, what is this workflow for? ")
	goal, ok := read()
	if !ok {
		return errors.New("no goal was given, so nothing was recorded")
	}
	var auth api.AuthenticateResult
	if err := d.call(ctx, "approval.authenticate", api.Empty{}, &auth); err != nil {
		var refused *api.Error
		if errors.As(err, &refused) {
			return &failure{code: exitUnavailable, msg: "recording a skill is yours to do, from a terminal of your own: " + refused.Message}
		}
		return err
	}
	ref := api.SkillRecordRef{Path: cmd.path}
	if cmd.project != "" {
		ref = api.SkillRecordRef{ProjectID: event.ProjectID(cmd.project)}
	}
	var st api.SkillRecordStatus
	if err := d.call(ctx, "skill.record.start", api.SkillRecordStartParams{ProjectID: ref.ProjectID, Path: ref.Path, Name: cmd.name, URL: cmd.url, How: cmd.how, Goal: goal, Sites: cmd.sites, Token: auth.Token}, &st); err != nil {
		return err
	}
	ref.RecordingID = st.RecordingID
	// Every control is the person's too: a process inside a session can't steer it.
	ref.Token = auth.Token
	fmt.Fprintf(out, "Recording %s in the practice browser's window. Do the workflow there, as you would.\n", clean(cmd.name))
	fmt.Fprintln(out, "Type n <words> for a note, o <name> to mark what you last clicked as an output, m to mark a mistake, p to pause, or press Enter to stop.")
	control := func(op, text, name string) (api.SkillRecordStatus, error) {
		var got api.SkillRecordStatus
		err := d.call(ctx, "skill.record.control", api.SkillRecordControlParams{SkillRecordRef: ref, Op: op, Text: text, Name: name}, &got)
		return got, err
	}
	paused := false
	for {
		line, ok := read()
		if !ok || ctx.Err() != nil {
			break
		}
		word, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		arg = strings.TrimSpace(arg)
		var err error
		switch word {
		case "":
			goto stop
		case "n":
			if arg == "" {
				fmt.Fprint(out, "Note: ")
				arg, _ = read()
			}
			if _, err = control("note", arg, ""); err == nil {
				fmt.Fprintln(out, "Noted.")
			}
		case "o":
			var got api.SkillRecordStatus
			if got, err = control("output", "", arg); err == nil {
				fmt.Fprintf(out, "Marked as output %s (step %d).\n", clean(arg), got.Seq)
			}
		case "m":
			var got api.SkillRecordStatus
			if got, err = control("mistake", "", ""); err == nil {
				fmt.Fprintf(out, "Step %d is marked as a mistake.\n", got.Seq)
			}
		case "p":
			op := "pause"
			if paused {
				op = "resume"
			}
			if _, err = control(op, "", ""); err == nil {
				paused = !paused
				if paused {
					fmt.Fprintln(out, "Paused: nothing you do is recorded until you type p again.")
				} else {
					fmt.Fprintln(out, "Recording again.")
				}
			}
		default:
			fmt.Fprintln(out, "Type n, o <name>, m or p, or press Enter to stop.")
		}
		if err != nil {
			fmt.Fprintf(out, "omni: %v\n", err)
		}
	}
stop:
	var sum api.SkillRecordSummary
	if err := d.call(context.WithoutCancel(ctx), "skill.record.stop", ref, &sum); err != nil {
		return err
	}
	printRecordSummary(out, sum)
	return nil
}

func printRecordSummary(out io.Writer, s api.SkillRecordSummary) {
	fmt.Fprintf(out, "Recorded %d steps as %s (%s).\n", s.Steps, s.RecordingID, s.State)
	for _, seq := range s.WriteSteps {
		fmt.Fprintf(out, "Step %d sent a change to the site: it is a write step, and is shown as one before the first trial.\n", seq)
	}
	if len(s.Proposed) > 0 {
		fmt.Fprintf(out, "omni thinks steps %s were detours (undone or typed again), and offers them as mistakes for you to confirm.\n", joinInts(s.Proposed))
	}
	if len(s.Mistakes) > 0 {
		fmt.Fprintf(out, "You marked steps %s as mistakes.\n", joinInts(s.Mistakes))
	}
	if len(s.Ambiguous) > 0 {
		fmt.Fprintf(out, "Steps %s acted on something more than one element on the page matched: the review asks which.\n", joinInts(s.Ambiguous))
	}
	if len(s.Outputs) > 0 {
		fmt.Fprintf(out, "Outputs: %s.\n", strings.Join(s.Outputs, ", "))
	}
	if s.Signins > 0 {
		fmt.Fprintln(out, "A sign-in happened: nothing on its pages was kept.")
	}
	if s.IdentityShown != "" {
		fmt.Fprintf(out, "The account looks like %q (text from the page), read from the %s: you confirm it at review.\n", s.IdentityShown, s.IdentitySource)
	}
	if s.Frames > 0 {
		fmt.Fprintf(out, "%d pictures of steps omni couldn't describe are kept, masked, and go nowhere until you have seen and confirmed them.\n", s.Frames)
	}
}

func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = fmt.Sprint(x)
	}
	return strings.Join(parts, ", ")
}
