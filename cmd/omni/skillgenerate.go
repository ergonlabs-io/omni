package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// generateCmd is what omni skill generate was asked.
type generateCmd struct {
	recording, project, path string
}

func parseGenerateArgs(args []string) (generateCmd, error) {
	var cmd generateCmd
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--project":
			if i+1 >= len(args) || args[i+1] == "" {
				return cmd, errors.New("--project needs a value")
			}
			i++
			cmd.project = args[i]
		case strings.HasPrefix(a, "-"):
			return cmd, fmt.Errorf("generate has no flag %s", a)
		default:
			rest = append(rest, a)
		}
	}
	if len(rest) != 1 {
		return cmd, fmt.Errorf("generate takes a recording's ID, and got %d words", len(rest))
	}
	cmd.recording = rest[0]
	return cmd, nil
}

func runSkillGenerate(args []string) int {
	cmd, err := parseGenerateArgs(args)
	if err != nil {
		errorf("%v\n", err)
		fmt.Fprint(os.Stderr, skillHelp)
		return exitUsage
	}
	if cmd.path, err = os.Getwd(); err != nil {
		return report(err)
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	if err := skillGenerate(ctx, d, cmd, os.Stdin, os.Stdout); err != nil {
		return report(err)
	}
	return exitOK
}

// fromPage is a text a page showed, quoted and marked as the page's.
func fromPage(s string) string { return strconv.Quote(clean(s)) + " (text from the page)" }

// skillGenerate is omni skill generate's conversation: each thing omni proposed, for
// the person to confirm or not, then the generation and what it wrote. Anything not
// confirmed stays unconfirmed, and a plan that needs it is refused.
func skillGenerate(ctx context.Context, d keyCaller, cmd generateCmd, in io.Reader, out io.Writer) error {
	lines := bufio.NewReader(in)
	yes := func(q string) bool {
		fmt.Fprintf(out, "%s [y/N] ", q)
		s, _ := lines.ReadString('\n')
		s = strings.ToLower(strings.TrimSpace(s))
		return s == "y" || s == "yes"
	}
	var auth api.AuthenticateResult
	if err := d.call(ctx, "approval.authenticate", api.Empty{}, &auth); err != nil {
		var refused *api.Error
		if errors.As(err, &refused) {
			return &failure{code: exitUnavailable, msg: "generating a skill is yours to do, from a terminal of your own: " + refused.Message}
		}
		return err
	}
	ref := api.SkillRecordRef{Path: cmd.path, RecordingID: cmd.recording, Token: auth.Token}
	if cmd.project != "" {
		ref.Path, ref.ProjectID = "", event.ProjectID(cmd.project)
	}
	var prep api.SkillGeneratePrep
	if err := d.call(ctx, "skill.generate.prepare", ref, &prep); err != nil {
		return err
	}
	if prep.ModelProblem != "" {
		return &failure{code: exitConfig, msg: prep.ModelProblem}
	}
	p := api.SkillGenerateParams{SkillRecordRef: ref}
	fmt.Fprintf(out, "Making %s from %s with %s. First, what omni proposed, for you to confirm.\n", clean(prep.Skill), clean(prep.RecordingID), clean(prep.Model))
	if prep.Pending {
		fmt.Fprintf(out, "Pending plan hash: %s\n", clean(prep.PendingHash))
		if !yes("This skill has a pending version already. Replace it?") {
			return errors.New("nothing was generated: the pending version stays")
		}
		p.Replace = true
		p.ReplaceHash = prep.PendingHash
	}
	if id := prep.Identity; id == nil {
		return errors.New("omni found no account in this recording, and a skill has to know whose data it reads: nothing was generated")
	} else if !id.Bound {
		if !yes(fmt.Sprintf("The account looks like %s, read from the page's %s. Is that the account this skill is for?", fromPage(id.ShownAs), id.Source)) {
			return errors.New("nothing was generated: the account isn't confirmed")
		}
		p.ConfirmIdentity = true
	}
	for _, m := range prep.Proposed {
		why := "it was undone"
		switch m.Reason {
		case "back":
			why = "it went back"
		case "superseded":
			why = "it was done again later"
		}
		if yes(fmt.Sprintf("Step %d (%s) looks like a detour: %s. Leave it out as a mistake?", m.Seq, fromPage(m.Field), why)) {
			p.Marks = append(p.Marks, m.Seq)
		}
	}
	for _, s := range prep.Starts {
		if yes(fmt.Sprintf("The recording began at %q. Start the skill at %q (step %d) instead?", clean(prep.Start), clean(s.Field), s.Seq)) {
			p.StartAt = s.Seq
			break
		}
	}
	decided := map[int]bool{}
	for _, dv := range prep.Derivations {
		if decided[dv.Seq] {
			continue
		}
		if yes(fmt.Sprintf("Step %d typed a date into %s that was %s when you recorded it. Work it out as %s each run?", dv.Seq, fromPage(dv.Field), strings.ReplaceAll(dv.Tag, "_", " "), strings.ReplaceAll(dv.Tag, "_", " "))) {
			p.Derivations = append(p.Derivations, api.SkillGenStep{Seq: dv.Seq, Tag: dv.Tag})
			decided[dv.Seq] = true
		}
	}
	for _, l := range prep.Links {
		if decided[l.Seq] {
			continue
		}
		if yes(fmt.Sprintf("Step %d typed into %s a value the page showed after step %d. Use what the page shows there each run?", l.Seq, fromPage(l.Field), l.AfterSeq)) {
			p.Links = append(p.Links, l.Seq)
			decided[l.Seq] = true
		}
	}
	for _, c := range prep.Constants {
		if decided[c.Seq] {
			continue
		}
		if yes(fmt.Sprintf("Is what you entered at step %d, into %s, the same every run? (No asks for it each run.)", c.Seq, fromPage(c.Field))) {
			p.Constants = append(p.Constants, c.Seq)
		}
	}
	if len(prep.Frames) > 0 {
		fmt.Fprintf(out, "%d masked pictures of steps omni couldn't describe can go with the request. Open them and look first:\n", len(prep.Frames))
		for _, f := range prep.Frames {
			fmt.Fprintf(out, "  step %d: %s\n", f.Seq, f.Path)
		}
		if yes("Send exactly these pictures with the request?") {
			for _, f := range prep.Frames {
				p.Frames = append(p.Frames, f.SHA256)
			}
		} else {
			fmt.Fprintln(out, "They won't be sent.")
		}
	}
	fmt.Fprintln(out, "Once the model has been asked, the pictures are deleted, sent or not.")
	var res api.SkillGenerateResult
	if err := d.call(ctx, "skill.generate", p, &res); err != nil {
		return err
	}
	fmt.Fprintf(out, "\nWrote a pending version of %s, %d steps, to %s.\n", clean(prep.Skill), res.Steps, res.Dir)
	if len(res.Outputs) > 0 {
		fmt.Fprintf(out, "Outputs: %s.\n", strings.Join(res.Outputs, ", "))
	}
	if res.FramesSent > 0 {
		fmt.Fprintf(out, "%d pictures went with the request.\n", res.FramesSent)
	}
	fmt.Fprintf(out, "\n%s\n", res.SkillMD)
	if len(res.Questions) > 0 {
		fmt.Fprintln(out, "The review will ask you:")
		for _, q := range res.Questions {
			fmt.Fprintf(out, "  - %s\n", q)
		}
	}
	fmt.Fprintln(out, "It isn't active: nothing runs until you have reviewed, tried and accepted it.")
	return nil
}
