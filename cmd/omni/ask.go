package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// askWait is how long ask waits unless told otherwise. A question can take a while to
// answer, as a session may have work to do first.
const askWait = 10 * time.Minute

const askHelp = `omni ask — put a question to a session, and print its answer

USAGE
    omni ask <session> <question> [--now] [--timeout <duration>]

<session> is an ID, an unambiguous start of one, a name or an address on this device.
The question goes in as your own message, as it does from omni chat, and only the
answer goes to stdout. The answer is the last thing the session says in the turn that
read your question. If it's busy, that may be a turn already running.

Exits 75 if no answer comes in time, or 69 if the session can't give one. A question
that has been sent stays sent, so the session can still answer after ask has gone:
omni attach shows it. A session that needs an approval waits for one like any other,
and ask says so on stderr.

A wrapped session reads only the terminal it runs in, so ask refuses those.

FLAGS
    --now                 don't wait for the session's running step: cut off the
                          response it is writing, and the commands and reads it is
                          running, and send the question at once, in the same turn.
                          Edits, pushes and anything else that writes or reaches
                          out finish first. Only omni's own sessions take this,
                          and only from you: a command a session started can't.
    --timeout <duration>  how long to wait, such as 30s or 1h (default 10m)

Without --now, a question sent while the session is busy goes in at its next
request, once the response and calls under way have finished.

Put -- before a question that starts with a dash.
`

// askArgs is the command line of ask.
type askArgs struct {
	session  string
	question string
	timeout  time.Duration
	now      bool
}

// parseAsk reads ask's arguments. A nil result means it has dealt with them, and the
// command should return the code.
func parseAsk(args []string) (*askArgs, int) {
	a := &askArgs{timeout: askWait}
	var named []string
	setTimeout := func(v string) bool {
		d, err := time.ParseDuration(v)
		a.timeout = d
		return err == nil && d > 0
	}
	flags := true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case !flags:
			named = append(named, arg)
		case arg == "--":
			flags = false
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, askHelp)
			return nil, exitOK
		case arg == "--now":
			a.now = true
		case arg == "--timeout":
			i++
			if i == len(args) {
				return nil, usageErr(askHelp, "--timeout needs a duration")
			}
			if !setTimeout(args[i]) {
				return nil, usageErr(askHelp, "--timeout needs a duration like 30s, not %q", args[i])
			}
		case strings.HasPrefix(arg, "--timeout="):
			if v := strings.TrimPrefix(arg, "--timeout="); !setTimeout(v) {
				return nil, usageErr(askHelp, "--timeout needs a duration like 30s, not %q", v)
			}
		case strings.HasPrefix(arg, "-"):
			return nil, usageErr(askHelp, "unknown ask argument %q", arg)
		default:
			named = append(named, arg)
		}
	}
	if len(named) != 2 {
		return nil, usageErr(askHelp, "ask takes a session and a question, and got %d arguments: quote the question", len(named))
	}
	a.session, a.question = named[0], named[1]
	if strings.TrimSpace(a.question) == "" {
		return nil, usageErr(askHelp, "the question is empty")
	}
	return a, exitOK
}

