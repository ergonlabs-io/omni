package skillrec

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Review 5 and the isolated world: a page finds nothing of the recorder on its
// window, and neither its forged messages nor its own synthetic clicks become steps.
func TestAPageCantReachOrForgeTheRecorder(t *testing.T) {
	r := newRig(t)
	l := &lab{}
	origin := r.site(l)
	p := r.record(StartRequest{Skill: "forge", URL: origin + "/forge"})
	deadline := time.Now().Add(5 * time.Second)
	for {
		l.mu.Lock()
		n := len(l.found)
		l.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(50 * time.Millisecond)
	}
	p.settle()
	p.click("button", "Real")
	tr := p.stop()
	l.mu.Lock()
	found := strings.Join(l.found, ";")
	l.mu.Unlock()
	if found != "none" {
		t.Fatalf("the page found the recorder on its window: %q", found)
	}
	var clicks int
	for _, e := range tr.Events {
		if e.Kind == KindClick {
			clicks++
		}
	}
	if clicks != 1 {
		t.Fatalf("forged or synthetic steps were recorded: %s", dump(t, tr))
	}
}

// Review 2: a keyframe is taken only when everything its box would show was read and
// held no digits and nothing was drawn over it: not when the name is clean but the
// box's own text has an account number, nor when a tooltip covers it.
func TestKeyframesAreRefusedWhenTheBoxShowsMoreThanItsName(t *testing.T) {
	r := newRig(t)
	origin := r.site(&lab{})
	p := r.record(StartRequest{Skill: "boxes", URL: origin + "/boxes"})
	for _, region := range []string{"One", "Two", "Three"} {
		x, y := p.whereIn("button", "Open", region)
		p.clickAt(x, y)
		p.settle()
	}
	tr := p.stop()
	var clicks []Event
	for _, e := range tr.Events {
		if e.Kind == KindClick {
			clicks = append(clicks, e)
		}
	}
	if len(clicks) != 3 {
		t.Fatalf("%s", dump(t, tr))
	}
	if clicks[0].FrameRef != "" || clicks[1].FrameRef != "" {
		t.Fatalf("framed a box with digits in it, or one with a tooltip over it: %s", dump(t, tr))
	}
	if clicks[2].FrameRef == "" || !clicks[2].UnderDescribed {
		t.Fatalf("the plain under-described box gets its frame: %s", dump(t, tr))
	}
}

// whereIn is the middle of the one element a locator names inside a named region.
func (p *person) whereIn(role, name, region string) (int, int) {
	p.t.Helper()
	var at struct {
		Matches int `json:"matches"`
		X, Y    *int
	}
	l := map[string]any{"role": role, "name": name, "within": map[string]any{"role": "region", "name": region}}
	_ = json.Unmarshal(p.do(map[string]any{"op": "record", "do": "locate", "locator": l}), &at)
	if at.Matches != 1 || at.X == nil {
		p.t.Fatalf("%s %q in %s: %d matches", role, name, region, at.Matches)
	}
	return *at.X, *at.Y
}

// The fix round's iframe keyframes: a step whose target is in a frame of the same
// origin is placed in the top viewport, found in the tree and framed.
func TestKeyframesForATargetInAFrame(t *testing.T) {
	r := newRig(t)
	origin := r.site(&lab{})
	p := r.record(StartRequest{Skill: "framed", URL: origin + "/framed"})
	x, y := p.where("button", "A")
	p.clickAt(x-40, y)
	p.settle()
	tr := p.stop()
	var framed int
	for _, e := range tr.Events {
		if e.Kind == KindClick && e.Target != nil && e.Target.Role == "button" && e.FrameRef != "" {
			framed++
		}
	}
	if framed != 1 {
		t.Fatalf("no keyframe of the framed button: %s", dump(t, tr))
	}
}

// Review 6: a step that sent a change and then hundreds of GETs is still a write step:
// its count doesn't roll out of the interceptor's list.
func TestAWriteStepSurvivesABurstOfRequests(t *testing.T) {
	r := newRig(t)
	l := &lab{}
	origin := r.site(l)
	p := r.record(StartRequest{Skill: "burst", URL: origin + "/burst"})
	p.click("button", "Save")
	deadline := time.Now().Add(10 * time.Second)
	for {
		l.mu.Lock()
		n := l.gets
		l.mu.Unlock()
		if n >= 600 || time.Now().After(deadline) {
			break
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(50 * time.Millisecond)
	}
	p.settle()
	tr := p.stop()
	for _, e := range tr.Events {
		if e.Kind == KindClick && e.Target != nil && e.Target.Name == "Save" {
			if !e.Write || e.Requests.NonGet != 1 {
				t.Fatalf("the save is no write step: %+v", e.Requests)
			}
			return
		}
	}
	t.Fatalf("%s", dump(t, tr))
}

// Review 8 and 9: a recording whose client went, or whose project is going, stops
// interrupted, with its browser closed, and is no longer in progress.
func TestAbortedRecordingsStopInterrupted(t *testing.T) {
	r := newRig(t)
	origin := r.site(&broker{})
	p := r.record(StartRequest{Skill: "read-portfolio", URL: origin + "/accounts"})
	p.click("link", accountLabel)
	r.svc.AbortProject(t.Context(), "prj_test")
	if _, err := r.svc.Recording("prj_test", p.rec.ID()); err == nil {
		t.Fatal("still in progress")
	}
	tr, err := r.svc.Store.Trace("prj_test", p.rec.ID())
	if err != nil || tr.State != StateInterrupted || len(tr.Events) != 2 {
		t.Fatalf("%v %s", err, dump(t, tr))
	}
	if _, err := p.l.view.Do(t.Context(), map[string]any{"op": "record", "do": "status"}); err == nil {
		t.Fatal("the browser outlived its recording")
	}
}
