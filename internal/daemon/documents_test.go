package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

type logEntries []event.Entry

func (e logEntries) Read(_ context.Context, from uint64, _ int) ([]event.Entry, error) {
	var out []event.Entry
	for _, x := range e {
		if x.Seq >= from {
			out = append(out, x)
		}
	}
	return out, nil
}

// A session has fetched something from the time of its first mark for content
// from the network: a command with network, a host it reached, its browser or an
// MCP server. A file from outside the project, or a person's attachment, isn't
// that.
func TestFetchedByIsTheFirstNetworkMark(t *testing.T) {
	at := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	mark := func(seq uint64, when time.Time, t event.Taint) event.Entry {
		return event.Entry{Seq: seq, EmittedAtMs: when.UnixMilli(), Item: event.Item{Body: t}}
	}
	log := logEntries{
		mark(1, at.Add(-2*time.Hour), tools.TaintOutside("read", "")),
		mark(2, at.Add(-time.Hour), event.Taint{Source: "attachment", By: event.TaintFile}),
		mark(3, at, tools.TaintNetwork),
		mark(4, at.Add(time.Hour), event.Taint{Source: "mcp:x", By: event.TaintPeer}),
	}
	fetched := fetchedBy(log)
	ctx := context.Background()
	for when, want := range map[time.Time]bool{at.Add(-time.Minute): false, at: true, at.Add(time.Minute): true} {
		if got, err := fetched(ctx, when); err != nil || got != want {
			t.Errorf("at %s: %v, %v", when, got, err)
		}
	}
	if got, _ := fetchedBy(log[:2])(ctx, at); got {
		t.Error("a session with no network mark had fetched")
	}
	for _, src := range []event.Taint{{Source: "bash:egress:github.com"}, {Source: "mcp:fs"}, {Source: "mcp:fs", By: event.TaintPeer, Via: event.TaintViaMCP}} {
		if !fetching(src) {
			t.Errorf("%+v isn't a fetch", src)
		}
	}
}

// A page omni's browser showed is no fetch: the browser's downloads carry their own
// mark, and anything else of a page's in a file is the session's own writing. This
// is the log of a web job that read pages and then wrote the person's spreadsheet
// from them: reading the spreadsheet back marked the session as having read a
// peer's document, which ended its site grants. A command's fetch after the pages
// still counts, from its own time.
func TestAPageIsNoFetchOfADocument(t *testing.T) {
	at := time.Date(2026, 12, 18, 12, 31, 0, 0, time.UTC)
	mark := func(seq uint64, when time.Time, t event.Taint) event.Entry {
		return event.Entry{Seq: seq, EmittedAtMs: when.UnixMilli(), Item: event.Item{Body: t}}
	}
	pages := logEntries{
		// As the browser's first answer marks the session (internal/mcp heard).
		mark(30, at, event.Taint{Reason: "a page from omni's browser", Source: "mcp:omni.browser", By: event.TaintPage, Via: event.TaintViaMCP}),
		// A browser child, and a recorded skill's run.
		mark(31, at.Add(time.Minute), event.Taint{Source: "browser", By: event.TaintPage, Via: event.TaintViaBrowser}),
		mark(32, at.Add(2*time.Minute), event.Taint{Source: "skillrun", By: event.TaintPage, Via: event.TaintViaSkill}),
	}
	ctx := context.Background()
	saved := at.Add(6 * time.Minute) // the spreadsheet, written after every page
	if got, err := fetchedBy(pages)(ctx, saved); err != nil || got {
		t.Fatalf("a file written after pages alone was fetched: %v, %v", got, err)
	}
	curl := at.Add(10 * time.Minute)
	withCommand := append(append(logEntries{}, pages...), mark(40, curl, tools.TaintNetwork))
	fetched := fetchedBy(withCommand)
	for when, want := range map[time.Time]bool{saved: false, curl: true, curl.Add(time.Minute): true} {
		if got, err := fetched(ctx, when); err != nil || got != want {
			t.Errorf("at %s: %v, %v", when, got, err)
		}
	}
}