func runAsk(inv *Invocation) int {
	a, code := parseAsk(inv.SubcommandArgs)
	if a == nil {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	wait, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	answer, err := ask(wait, d, a)
	if err == nil {
		fmt.Fprintln(os.Stdout, answer)
		return exitOK
	}
	still := fmt.Sprintf("if the question got there it's still with the session: omni attach %s", a.session)
	switch {
	case ctx.Err() != nil:
		return report(&failure{code: exitUnavailable, msg: "left before an answer came", hints: []string{still}})
	case wait.Err() != nil:
		return report(&failure{code: exitTimeout, msg: fmt.Sprintf("no answer from %s within %s", a.session, a.timeout), hints: []string{
			still,
			"give it longer with --timeout, and see whether it's waiting on you: omni approve",
		}})
	}
	return report(err)
}

// ask puts the question and waits for the answer. Following starts at the question's
// own entry, so nothing that comes after it can be missed, whatever the session does
// before this gets there. The follower prints to nowhere: only the answer goes out.
func ask(ctx context.Context, d *daemonConn, a *askArgs) (string, error) {
	id, err := resolveSession(ctx, d, a.session)
	if err != nil {
		return "", err
	}
	var sent api.SubmitResult
	params := api.SubmitParams{
		SessionID:   id,
		ClientMsgID: rand.Text(),
		Input:       api.Input{Content: []event.Part{{Type: event.PartText, Text: a.question}}},
	}
	if a.now {
		params.Mode = event.ModeNow
	}
	err = d.call(ctx, "session.submit", params, &sent)
	if err != nil {
		return "", err
	}
	w := &awaited{warn: os.Stderr}
	// attach is the way back in, if the daemon is lost: ask would ask again.
	f := newFollower(d, id, "attach", followArgs{from: &sent.Seq, out: io.Discard})
	f.watch = func(e event.Entry) {
		if w.take(e) {
			f.finishAt(e.Seq)
		}
	}
	if err := f.run(ctx); err != nil {
		return "", busyHint(err)
	}
	return w.result(f)
}

// awaited reads a session's log from a question on, for the turn that answers it.
type awaited struct {
	warn io.Writer

	read   bool   // a request has gone to a model with the question in it
	answer string // the last thing said since then
	end    string // the notice that ended the wait
	why    string // and what it said
	told   map[event.ApprovalID]bool
}

// take reads the next entry, and reports whether that was the end.
//
// A turn that ends after the question isn't always the turn that read it. Input lands
// on the log at once, and a session in the middle of a response finishes that first,
// so what it says then was written without the question. A step takes its place on
// the log as an empty slot and its request reads up to there, so it's an empty slot
// after the question, or a turn started after it, that means a model has seen it.
//
// A stopped turn ends the wait whether it had read the question or not, as input that
// has been stopped starts no turn of its own.
func (w *awaited) take(e event.Entry) bool {
	switch b := e.Item.Body.(type) {
	case event.ModelOutput:
		if len(b.Items) == 0 {
			w.read = true
		}
	case event.AssistantMessage:
		if text := said(b.Content); w.read && text != "" {
			w.answer = text
		}
	case event.ApprovalRequest:
		if !w.told[b.ApprovalID] {
			if w.told == nil {
				w.told = map[event.ApprovalID]bool{}
			}
			w.told[b.ApprovalID] = true
			fmt.Fprintf(w.warn, "the session is waiting on approval %s: omni approve\n", cell(string(b.ApprovalID)))
		}
	case event.Notice:
		switch {
		case b.Code == api.NoticeTurnStarted:
			w.read = true
		case b.Code == api.NoticeResponseStopped && w.read:
			fmt.Fprintln(w.warn, cell(b.Text))
		case !api.TurnOver(b.Code):
		case w.read || b.Code == api.NoticeTurnInterrupted || api.CannotRun(b.Code):
			w.end, w.why = b.Code, b.Text
			return true
		}
	}
	return false
}

// said is what a message says in words, with nothing in it that a terminal would act
// on. Text would indent it, and this is for a script as much as for a person.
func said(parts []event.Part) string {
	var text []string
	for _, p := range parts {
		if p.Type == event.PartText && p.Artifact == nil {
			text = append(text, p.Text)
		}
	}
	return event.Clean(strings.Join(text, "\n"))
}

// result is what the wait came to, once the follower has finished.
func (w *awaited) result(f *follower) (string, error) {
	switch {
	case w.end == api.NoticeTurnCompleted && w.answer != "":
		return w.answer, nil
	case w.end == api.NoticeTurnCompleted:
		return "", &failure{code: exitUnavailable, msg: fmt.Sprintf("session %s finished its turn without saying anything", f.id),
			hints: []string{fmt.Sprintf("omni attach %s shows what it did", f.id)}}
	case w.end == api.NoticeTurnInterrupted:
		return "", &failure{code: exitUnavailable, msg: fmt.Sprintf("session %s was stopped before it answered", f.id)}
	case api.CannotRun(w.end):
		return "", &failure{code: exitUnavailable, msg: fmt.Sprintf("session %s can't run", f.id), hints: []string{
			cell(w.why),
			fmt.Sprintf("once that's fixed it will read your question, and omni attach %s shows the answer", f.id),
		}}
	case w.end != "":
		return "", &failure{code: exitUnavailable, msg: fmt.Sprintf("session %s failed before it answered", f.id), hints: []string{cell(w.why)}}
	case f.ended:
		return "", &failure{code: exitUnavailable, msg: fmt.Sprintf("session %s ended before it answered", f.id)}
	}
	return "", errors.New("stopped following the session before it answered")
}
