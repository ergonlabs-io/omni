package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// searchDocument is what omni session search --json prints: the daemon's answer.
type searchDocument struct {
	SchemaVersion int `json:"schema_version"`
	api.SearchSessionsResult
}

func runSearch(args []string) int {
	var words []string
	asJSON := false
	limit := 0
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--json":
			asJSON = true
		case arg == "--limit":
			n := 0
			if i+1 < len(args) {
				n, _ = strconv.Atoi(args[i+1])
			}
			if n <= 0 {
				return usageErr(sessionsHelp, "--limit takes a number of sessions")
			}
			limit = n
			i++
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, sessionsHelp)
			return exitOK
		case arg == "--":
			words = append(words, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(arg, "--"):
			return usageErr(sessionsHelp, "unknown session search argument %q", arg)
		default:
			words = append(words, arg)
		}
	}
	if len(words) == 0 {
		return usageErr(sessionsHelp, "search takes the words to look for")
	}

	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	var got api.SearchSessionsResult
	if err := d.call(ctx, "session.search", api.SearchSessionsParams{Query: strings.Join(words, " "), Limit: limit}, &got); err != nil {
		return report(err)
	}
	if got.Unread > 0 {
		fmt.Fprintf(os.Stderr, "note: %d session(s) couldn't be read and weren't searched; see the daemon's log\n", got.Unread)
	}
	if asJSON {
		return printJSON(searchDocument{SchemaVersion: 1, SearchSessionsResult: got})
	}
	if got.Partial {
		fmt.Fprintln(os.Stderr, "note: the search ran out of time before it had read every session; matches may be missing")
	}
	if len(got.Hits) == 0 {
		fmt.Fprintln(os.Stderr, "nothing found")
		return exitOK
	}
	for i, h := range got.Hits {
		if i > 0 {
			fmt.Fprintln(os.Stdout)
		}
		name := h.Session.Name
		if name == "" {
			name = h.Session.Title.Text
		}
		fmt.Fprintf(os.Stdout, "%s  %s  %s\n", cell(name), time.UnixMilli(h.AtMs).Format("2006-01-02 15:04"), cell(string(h.Session.ID)))
		for _, l := range []struct{ mark, text string }{{"  ", h.Before}, {"> ", h.Line}, {"  ", h.After}} {
			if l.text != "" {
				fmt.Fprintf(os.Stdout, "  %s%s\n", l.mark, event.Clean(l.text))
			}
		}
	}
	if got.More {
		hint("there may be older matches; narrow the words, or raise --limit")
	}
	return exitOK
}
