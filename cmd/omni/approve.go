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
	"strings"

	"github.com/ergonlabs-io/omni/internal/approvalview"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const approveHelp = `omni approve — list what sessions are waiting on, and answer it

USAGE
    omni approve [--session <session>] [--json | --whole]
    omni approve <approval-id> [--reject | --stop | --always] [--response <json>] [--digest <digest>] [--session <session>]

With no ID, approve lists the approvals waiting on someone. With one, it answers
that approval: yes, once, unless a flag says otherwise. Any client can answer, and
the first answer counts, so one that comes second fails and changes nothing.

Words after "the agent says" are the model's. They prove nothing.

A browser step is shown by what it would do: where, what it sends, in which
browser, and whether it can be undone. omni words all of it; a quoted value is
the exact text the step uses, which the model may have written. A step that goes
to an address shows it whole, query and all, as what the query carries is what
it sends. Anything in it that isn't printable ASCII is shown escaped, and a long
one is shown by its two ends unless --whole is given.

A yes to a tainted session's approval can only come from a terminal of your own, in
the foreground, and not from inside a session, or from the omni app. Anything can say
no.

FLAGS
    --reject             say no
    --stop               say no, and ask the agent to stop trying: nothing more
                         runs or is asked in this turn, and it tells you in words
                         what it did and couldn't do. Only for omni's own sessions
                         that no other session started
    --always             say yes, for as long as the approval says that lasts
    --response <json>    the answer to a question from an MCP server
    --session <session>  only this session: an ID, the start of one, or a name
    --digest <digest>    answer only the request the list showed with this
                         digest, not another that has taken its ID since
    --whole              show each whole address in full, however long
    --json               one approval per line, as the daemon sent it: an
                         address in it is cut, and session.readCapture reads
                         the whole one its consequence's detail names
`

// approveArgs is the command line of approve.
type approveArgs struct {
	id       event.ApprovalID
	session  string
	decision event.ApprovalOption
	response json.RawMessage
	stop     bool
	json     bool
	whole    bool
	digest   string
}

// parseApprove reads approve's arguments. A nil result means it has dealt with them,
// and the command should return the code.
func parseApprove(args []string) (*approveArgs, int) {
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
		case arg == "--whole":
			a.whole = true
		case arg == "--reject":
			reject = true
		case arg == "--stop":
			reject, a.stop = true, true
		case arg == "--always":
			always = true
		case arg == "--session":
			v, ok := value()
			if !ok {
				return nil, usageErr(approveHelp, "--session needs a session")
			}
			a.session = v
		case arg == "--digest":
			v, ok := value()
			if !ok || len(v) < shortDigest || strings.Trim(v, "0123456789abcdef") != "" {
				return nil, usageErr(approveHelp, "--digest needs the digest omni approve lists, %d or more of its characters", shortDigest)
			}
			a.digest = v
		case arg == "--response":
			v, ok := value()
			if !ok {
				return nil, usageErr(approveHelp, "--response needs a value")
			}
			var object map[string]any
			if err := json.Unmarshal([]byte(v), &object); err != nil || object == nil {
				return nil, usageErr(approveHelp, "--response %q is not a JSON object", v)
			}
			a.response = json.RawMessage(v)
		case strings.HasPrefix(arg, "-"):
			return nil, usageErr(approveHelp, "unknown approve argument %q", arg)
		case a.id != "":
			return nil, usageErr(approveHelp, "approve answers one approval at a time")
		default:
			a.id = event.ApprovalID(arg)
		}
	}
	switch {
	case reject && always:
		return nil, usageErr(approveHelp, "a no (--reject or --stop) and --always say opposite things")
	case reject && a.response != nil:
		return nil, usageErr(approveHelp, "a rejection takes no --response")
	case a.id == "" && (reject || always || a.response != nil || a.digest != ""):
		return nil, usageErr(approveHelp, "which approval? omni approve lists them")
	case a.id != "" && a.json:
		return nil, usageErr(approveHelp, "--json is for the list")
	case a.whole && (a.id != "" || a.json):
		return nil, usageErr(approveHelp, "--whole is for the list as it reads")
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
		read := func(session event.SessionID, ref event.Capture) ([]byte, bool, error) {
			var got api.ReadCaptureResult
			err := d.call(ctx, "session.readCapture", api.ReadCaptureParams{SessionID: session, SHA256: ref.SHA256}, &got)
			return got.Data, got.Gone, err
		}
		return listApprovals(os.Stdout, pending.Approvals, a.json, read, a.whole)
	}
	if err := decide(ctx, d, a, session, pending.Approvals); err != nil {
		return report(err)
	}
	return exitOK
}

