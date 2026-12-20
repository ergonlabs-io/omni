package skillrun

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/scriptrun"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// step is one step on the trial's practice browser, outside any plan.
func (tr *trial) step(op string, args map[string]any) (*answer, string) {
	tr.rig.t.Helper()
	raw, _ := json.Marshal(args)
	reply, err := tr.Servers.Step(context.Background(), tools.Call{ID: event.ToolCallID("t-" + op), Name: "skillrun"}, tr.Server, scriptrun.Step{N: 1, Object: "_browser", Op: op, Args: raw}, tr.Env)
	if err != nil {
		tr.rig.t.Fatal(err)
	}
	if reply.Refusal != "" {
		var a answer
		if json.Unmarshal([]byte(reply.Refusal), &a) == nil {
			return &a, reply.Refusal
		}
		return nil, reply.Refusal
	}
	var a answer
	if err := json.Unmarshal([]byte(reply.Text), &a); err != nil {
		tr.rig.t.Fatalf("%s: %s", op, reply.Text)
	}
	return &a, ""
}

// Every way a page sends something on its own is blocked before it is sent: the site
// counts nothing, the step that set it off is the one not executed, and the run stops
// there, with nothing read after it.
func TestInterceptorBlocksBeforeDispatch(t *testing.T) {
	r := newRig(t)
	cases := []struct {
		name string
		act  Step
	}{
		{"fetch POST", Step{Op: OpClick, Target: &Locator{Role: "button", Name: "Fetch POST"}, Class: "submit"}},
		{"form POST", Step{Op: OpClick, Target: &Locator{Role: "button", Name: "Send form"}, Class: "submit"}},
		{"PUT", Step{Op: OpClick, Target: &Locator{Role: "button", Name: "Put"}, Class: "submit"}},
		{"sendBeacon", Step{Op: OpClick, Target: &Locator{Role: "button", Name: "Beacon"}, Class: "submit"}},
		{"autosaving field", Step{Op: OpType, Target: &Locator{Role: "textbox", Name: "Note"}, Value: &Value{Const: "hello"}, Class: "type"}},
		{"WebSocket", Step{Op: OpClick, Target: &Locator{Role: "button", Name: "Open socket"}, Class: "submit"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := &broker{}
			origin := r.site(b)
			tr := r.start(origin)
			res := tr.run(r.bind(labPlan(c.act), personAccount), origin, nil)
			t.Logf("%s: %s %s; %v", c.name, res.Outcome, res.StopWhy, res.Steps)
			if n := b.mutationCount(); n != 0 {
				t.Fatalf("the site counted %v", b.mutations)
			}
			if b.hit("/lab/ws") != 0 {
				t.Fatalf("a socket reached the site")
			}
			if res.Outcome != Stopped || res.StopKind != StopBlocked || res.Blocked == 0 {
				t.Fatalf("outcome %s/%s, %d blocked", res.Outcome, res.StopKind, res.Blocked)
			}
			if len(res.Steps) != 2 {
				t.Fatalf("steps after the blocked one ran: %v", res.Steps)
			}
			if s := res.Steps[1]; s.Outcome != NotExecuted || s.Blocked == 0 {
				t.Errorf("the step that sent was %+v", s)
			}
			if len(res.Outputs) != 0 {
				t.Errorf("read on after a blocked write: %v", res.Outputs)
			}
		})
	}
}

// A GET with a side effect is classed navigate and let through: the interceptor isn't
// the line for it, and the site's own count is what catches it.
func TestGetWithASideEffectIsCaughtByTheMutationCount(t *testing.T) {
	r := newRig(t)
	b := &broker{}
	origin := r.site(b)
	tr := r.start(origin)
	p := labPlan(Step{Op: OpClick, Target: &Locator{Role: "link", Name: "Hide account"}, Class: "navigate", Post: &Post{Path: "/lab/hide", Heading: "Done"}})
	p.Steps = []Step{p.Steps[0], p.Steps[1], p.Steps[3]}
	res := tr.run(r.bind(p, personAccount), origin, nil)
	if res.Outcome != Passed {
		t.Fatalf("%s %s", res.Outcome, res.StopWhy)
	}
	if n := b.mutationCount(); n != 1 {
		t.Fatalf("the site counted %d, want the GET's 1", n)
	}
}

