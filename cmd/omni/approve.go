package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const approveHelp = `omni approve — list what sessions are waiting on, and answer it

USAGE
    omni approve [--session <session>] [--json]
    omni approve <approval-id> [--reject | --always] [--response <json>] [--session <session>]

With no ID, approve lists the approvals waiting on someone. With one, it answers
that approval: yes, once, unless a flag says otherwise. Any client can answer, and
the first answer counts, so one that comes second fails and changes nothing.

Words after "the agent says" are the model's. They prove nothing.

A browser step is shown by what it would do: where, what it sends, in which
browser, and whether it can be undone. omni words all of it; a quoted value is
the exact text the step uses, which the model may have written.

A yes to a tainted session's approval can only come from a terminal of your own, in
the foreground, and not from inside a session. Anything can say no. That holds
from a paired device too: there, a yes to a tainted session's approval is
refused, and a no goes through.

FLAGS
    --reject             say no
    --always             say yes, for as long as the approval says that lasts
    --response <json>    the answer to a question from an MCP server
    --session <session>  only this session: an ID, the start of one, a name, or
                         <device>/<project>/<session> (or <device>/<session>) on
                         a paired device that allows approve; the list and the
                         answer both go to that device
    --json               one approval per line, as the daemon sent it
`

// approveArgs is the command line of approve.
type approveArgs struct {
	id       event.ApprovalID
	session  string
	decision event.ApprovalOption
	response json.RawMessage
	json     bool
}

// parseApprove reads approve's arguments. A nil result means it has dealt with them,
// and the command should return the code.
func parseApprove(args []string) (*approveArgs, int) {
	usage := func(format string, a ...any) (*approveArgs, int) {
		errorf(format+"\n", a...)
		fmt.Fprint(os.Stderr, approveHelp)
		return nil, exitUsage
	}
	a := &approveArgs{decision: event.AllowOnce}
	var reject, always bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value := func() (string, bool) {
			if i+1 == len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, approveHelp)
			return nil, exitOK
		case arg == "--json":
			a.json = true
		case arg == "--reject":
			reject = true
		case arg == "--always":
			always = true
		case arg == "--session":
			v, ok := value()
			if !ok {
				return usage("--session needs a session")
			}
			a.session = v
		case arg == "--response":
			v, ok := value()
			if !ok {
				return usage("--response needs a value")
			}
			var object map[string]any
			if err := json.Unmarshal([]byte(v), &object); err != nil || object == nil {
				return usage("--response %q is not a JSON object", v)
			}
			a.response = json.RawMessage(v)
		case strings.HasPrefix(arg, "-"):
			return usage("unknown approve argument %q", arg)
		case a.id != "":
			return usage("approve answers one approval at a time")
		default:
			a.id = event.ApprovalID(arg)
		}
	}
	switch {
	case reject && always:
		return usage("--reject and --always say opposite things")
	case reject && a.response != nil:
		return usage("a rejection takes no --response")
	case a.id == "" && (reject || always || a.response != nil):
		return usage("which approval? omni approve lists them")
	case a.id != "" && a.json:
		return usage("--json is for the list")
	case reject:
		a.decision = event.RejectOnce
	case always:
		a.decision = event.AllowAlways
	}
	return a, exitOK
}