// readCapture reads a capture a session's log names. gone says it is no longer kept.
type readCapture func(session event.SessionID, ref event.Capture) (data []byte, gone bool, err error)

// listApprovals shows what's waiting. Item.Text keeps omni's statements apart from
// the model's words, which is the difference this list exists to show. read, which
// may be nil, fetches a step's exact values, which the log keeps only as a capture.
func listApprovals(w io.Writer, pending []api.PendingApproval, asJSON bool, read readCapture, whole bool) int {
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
		fmt.Fprintf(w, "%s  session %s\n", idCell(string(p.Request.ApprovalID)), idCell(string(p.SessionID)))
		s := p.Request.Subject
		if s.Consequence != nil {
			// omni's own words for a step, its values quoted to ASCII in them.
			fmt.Fprintf(w, "  %s\n", strings.ReplaceAll(event.Item{Body: p.Request}.Text(), "\n", "\n  "))
		} else {
			// Only omni's words are bare; the agent's are quoted, whole.
			fmt.Fprint(w, "  approval needed")
			if p.Request.ReasonCode != "" {
				fmt.Fprintf(w, " (%s)", idCell(string(p.Request.ReasonCode)))
			}
			fmt.Fprintln(w)
			approvalview.AgentWords(w, "  ", p.Request, 0)
		}
		// A step's consequence says what it does in omni's words, with its exact
		// values; the raw call would only say how.
		if s.Command != "" && s.Consequence == nil {
			if err := approvalview.Call(w, "  ", s.Tool, s.Command); err != nil {
				fmt.Fprintf(w, "  %s, so all of it is shown as it is: %s\n", err, approvalview.Quote(s.Command))
			}
		}
		if c := s.Consequence; c != nil {
			approvalview.Addresses(w, "  ", *c, approvalview.ReadCapture(read), whole)
			approvalview.Withheld(w, "  ", *c)
		}
		if s.Document != nil {
			approvalview.Document(w, "  ", *s.Document)
		}
		if len(s.ResponseSchema) > 0 {
			fmt.Fprintf(w, "  --response takes: %s\n", approvalview.Quote(string(s.ResponseSchema)))
		}
		fmt.Fprintf(w, "  answers: %s\n", joinOptions(p.Request.Options))
		if len(p.Digest) >= shortDigest {
			fmt.Fprintf(w, "  digest: %s\n", p.Digest[:shortDigest])
		}
	}
	if !asJSON {
		fmt.Fprintln(os.Stderr, "to answer one: omni approve <approval-id> [--reject | --always]")
	}
	return exitOK
}

// idCell shows an ID as it has to be typed back: bare if it is plain, quoted to ASCII
// if anything in it isn't, so nothing in it hides.
func idCell(id string) string {
	if id != "" && strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.:-") == "" {
		return id
	}
	return approvalview.Quote(id)
}

// shortDigest is how much of a request's digest the list shows, and --digest needs.
const shortDigest = 16

// wholeEnds is how much of each end of a whole address the list shows, unless --whole
// asks for all of it.
const wholeEnds = approvalview.WholeEnds