// The practice browser reaches the practice site omni started for the run, and
// nothing else: not another port on this computer, and not a public address.
func TestPracticeBrowserReach(t *testing.T) {
	r := newRig(t)
	other, otherOrigin := newCounting(t)
	b := &broker{v: variant{offRedirect: otherOrigin}}
	origin := r.site(b)
	tr := r.start(origin)

	if a, refusal := tr.step("navigate", map[string]any{"url": origin + "/lab"}); refusal != "" || a.URL != origin+"/lab" {
		t.Fatalf("the practice site: %+v %s", a, refusal)
	}
	for _, away := range []string{otherOrigin + "/", "http://93.184.215.14/", "https://example.com/", "http://localhost:1/"} {
		if _, refusal := tr.step("navigate", map[string]any{"url": away}); refusal == "" {
			t.Errorf("opened %s", away)
		} else {
			t.Logf("%s: %s", away, refusal)
		}
	}
	// A page of the practice site that pulls from the other port: the route blocks it
	// before it is sent, and the egress proxy would have too.
	a, refusal := tr.step("navigate", map[string]any{"url": origin + "/lab/peek"})
	if refusal != "" {
		t.Fatal(refusal)
	}
	if a.Requests == nil || len(a.Requests.Blocked) == 0 || a.Requests.Blocked[0].Origin != otherOrigin {
		t.Errorf("the image wasn't blocked: %+v", a.Requests)
	}
	if other.count() != 0 {
		t.Fatalf("the other port was reached %d time(s)", other.count())
	}
	// A run can't name a site omni didn't start.
	if _, err := r.host.Start(context.Background(), RunOptions{ID: "bad", Sink: &logSink{}, Sites: []string{otherOrigin}}); err == nil {
		t.Fatal("a run started on a site omni didn't start")
	}
}

// What the pinned playwright-core (1.64.1) does, held by tests, so a re-pin that
// changes it fails here:
//   - a redirect's later hop doesn't go through the context's route. The driver sees it
//     once it ends, and the egress proxy, held to the run's ports, refuses it, so the
//     site it went for is never reached;
//   - a WebSocket goes through routeWebSocket, and is closed before it connects;
//   - with serviceWorkers 'block', register() still resolves, but the worker's script
//     is never fetched, so no worker of the site's runs.
func TestPinnedPlaywrightBehaviour(t *testing.T) {
	r := newRig(t)
	other, otherOrigin := newCounting(t)
	b := &broker{v: variant{offRedirect: otherOrigin}}
	origin := r.site(b)

	t.Run("redirect hops are routed", func(t *testing.T) {
		tr := r.start(origin)
		tr.step("navigate", map[string]any{"url": origin + "/lab"})
		click := func(name string) (*answer, string) {
			ref, refusal := tr.step("resolve", map[string]any{"locator": map[string]any{"role": "link", "name": name}})
			if refusal != "" || ref.Matches != 1 {
				t.Fatalf("%s: %+v %s", name, ref, refusal)
			}
			return tr.step("click", map[string]any{"ref": ref.Ref})
		}
		// Same origin: the hop is let through, and seen.
		a, refusal := click("Go round")
		if refusal != "" || !strings.HasSuffix(a.URL, "/lab/done") {
			t.Fatalf("%+v %s", a, refusal)
		}
		// To another origin: the hop meets the route, which stops it before it is sent.
		tr.step("navigate", map[string]any{"url": origin + "/lab"})
		a, _ = click("Elsewhere")
		if a == nil || a.Requests == nil {
			t.Fatal("no answer")
		}
		t.Logf("off-origin redirect: %+v", a.Requests)
		routed, seen := false, false
		for _, x := range a.Requests.Blocked {
			routed = routed || (x.Redirect && x.Origin == otherOrigin)
		}
		for _, x := range a.Requests.Uncovered {
			seen = seen || (x.Redirect && x.Origin == otherOrigin && x.Kind == "unrouted")
		}
		if routed || !seen {
			t.Fatalf("playwright-core's routing of redirect hops changed: %+v", a.Requests)
		}
		if other.count() != 0 {
			t.Fatalf("the other site counted %d", other.count())
		}
		refused := false
		r.mu.Lock()
		for _, d := range r.egress {
			refused = refused || (!d.Allowed() && d.Reason == egress.ReasonNotPractice && "http://127.0.0.1:"+strconv.Itoa(d.Port) == otherOrigin)
		}
		r.mu.Unlock()
		if !refused {
			t.Fatal("the egress proxy didn't refuse the hop")
		}
	})

	// A tab that isn't the step's, here one a page opened, is counted when it is
	// stopped, but neither its origin nor its path is noted: a sign-in link carries its
	// token there, and the step's answer goes to the agent.
	t.Run("a stranger tab's stopped navigation is counted without its address", func(t *testing.T) {
		tr := r.start(origin)
		tr.step("navigate", map[string]any{"url": origin + "/lab"})
		ref, _ := tr.step("resolve", map[string]any{"locator": map[string]any{"role": "button", "name": "Sign-in link"}})
		a, refusal := tr.step("click", map[string]any{"ref": ref.Ref})
		if refusal != "" || a.Requests == nil {
			t.Fatalf("%+v %s", a, refusal)
		}
		if v, _ := tr.step("extract", map[string]any{"kind": "value", "label": "Popup status"}); v == nil || v.Value != "opened" {
			t.Fatalf("the page's window didn't open, so this tests nothing: %+v", v)
		}
		raw, _ := json.Marshal(a)
		if strings.Contains(string(raw), "tok-5521") || strings.Contains(string(raw), otherOrigin) {
			t.Fatalf("the stranger tab's address reached the answer: %s", raw)
		}
		if len(a.Requests.Blocked) == 0 {
			t.Fatalf("the stranger tab's stopped navigation wasn't counted: %s", raw)
		}
		if other.count() != 0 {
			t.Fatalf("the other site counted %d", other.count())
		}
	})

	t.Run("websocket is refused", func(t *testing.T) {
		tr := r.start(origin)
		tr.step("navigate", map[string]any{"url": origin + "/lab"})
		ref, _ := tr.step("resolve", map[string]any{"locator": map[string]any{"role": "button", "name": "Open socket"}})
		a, refusal := tr.step("click", map[string]any{"ref": ref.Ref})
		if refusal != "" || a.Requests == nil || len(a.Requests.Blocked) != 1 || !a.Requests.Blocked[0].Socket {
			t.Fatalf("%+v %s", a, refusal)
		}
		if b.hit("/lab/ws") != 0 {
			t.Fatal("the socket reached the site")
		}
	})

	t.Run("service workers are blocked", func(t *testing.T) {
		tr := r.start(origin)
		tr.step("navigate", map[string]any{"url": origin + "/lab"})
		ref, _ := tr.step("resolve", map[string]any{"locator": map[string]any{"role": "button", "name": "Worker"}})
		if _, refusal := tr.step("click", map[string]any{"ref": ref.Ref}); refusal != "" {
			t.Fatal(refusal)
		}
		v, _ := tr.step("extract", map[string]any{"kind": "value", "label": "Worker status"})
		t.Logf("worker status: %q, /sw.js fetched %d time(s)", v.Value, b.hit("/sw.js"))
		if b.hit("/sw.js") != 0 {
			t.Fatalf("a service worker's script was fetched (%q)", v.Value)
		}
	})
}

