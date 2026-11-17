package skillrec

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
)

// Review 1: a page's text with a number in it (a target's name, a landmark's, a
// heading, an output's context, a column header) never goes into the trace inline:
// its digits show as {n}, and the whole text is a capture.
func TestNumbersInPageTextsAreCaptures(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	pane.push(step(1, KindNavigate, "/accounts", map[string]any{"heading_after": "Balance $98,765.43"}))
	pane.push(step(2, KindClick, "/accounts/x", map[string]any{"target": map[string]any{
		"role": "link", "name": "Pay 1,250.00 to Electric", "matches": 1,
		"ancestors": []map[string]any{{"role": "region", "name": "Due 2026-12-01", "matches": 1, "matches_within": 1}},
		"row":       map[string]any{"position": 1, "count": 2, "headers": []string{"Payee", "Q3 2026"}, "cells": []string{"Electric", "1,250.00"}},
	}}))
	drain(t, rec)
	pane.output = map[string]any{"seq": 3, "of": 2, "t": 1300, "target": map[string]any{"role": "definition", "name": "", "matches": 1},
		"context": map[string]any{"label": "Total 4,402.10", "region": "Summary 7731", "period_text": "Prices as of 2026-11-14", "currency_text": "All values in USD"}, "value": "$1"}
	if _, err := rec.Output(context.Background(), "total"); err != nil {
		t.Fatal(err)
	}
	tr, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range traceFiles(t, rec.r.dir) {
		for _, v := range []string{"98,765.43", "1,250.00", "2026-12-01", "4,402.10", "7731", "2026-11-14"} {
			if strings.Contains(data, v) {
				t.Fatalf("%s holds %q inline", path, v)
			}
		}
	}
	click := tr.Events[1]
	if click.Target.Name != "Pay {n} to Electric" || click.Target.NameRef == "" || click.Target.Ancestors[0].Name != "Due {n}-{n}-{n}" || click.Target.Ancestors[0].NameRef == "" ||
		!slices.Equal(click.Target.Row.Headers, []string{"Payee", "Q{n}"}) || tr.Events[0].HeadingAfter != "Balance ${n}" || tr.Events[0].HeadingRef == "" {
		t.Fatalf("%s", dump(t, tr))
	}
	out := eventsOf(tr, KindMarkOutput)[0].Context
	if out.PeriodText != "Prices as of {n}-{n}-{n}" || out.Refs["period_text"] == "" || out.CurrencyText != "All values in USD" || out.Refs["currency_text"] != "" {
		t.Fatalf("%+v", out)
	}
	var whole string
	if err := s.Capture("prj_a", tr.ID, click.Target.NameRef, &whole); err != nil || whole != "Pay 1,250.00 to Electric" {
		t.Fatalf("%q %v", whole, err)
	}
}

// Review 1, with binding: masked, two accounts' labels look alike; the binding reads
// the whole labels, so different accounts aren't refused as one.
func TestBindingComparesWholeLabels(t *testing.T) {
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, false) // Brokerage ••4821 and Retirement ••5512
	if _, err := s.BindIdentity("prj_a", rec.ID(), keychaintest.New(), "prj_a"); err != nil {
		t.Fatalf("different labels refused: %v", err)
	}
	s2 := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec2 := begin(t, s2, pane)
	pane.push(step(1, KindClick, "/accounts/BRK-4821-7731", map[string]any{"target": link("Brokerage ••4821")}))
	pane.push(step(2, KindNavigate, "/accounts", map[string]any{"how": "back"}))
	pane.push(step(3, KindClick, "/accounts/BRK-5512-0042", map[string]any{"target": link("Brokerage ••5512")}))
	drain(t, rec2)
	if _, err := rec2.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.BindIdentity("prj_a", rec2.ID(), keychaintest.New(), "prj_a"); err != nil {
		t.Fatalf("labels that differ only in digits refused: %v", err)
	}
}