func runApprove(inv *Invocation) int {
	a, code := parseApprove(inv.SubcommandArgs)
	if a == nil {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connectFor(ctx, &a.session)
	if err != nil {
		return report(err)
	}
	defer d.close()

	var session event.SessionID
	if a.session != "" {
		if session, err = resolveSession(ctx, d, a.session); err != nil {
			return report(err)
		}
	}
	var pending api.ListApprovalsResult
	if err := d.call(ctx, "approval.list", api.ListApprovalsParams{SessionID: session}, &pending); err != nil {
		return report(err)
	}
	if a.id == "" {
		return listApprovals(os.Stdout, pending.Approvals, a.json)
	}
	if err := decide(ctx, d, a, session, pending.Approvals); err != nil {
		return report(err)
	}
	return exitOK
}

// listApprovals shows what's waiting. Item.Text keeps omni's statements apart from
// the model's words, which is the difference this list exists to show.
func listApprovals(w io.Writer, pending []api.PendingApproval, asJSON bool) int {
	if len(pending) == 0 && !asJSON {
		fmt.Fprintln(os.Stderr, "nothing is waiting")
		return exitOK
	}
	for _, p := range pending {
		if asJSON {
			line, err := json.Marshal(p)
			if err != nil {
				return report(err)
			}
			fmt.Fprintf(w, "%s\n", line)
			continue
		}
		fmt.Fprintf(w, "%s  session %s\n", cell(string(p.Request.ApprovalID)), cell(string(p.SessionID)))
		fmt.Fprintf(w, "  %s\n", strings.ReplaceAll(event.Item{Body: p.Request}.Text(), "\n", "\n  "))
		s := p.Request.Subject
		// A step's consequence says what it does in omni's words, with its exact
		// values; the raw call would only say how.
		if s.Command != "" && s.Consequence == nil {
			fmt.Fprintf(w, "  %s: %s\n", cell(s.Tool), strconv.Quote(event.Clean(s.Command)))
		}
		if s.Document != nil {
			documentPreview(w, *s.Document)
		}
		if len(s.ResponseSchema) > 0 {
			fmt.Fprintf(w, "  --response takes: %s\n", cell(string(s.ResponseSchema)))
		}
		fmt.Fprintf(w, "  answers: %s\n", joinOptions(p.Request.Options))
	}
	if !asJSON {
		fmt.Fprintln(os.Stderr, "to answer one: omni approve <approval-id> [--reject | --always]")
	}
	return exitOK
}

// documentPreview shows what a document edit would change. The patch is the
// document's own words, so every line of it is fenced off behind "| ", where
// none can pass for a line of omni's.
func documentPreview(w io.Writer, d event.DocumentPreview) {
	what := "edits " + strconv.Quote(event.Clean(d.Path))
	switch {
	case d.New && d.Source != "":
		what = "makes " + strconv.Quote(event.Clean(d.Path)) + " from " + strconv.Quote(event.Clean(d.Source))
	case d.Source != "":
		what += " from " + strconv.Quote(event.Clean(d.Source))
	}
	fmt.Fprintf(w, "  document: %s, %d %s\n", what, d.Changes, map[bool]string{true: "change", false: "changes"}[d.Changes == 1])
	for _, line := range strings.Split(strings.TrimRight(d.Patch, "\n"), "\n") {
		fmt.Fprintf(w, "    | %s\n", event.Clean(line))
	}
	switch {
	case d.Omitted > 0:
		fmt.Fprintf(w, "  the change shown is cut short: %d of %d changes are left out\n", d.Omitted, d.Changes)
	case d.Cut:
		fmt.Fprintln(w, "  the change shown is cut short")
	}
}

// decide answers an approval. Where the request is still listed, an answer it can't
// take is stopped here, so nobody is told yes when the tool will hear no. One that
// isn't listed goes to the daemon anyway, which says whether it was ever there.
func decide(ctx context.Context, d *daemonConn, a *approveArgs, session event.SessionID, pending []api.PendingApproval) error {
	i := slices.IndexFunc(pending, func(p api.PendingApproval) bool { return p.Request.ApprovalID == a.id })
	if i >= 0 {
		if offered := pending[i].Request.Options; !slices.Contains(offered, a.decision) {
			return &failure{code: exitUsage, msg: fmt.Sprintf("approval %s doesn't offer %s", a.id, a.decision),
				hints: []string{"it offers: " + joinOptions(offered)}}
		}
		if pending[i].Request.Subject.Type == "ask" && a.decision != event.RejectOnce && a.response == nil {
			return &failure{code: exitUsage, msg: fmt.Sprintf("approval %s is a question: answer it with --response", a.id),
				hints: []string{"omni approve shows what it takes"}}
		}
	}
	// A session that isn't tainted needs no token, so one that can't be had isn't a
	// failure yet. It's why, if the daemon goes on to want one.
	var auth api.AuthenticateResult
	authErr := d.call(ctx, "approval.authenticate", api.Empty{}, &auth)
	var refused *api.Error
	if authErr != nil && !errors.As(authErr, &refused) {
		return authErr
	}
	var result api.SeqResult
	err := d.call(ctx, "approval.decide", api.DecideParams{
		ApprovalID:  a.id,
		ClientMsgID: rand.Text(),
		Decision:    a.decision,
		SessionID:   session,
		Response:    a.response,
		Token:       auth.Token,
	}, &result)
	if err != nil {
		var denied *api.Error
		if authErr != nil && errors.As(err, &denied) && denied.Data.Code == api.CodeNotPermitted {
			return &failure{code: exitUnavailable, msg: denied.Message, hints: []string{refused.Message}}
		}
		return err
	}
	fmt.Fprintf(os.Stdout, "%s: %s\n", a.id, a.decision)
	return nil
}

func joinOptions(options []event.ApprovalOption) string {
	words := make([]string, len(options))
	for i, o := range options {
		words[i] = string(o)
	}
	return strings.Join(words, ", ")
}