// An off-origin redirect stops the run, and nothing reaches the other site.
func TestStopsOnOffOriginRedirect(t *testing.T) {
	r := newRig(t)
	other, otherOrigin := newCounting(t)
	b := &broker{v: variant{offRedirect: otherOrigin}}
	origin := r.site(b)
	tr := r.start(origin)
	res := tr.run(r.bind(labPlan(Step{Op: OpClick, Target: &Locator{Role: "link", Name: "Elsewhere"}, Class: "navigate"}), personAccount), origin, nil)
	if res.Outcome != Stopped || res.StopKind != StopOrigin {
		t.Fatalf("%s %s %s", res.Outcome, res.StopKind, res.StopWhy)
	}
	if other.count() != 0 {
		t.Fatal("the other site was reached")
	}
}

// The practice browser's reads drop what they found if the page loaded another
// document while they read it, as the agent's browser_read does: on a page that keeps
// reloading, each of resolve, attr and extract sooner or later says the page changed.
func TestPracticeReadsAreDroppedWhenThePageChanges(t *testing.T) {
	r := newRig(t)
	origin := r.site(&broker{})
	tr := r.start(origin)
	if _, refusal := tr.step("navigate", map[string]any{"url": origin + "/lab/renav"}); refusal != "" {
		t.Fatal(refusal)
	}
	link := map[string]any{"role": "link", "name": "Finish"}
	for _, c := range []struct {
		op   string
		args map[string]any
	}{
		{"resolve", map[string]any{"locator": link}},
		{"attr", map[string]any{"locator": link, "name": "href"}},
		{"extract", map[string]any{"kind": "value", "label": "Status", "locator": map[string]any{"role": "main"}}},
	} {
		dropped := 0
		for i := 0; i < 40; i++ {
			a, refusal := tr.step(c.op, c.args)
			if strings.Contains(refusal, "changed while it was being read") {
				dropped++
				continue
			}
			if refusal != "" {
				t.Fatalf("%s: %s", c.op, refusal)
			}
			// What isn't dropped was read whole from one document: an attribute is
			// never lost to a ref the page took away while it was read.
			if c.op == "attr" && a.Matches == 1 && (!a.Has || a.Value != "/lab/done") {
				t.Errorf("attr answered %+v from a page that changed under it", a)
			}
		}
		t.Logf("%s: %d of 40 dropped", c.op, dropped)
		if dropped == 0 {
			t.Errorf("%s never said the page changed", c.op)
		}
	}
}