// Review 3: the daemon scans a typed value itself, whatever the browser said: a code,
// a PIN, a card number or a credential keeps no value and no HMAC.
func TestTypedValuesTheDaemonFindsSensitiveKeepNothing(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	field := map[string]any{"role": "textbox", "name": "Code", "matches": 1}
	vals := []string{"493817", "4821", "4111 1111 1111 1111", "pat@example.com", "sk-abcdef0123456789abcdef0123456789", "2026-11-13"}
	for i, v := range vals {
		pane.push(step(i+1, KindType, "/x", map[string]any{"class": "type", "target": field, "value": v, "value_hmac": strings.Repeat("a", 64)}))
	}
	drain(t, rec)
	tr, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range tr.Events {
		want := i < len(vals)-1
		if e.ValueWithheld != want || (e.ValueRef == "") != want || (e.ValueHMAC == "") != want {
			t.Errorf("%q: %+v", vals[i], e)
		}
	}
	for path, data := range files(t, rec.r.dir) {
		// The capture key is random hex, which can hold a short digit string by chance.
		if filepath.Base(path) == "key" && filepath.Base(filepath.Dir(path)) == "captures" {
			continue
		}
		for _, v := range vals[:len(vals)-1] {
			if strings.Contains(data, v) {
				t.Fatalf("%s holds %q", path, v)
			}
		}
	}
}

// Review 4: every frame the browser holds is fetched, so none piles up there, even one
// the trace doesn't want.
func TestUnwantedFramesAreFetchedAndDropped(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	pane.push(step(1, KindClick, "/x", map[string]any{"target": link("Card 4111")}))
	pane.frames[1] = frame(t, 20, 20, Rect{X: 2, Y: 2, W: 10, H: 10})
	pane.frames[7] = frame(t, 20, 20, Rect{X: 2, Y: 2, W: 10, H: 10}) // a step that never came
	drain(t, rec)
	if len(pane.frames) != 0 {
		t.Fatalf("frames left in the browser: %v", pane.frames)
	}
	if fs, _ := s.Frames("prj_a", rec.ID()); len(fs) != 0 {
		t.Fatalf("an unwanted frame was kept: %+v", fs)
	}
	rec.Stop(context.Background())
}

// Review 7: a step the daemon couldn't take is asked for again, not skipped; and a
// recording that still couldn't take everything stops interrupted, not recorded.
func TestAStepThatFailsIsTakenAgain(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	caps := filepath.Join(rec.r.dir, "captures")
	if err := os.Chmod(caps, 0o500); err != nil {
		t.Fatal(err)
	}
	pane.push(step(1, KindType, "/x", map[string]any{"class": "type", "target": map[string]any{"role": "textbox", "name": "Note", "matches": 1}, "value": "hello there"}))
	if _, err := rec.Drain(context.Background()); err == nil {
		t.Fatal("a capture that couldn't be written went unnoticed")
	}
	if err := os.Chmod(caps, 0o700); err != nil {
		t.Fatal(err)
	}
	drain(t, rec)
	tr, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Events) != 1 || tr.Events[0].ValueRef == "" || tr.State != StateRecorded {
		t.Fatalf("the step was lost: %s", dump(t, tr))
	}

	rec2 := begin(t, s, &fakePane{frames: map[int]map[string]any{}})
	rec2.mu.Lock()
	rec2.err = os.ErrPermission
	rec2.mu.Unlock()
	failing := &failingPane{fakePane: rec2.o.Pane.(*fakePane)}
	rec2.o.Pane = failing
	tr2, err := rec2.Stop(context.Background())
	if err == nil || tr2 == nil || tr2.State != StateInterrupted {
		t.Fatalf("a recording that couldn't drain ended %v: %v", tr2, err)
	}
}

// failingPane fails every drain.
type failingPane struct{ *fakePane }

