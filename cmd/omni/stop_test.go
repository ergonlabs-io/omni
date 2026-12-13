package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

func TestTheActivityLogIsPlainWords(t *testing.T) {
	t.Parallel()
	step := func(seq uint64, session event.SessionID, at int64, text string) event.Entry {
		return event.Entry{Seq: seq, SessionID: session, EmittedAtMs: at, Item: event.Item{ID: "i", Body: event.Activity{
			ToolCallID: "c", Tool: "browser_click", Outcome: event.StepRejected, Text: text,
			Action: event.Action{Origin: "https://shop.example", Tier: event.TierBrowse, Class: event.ClassPay, Flow: event.FlowNone},
		}}}
	}
	entries := []event.Entry{
		step(1, "ses_root", 0, "Went to https://shop.example."),
		step(2, "ses_child", 1000, "Didn't pay on https://shop.example: nobody said yes.\n\x1b[31mFAKE ROW"),
		{Seq: 3, SessionID: "ses_root", EmittedAtMs: 2000, Item: event.Item{ID: "n", Body: event.Notice{Code: api.NoticeInterrupt, Text: api.StopText}}},
	}
	for _, e := range entries {
		if !shownActivity(e) {
			t.Fatalf("not shown: %+v", e)
		}
	}
	if shownActivity(event.Entry{Item: event.Item{Body: event.Notice{Code: api.NoticeInterrupt, Text: "interrupt requested"}}}) {
		t.Fatal("an interrupt that isn't a person's stop is shown as one")
	}
	var out bytes.Buffer
	printActivity(&out, "ses_root", entries, false, time.UTC)
	want := "1970-01-01 00:00:00  Went to https://shop.example.\n" +
		"1970-01-01 00:00:01 (in ses_child)  Didn't pay on https://shop.example: nobody said yes. [31mFAKE ROW\n" +
		"1970-01-01 00:00:02  You stopped it.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestAStopSaysWhatItReached(t *testing.T) {
	t.Parallel()
	got := stopReport(api.StopResult{Interrupted: []event.SessionID{"ses_a", "ses_b", "ses_c"}, Browser: api.StopBrowserStopped})
	if !strings.Contains(got, "stopped ses_a, and 2 sessions it started") || !strings.Contains(got, "browser stopped loading") {
		t.Fatal(got)
	}
	if got := stopReport(api.StopResult{Interrupted: []event.SessionID{}, Browser: api.StopBrowserNone}); !strings.Contains(got, "already ended") {
		t.Fatal(got)
	}
}
