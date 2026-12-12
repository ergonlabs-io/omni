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
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const approveHelp = `omni approve — list what sessions are waiting on, and answer it

USAGE
    omni approve [--session <session>] [--json | --whole]
    omni approve <approval-id> [--reject | --always] [--response <json>] [--session <session>]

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
    --always             say yes, for as long as the approval says that lasts
    --response <json>    the answer to a question from an MCP server
    --session <session>  only this session: an ID, the start of one, or a name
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
	json     bool
	whole    bool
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
		case arg == "--always":
			always = true
		case arg == "--session":
			v, ok := value()
			if !ok {
				return nil, usageErr(approveHelp, "--session needs a session")
			}
			a.session = v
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
		return nil, usageErr(approveHelp, "--reject and --always say opposite things")
	case reject && a.response != nil:
		return nil, usageErr(approveHelp, "a rejection takes no --response")
	case a.id == "" && (reject || always || a.response != nil):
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
		fmt.Fprintf(w, "%s  session %s\n", cell(string(p.Request.ApprovalID)), cell(string(p.SessionID)))
		fmt.Fprintf(w, "  %s\n", strings.ReplaceAll(event.Item{Body: p.Request}.Text(), "\n", "\n  "))
		s := p.Request.Subject
		// A step's consequence says what it does in omni's words, with its exact
		// values; the raw call would only say how.
		if s.Command != "" && s.Consequence == nil {
			fmt.Fprintf(w, "  %s: %s\n", cell(s.Tool), strconv.Quote(event.Clean(s.Command)))
		}
		if c := s.Consequence; c != nil {
			wholeAddresses(w, *c, read, whole)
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

// wholeEnds is how much of each end of a whole address the list shows, in
// characters, unless --whole asks for all of it. Data can sit anywhere in a query,
// padded out to push it past a bound, so the cut is in the middle and said in
// omni's words, with how to see the rest.
const wholeEnds = 1000

// wholeAddresses shows the addresses a step goes to with their query and fragment,
// which the log leaves out and keeps for the person as a capture. Data a navigation
// carries out is in the query, so a person can't judge one without it. A typed text
// stays withheld, as a terminal's scrollback keeps what it is shown.
//
// An address is the model's words, and may be a page's: it is quoted with every
// character that isn't printable ASCII escaped (strconv.QuoteToASCII), so a control
// character or terminal escape never acts, a line of omni's can't start in it, and a
// character that draws as nothing, such as a variation selector, still shows.
//
// Where the consequence names an address and no whole one can be shown, it says so,
// so a person never takes the cut address for all of it.
func wholeAddresses(w io.Writer, c event.Consequence, read readCapture, all bool) {
	expects := slices.ContainsFunc(c.Values, func(v event.ConsequenceValue) bool { return v.Label == event.ValueAddress })
	if c.Detail == nil || read == nil {
		if expects {
			fmt.Fprintln(w, "  whole address: isn't available to this client, so what its query sends isn't shown")
		}
		return
	}
	unread := func(why string) {
		if expects {
			fmt.Fprintf(w, "  whole address: couldn't be read: %s, so what its query sends isn't shown\n", why)
		}
	}
	if c.Detail.Session == "" {
		unread("the approval names no session that keeps it")
		return
	}
	data, gone, err := read(c.Detail.Session, *c.Detail)
	var kept struct {
		Values []event.ConsequenceValue `json:"values"`
	}
	switch {
	case err != nil:
		unread(cell(err.Error()))
		return
	case gone:
		if expects {
			fmt.Fprintln(w, "  whole address: no longer kept, so what its query sends isn't shown")
		}
		return
	case json.Unmarshal(data, &kept) != nil:
		unread("what is kept isn't omni's list of values")
		return
	}
	shown := 0
	for _, v := range kept.Values {
		if v.Label != event.ValueAddress {
			continue
		}
		shown++
		chars := []rune(strings.ToValidUTF8(v.Value, string(utf8.RuneError)))
		if all || len(chars) <= 2*wholeEnds {
			fmt.Fprintf(w, "  whole address: %s\n", strconv.QuoteToASCII(string(chars)))
			continue
		}
		fmt.Fprintf(w, "  whole address, start: %s\n", strconv.QuoteToASCII(string(chars[:wholeEnds])))
		fmt.Fprintf(w, "  whole address, end: %s\n", strconv.QuoteToASCII(string(chars[len(chars)-wholeEnds:])))
		fmt.Fprintf(w, "  whole address: %d characters between them are not shown, which may carry data; omni approve --whole shows them\n",
			len(chars)-2*wholeEnds)
	}
	if shown == 0 {
		unread("what is kept holds no address")
	}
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