func (f *failingPane) Do(ctx context.Context, args map[string]any) (json.RawMessage, error) {
	if args["do"] == "drain" {
		return nil, os.ErrPermission
	}
	return f.fakePane.Do(ctx, args)
}

// Review 11: a take-back leaves nothing of the steps in the journal itself: not their
// targets, not their HMACs.
func TestTakeBacksRewriteTheJournal(t *testing.T) {
	s := NewStore(t.TempDir())
	pane := &fakePane{frames: map[int]map[string]any{}}
	rec := begin(t, s, pane)
	pane.push(step(1, KindType, "/login", map[string]any{"class": "type", "target": map[string]any{"role": "textbox", "name": "Member name", "matches": 1}, "value": "pat", "value_hmac": strings.Repeat("b", 64)}))
	drain(t, rec)
	pane.mu.Lock()
	pane.drops = []map[string]any{{"n": 1, "seqs": []int{1}}}
	pane.mu.Unlock()
	drain(t, rec)
	pane.push(step(2, KindClick, "/home", map[string]any{"target": link("Home")}))
	drain(t, rec)
	tr, err := rec.Stop(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	j, _ := os.ReadFile(filepath.Join(rec.r.dir, "journal.jsonl"))
	if strings.Contains(string(j), "Member name") || strings.Contains(string(j), strings.Repeat("b", 64)) {
		t.Fatalf("the journal kept a taken-back step:\n%s", j)
	}
	if len(tr.Events) != 1 || tr.Events[0].Target.Name != "Home" {
		t.Fatalf("%s", dump(t, tr))
	}
}

// Review 9: a skill's identity key is found by a purge even after retention took its
// recordings, and a trace whose captures went holds no reference into them.
func TestPurgeFindsKeysRetentionOrphanedAndRefsGo(t *testing.T) {
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, false)
	kc := keychaintest.New()
	if _, err := s.BindIdentity("prj_a", rec.ID(), kc, "prj_a"); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	if err := s.Sweep(7, nil); err != nil {
		t.Fatal(err)
	}
	tr, err := s.Trace("prj_a", rec.ID())
	if err != nil {
		t.Fatal(err)
	}
	ref := regexp.MustCompile(`"[a-z_]*(_ref|refs|vars|hmac)"|"(lit|id|row|name|opt|out|excerpt|attr|frame|heading|context):[0-9]+"`)
	if raw, _ := os.ReadFile(filepath.Join(rec.r.dir, "trace.json")); ref.Match(raw) && !strings.Contains(string(raw), `"id_hmac"`) || !tr.CapturesGone {
		t.Fatalf("a reference into gone captures stays:\n%s", raw)
	}
	s.now = func() time.Time { return time.Now().Add(31 * 24 * time.Hour) }
	if err := s.Sweep(7, nil); err != nil {
		t.Fatal(err)
	}
	if metas, _ := s.List("prj_a"); len(metas) != 0 {
		t.Fatalf("%v", metas)
	}
	if err := s.PurgeProject("prj_a", kc); err != nil {
		t.Fatal(err)
	}
	if len(kc.Items()) != 0 {
		t.Fatalf("a key outlived its project's purge: %v", kc.Items())
	}
}

// Review 9: a purge that can't delete a key keeps the list, so it can be done again.
func TestAFailedPurgeCanBeRetried(t *testing.T) {
	s := NewStore(t.TempDir())
	rec := accountTrace(t, s, false)
	kc := keychaintest.New()
	if _, err := s.BindIdentity("prj_a", rec.ID(), kc, "prj_a"); err != nil {
		t.Fatal(err)
	}
	kc.Fail = os.ErrPermission
	if err := s.PurgeProject("prj_a", kc); err == nil {
		t.Fatal("a failed key delete passed")
	}
	kc.Fail = nil
	if err := s.PurgeProject("prj_a", kc); err != nil || len(kc.Items()) != 0 {
		t.Fatalf("retry: %v %v", err, kc.Items())
	}
}