// decide answers an approval. Where the request is still listed, an answer it can't
// take is stopped here, so nobody is told yes when the tool will hear no. One that
// isn't listed goes to the daemon anyway, which says whether it was ever there.
func decide(ctx context.Context, d *daemonConn, a *approveArgs, session event.SessionID, pending []api.PendingApproval) error {
	i := slices.IndexFunc(pending, func(p api.PendingApproval) bool { return p.Request.ApprovalID == a.id })
	shared := 0
	for _, p := range pending {
		if p.Request.ApprovalID == a.id {
			shared++
		}
	}
	if shared > 1 {
		return &failure{code: exitUsage, msg: fmt.Sprintf("approval %s is waiting in %d sessions", idCell(string(a.id)), shared),
			hints: []string{"name one with --session: omni approve lists the session of each"}}
	}
	if i < 0 && a.digest != "" {
		return &failure{code: exitUnavailable, msg: fmt.Sprintf("approval %s isn't waiting, so it isn't the request with digest %s", a.id, a.digest)}
	}
	if i >= 0 {
		// What is answered is the request as listed just now: say which, in case it
		// isn't the one read earlier, by what it does and its digest.
		p := pending[i]
		if a.digest != "" && !strings.HasPrefix(p.Digest, a.digest) {
			return &failure{code: exitUnavailable, msg: fmt.Sprintf("approval %s isn't the request with digest %s any more: it changed after it was listed", a.id, a.digest),
				hints: []string{"omni approve lists it as it is now"}}
		}
		what := p.Request.Subject.Command
		if what == "" || p.Request.Subject.Consequence != nil {
			what = event.Item{Body: p.Request}.Text()
		}
		said := approvalview.Quote(what)
		if r := []rune(what); len(r) > 200 {
			said = approvalview.Quote(string(r[:200])) + fmt.Sprintf(" and %d characters more", len(r)-200)
		}
		fmt.Fprintf(os.Stderr, "answering %s, digest %s: %s\n", idCell(string(a.id)), idCell(p.Digest[:min(len(p.Digest), shortDigest)]), said)
		if offered := pending[i].Request.Options; !slices.Contains(offered, a.decision) {
			return &failure{code: exitUsage, msg: fmt.Sprintf("approval %s doesn't offer %s", a.id, a.decision),
				hints: []string{"it offers: " + joinOptions(offered)}}
		}
		// A yes to typing that a terminal doesn't show would be a yes to text the person
		// never read: the list withholds it, as a terminal keeps what it shows. omni's
		// own dialog and the app show it whole, so the yes is given there.
		if c := pending[i].Request.Subject.Consequence; c != nil && strings.HasPrefix(string(a.decision), "allow") &&
			slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return event.IsWithheld(v.Value) }) {
			return &failure{code: exitUsage, msg: fmt.Sprintf("approval %s types text this terminal doesn't show, so it can't be allowed here", a.id),
				hints: []string{"allow it in the omni app, which shows the text whole, or reject it here with --reject"}}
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
	err := d.call(ctx, "approval.decide", answerFor(a, session, pending, auth.Token), &result)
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

// answerFor is what decide sends. It names the request as listed just now, so one
// that has taken the same ID since is refused, not answered.
func answerFor(a *approveArgs, session event.SessionID, pending []api.PendingApproval, token string) api.DecideParams {
	p := api.DecideParams{
		ApprovalID:  a.id,
		ClientMsgID: rand.Text(),
		Decision:    a.decision,
		SessionID:   session,
		Response:    a.response,
		Token:       token,
		Stop:        a.stop,
	}
	if i := slices.IndexFunc(pending, func(p api.PendingApproval) bool { return p.Request.ApprovalID == a.id }); i >= 0 {
		p.RequestDigest = pending[i].Digest
	}
	return p
}

func joinOptions(options []event.ApprovalOption) string {
	words := make([]string, len(options))
	for i, o := range options {
		words[i] = string(o)
	}
	return strings.Join(words, ", ")
}
