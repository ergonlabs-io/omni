package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const chatHelp = `omni chat — talk to a session, one line at a time

USAGE
    omni chat <session> [--from <seq> | --tail] [--attach <file>]... [--json]
    omni chat --new [--model <model>] [--attach <file>]... [--json]

<session> is an ID, an unambiguous start of one, a name or an address. chat
shows what attach shows, and sends each line of stdin to the session. Your own
message comes back in the session like everything else.

--new starts a native session in the current directory, which runs in the
daemon. Its model comes from --model, then the project, then native.model in
omni.conf. Without one, or a key for it, the session says what's missing.

--attach gives the session its own read-only copy of a file, which goes with the
first line you send, or by itself if stdin ends first. The session gets the copy
and not the folder it came from, and counts as having taken in outside content.
Text and code files work on a native session. The daemon refuses anything else,
and says why.

Leave with ctrl-C, and the session carries on. At the end of stdin, or ctrl-D,
chat leaves once a native session has replied, or says it can't, and exits 69
if so. A wrapped session is left at once.

FLAGS
    --new            start a native session
    --model <model>  the model to start it with
    --attach <file>  attach a file; repeat for more
    --from <seq>     start at this entry
    --tail           skip the history, and show only what comes next
    --json           one log entry per line, as the daemon sent it
`

func runChat(inv *Invocation) int {
	a, code := parseFollow("chat", chatHelp, inv.SubcommandArgs)
	if a == nil {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	return converse(ctx, "chat", a)
}

// converse shows a session and sends it each line of stdin.
func converse(ctx context.Context, verb string, a *followArgs) int {
	d, f, err := startFollowing(ctx, verb, a)
	if err != nil {
		return leave(err)
	}
	defer d.close()

	following := make(chan error, 1)
	go func() { following <- f.run(ctx) }()
	select {
	case err := <-following:
		return endChat(f, err, exitOK)
	case <-f.ready:
	}
	exit := exitOK
	last := f.head
	sent := false
	files := a.files
	submit := func(content []event.Part) {
		var r api.SubmitResult
		err := d.call(ctx, "session.submit", api.SubmitParams{
			SessionID:   f.id,
			ClientMsgID: rand.Text(),
			Input:       api.Input{Content: content},
		}, &r)
		switch {
		case err == nil:
			last = max(last, r.Seq)
			sent = true
			files = nil
		case ctx.Err() == nil:
			exit = report(err)
		}
	}
	lines := readLines(os.Stdin)
	for {
		select {
		case err := <-following:
			return endChat(f, err, exit)
		case line, ok := <-lines:
			if !ok {
				if len(files) > 0 {
					submit(files)
				}
				lines = nil
				f.leaveAfter(last, sent)
				continue
			}
			submit(slices.Concat([]event.Part{{Type: event.PartText, Text: line}}, files))
		}
	}
}

func endChat(f *follower, err error, exit int) int {
	if err != nil {
		if code := leave(busyHint(err)); code != exitOK {
			return code
		}
		return exit
	}
	if f.ended {
		return report(&failure{code: exitUnavailable, msg: fmt.Sprintf("session %s has ended", f.id), hints: []string{
			"an ended session can't take input",
			fmt.Sprintf("its history is still there: omni attach %s", f.id),
		}})
	}
	if f.refused.Load() {
		return report(&failure{code: exitUnavailable, msg: fmt.Sprintf("session %s can't run", f.id), hints: []string{
			"its last notice says why, and what you sent is still waiting",
			fmt.Sprintf("once that's fixed: omni %s %s", f.verb, f.id),
		}})
	}
	return exit
}

// readLines delivers stdin line by line, skipping blank ones, and closes at the
// end of it. A line has no length limit, because a paste has none.
func readLines(r io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		br := bufio.NewReader(r)
		for {
			line, err := br.ReadString('\n')
			if line = strings.TrimRight(line, "\r\n"); strings.TrimSpace(line) != "" {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return lines
}
