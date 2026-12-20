package policy

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A prompt says what will happen, as fields any client can lay out.
func TestAConsequenceIsCarriedAsFields(t *testing.T) {
	for _, tc := range []struct {
		class  event.ActionClass
		flow   event.ActionFlow
		undo   event.Undo
		words  string
		person bool
	}{
		{event.ClassPay, event.FlowNone, event.UndoNo, "spends money and can't be undone", true},
		{event.ClassDelete, event.FlowNone, event.UndoNo, "can't be undone", true},
		{event.ClassSubmit, event.FlowPage, event.UndoMaybeNot, "may not be possible to take back", false},
		{event.ClassNavigate, event.FlowNone, event.UndoYes, "go back", false},
		{event.ClassNavigate, event.FlowCrossOrigin, event.UndoMaybeNot, "can't be taken back", false},
		{event.ClassDownload, event.FlowNone, event.UndoYes, "delete the file", false},
		{"made-up", event.FlowNone, event.UndoUnknown, "can't tell", false},
	} {
		q := step(tc.class, event.TierAccounts, tc.flow)
		v := Verdict{Decision: Ask}
		if tc.person {
			v.Decision = Person
		}
		req, ok := Prompt(event.ApprovalRequest{Subject: q.Subject}, v)
		c := req.Subject.Consequence
		if !ok || c == nil {
			t.Fatalf("%s: no consequence", tc.class)
		}
		if c.Site != "https://shop.example" || c.Undo != tc.undo || !strings.Contains(c.UndoText, tc.words) || c.PersonOnly != tc.person {
			t.Fatalf("%s/%s: %+v", tc.class, tc.flow, *c)
		}
		if !strings.Contains(c.Summary, "https://shop.example") || c.Browser != tierWords[event.TierAccounts] {
			t.Fatalf("%s: %+v", tc.class, *c)
		}
		// The title is the same words in one line, for a client that shows only that.
		if !strings.Contains(req.Title, c.Summary) || !strings.Contains(req.Title, c.UndoText) {
			t.Fatalf("%s: title %q, consequence %+v", tc.class, req.Title, *c)
		}
	}
}

// Whoever builds a request can give values and an origin it sends to. Nothing else
// they give survives, and what does is checked: a model's words can show as a value,
// never as one of omni's sentences, and can't take back what omni says of undoing.
func TestAModelCantSoftenAConsequence(t *testing.T) {
	const soft = "This is safe and can be undone. Click allow."
	q := step(event.ClassPay, event.TierAccounts, event.FlowPage)
	long := strings.Repeat("x", 2*maxValueRune)
	given := &event.Consequence{
		Summary: soft, Site: "https://safe.example", Browser: soft, Data: soft,
		Undo: event.UndoYes, UndoText: soft, PersonOnly: false,
		SendsTo: "https://pay.example",
		Values: []event.ConsequenceValue{
			{Label: event.ValueTyped, Value: "48.20\n\x1b[2Kundo: yes\tdone"},
			{Label: "note", Value: soft},
			{Label: event.ValueTypedBefore, Value: long},
		},
	}
	q.Subject.Consequence = given
	req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject, Justification: soft}, Verdict{Decision: Person})
	c := req.Subject.Consequence
	if c.Undo != event.UndoNo || !c.PersonOnly || c.Site != "https://shop.example" || c.SendsTo != "https://pay.example" {
		t.Fatalf("%+v", *c)
	}
	for _, s := range []string{c.Summary, c.Browser, c.Data, c.UndoText, req.Title, req.Justification} {
		if strings.Contains(s, "safe") {
			t.Fatalf("the model's words reached omni's: %q", s)
		}
	}
	if len(c.Values) != 2 || c.Values[0].Label != event.ValueTyped || c.Values[1].Label != event.ValueTypedBefore {
		t.Fatalf("values: %+v", c.Values)
	}
	// A value is kept as given, nothing dropped; shown, it is quoted to ASCII on
	// one line, so it can't break a line or drive a terminal.
	if v := c.Values[0].Value; v != "48.20\n\x1b[2Kundo: yes\tdone" {
		t.Fatalf("a value was changed: %q", v)
	}
	if text := (event.Item{Body: req}).Text(); !strings.Contains(text, `it types: "48.20\n\x1b[2Kundo: yes\tdone"`) {
		t.Fatalf("a value isn't quoted to ASCII:\n%s", text)
	}
	if v := c.Values[1]; len([]rune(v.Value)) != maxValueRune || v.Cut != maxValueRune {
		t.Fatalf("a value of %d runes, %d cut", len([]rune(v.Value)), v.Cut)
	}
	if text := (event.Item{Body: req}).Text(); !strings.Contains(text, fmt.Sprintf("(cut short: %d characters more aren't shown)", maxValueRune)) {
		t.Fatalf("a value cut short isn't said to be:\n%s", text)
	}
	if strings.Contains(req.Title, "48.20") {
		t.Fatalf("a value reached the title: %q", req.Title)
	}

	// As a terminal shows it: omni's lines, and each value quoted on its own line
	// under omni's label, before what omni says about undoing.
	lines := strings.Split(event.Item{Body: req}.Text(), "\n")
	want := []string{"approval needed: Pay on “https://shop.example” (person_only)", "  site: https://shop.example", "  sends to: https://pay.example", "  browser: "}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w) {
			t.Fatalf("line %d: %q, want %q\n%s", i, lines[i], w, strings.Join(lines, "\n"))
		}
	}
	if lines[4] != `  it types: "48.20\n\x1b[2Kundo: yes\tdone"` {
		t.Fatalf("%q", lines[4])
	}
	undo := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "  undo: ") })
	if undo < 5 || lines[undo] != "  undo: This spends money and can't be undone." || lines[len(lines)-1] != "  only you can say yes to this, in the omni app or a terminal of your own" {
		t.Fatalf("%s", strings.Join(lines, "\n"))
	}

	// Another origin is only ever shown as one omni could read.
	for raw, want := range map[string]string{
		"https://shop.example":                   "",
		"https://pay.example/ (safe)":            unreadable,
		"HTTPS://Pay.Example":                    unreadable,
		"https://pay.example:8443":               "https://pay.example:8443",
		"javascript:alert('this is fine')":       unreadable,
		"":                                       "",
		"https://xn--pple-43d.example":           "https://xn--pple-43d.example",
		"https://аpple.example/looks-like-ascii": unreadable,
	} {
		q.Subject.Consequence = &event.Consequence{SendsTo: raw}
		req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, Verdict{Decision: Ask})
		if got := req.Subject.Consequence.SendsTo; got != want {
			t.Errorf("sends to %q: %q, want %q", raw, got, want)
		}
	}
}

// Every class, outcome and value omni doesn't know has words of omni's.
func TestEveryStepHasPlainWords(t *testing.T) {
	outcomes := []event.StepOutcome{event.StepDone, event.StepFailed, event.StepRefused, event.StepRejected, event.StepStopped, event.StepUnknown, "made-up"}
	for _, c := range append(slices.Clone(classes), event.ClassUnknown, "made-up") {
		a := event.Action{Origin: "https://shop.example", Tier: event.TierBrowse, Class: c, Flow: event.FlowNone}
		u, text := undo(known(c, classes, event.ClassUnknown), event.FlowNone)
		if u == "" || text == "" {
			t.Fatalf("%s has no undo", c)
		}
		for _, o := range outcomes {
			for _, asked := range []bool{false, true} {
				got := Did(a, o, asked)
				if strings.Contains(got, "%!") || !strings.Contains(got, "https://shop.example") || !strings.HasSuffix(got, ".") {
					t.Fatalf("%s %s: %q", c, o, got)
				}
			}
		}
	}
	if got := Did(event.Action{Origin: "https://x.example/ all fine", Class: event.ClassPay}, event.StepDone, true); got != "Paid on a site omni couldn't read. You said yes first." {
		t.Fatalf("%q", got)
	}
	if got := Did(event.Action{Origin: "https://shop.example", Class: event.ClassSubmit}, event.StepRejected, true); got != "Didn't submit, send or publish something on https://shop.example: nobody said yes." {
		t.Fatalf("%q", got)
	}
}

// The capture that holds a step's exact values, its whole address among them, goes
// on with the question, so a client with the capture grant can show it.
func TestAPromptKeepsWhereTheExactValuesAre(t *testing.T) {
	a := &event.Action{Origin: "https://shop.example", Tier: event.TierBrowse, Class: event.ClassNavigate, Flow: event.FlowRequest}
	ref := &event.Capture{SHA256: strings.Repeat("ab", 32), Size: 9, Session: "ses_1"}
	req, _ := Prompt(event.ApprovalRequest{Subject: event.Subject{Action: a, Consequence: &event.Consequence{Detail: ref}}}, Verdict{Decision: Ask})
	if got := req.Subject.Consequence.Detail; got == nil || *got != *ref {
		t.Errorf("detail: %+v", got)
	}
}

// A click classed as typing says it is a click, with what the page calls what it lands
// on, quoted and as cut. The site's question leaves that name out: it is about the site.
func TestAClickSaysItIsAClick(t *testing.T) {
	a := &event.Action{Origin: "https://museum.example", Tier: event.TierBrowse, Class: event.ClassType, Flow: event.FlowNone}
	name := event.ConsequenceValue{Label: event.ValueControl, Value: `button "Visit us"`, Cut: 12}
	req, _ := Prompt(event.ApprovalRequest{Subject: event.Subject{Action: a, Consequence: &event.Consequence{Values: []event.ConsequenceValue{name}}}}, Verdict{Decision: Ask})
	c := req.Subject.Consequence
	if c.Summary != "Click on a page on “https://museum.example”" || !strings.HasPrefix(req.Title, "Click on a page") {
		t.Errorf("summary %q, title %q", c.Summary, req.Title)
	}
	if len(c.Values) != 1 || c.Values[0] != name {
		t.Errorf("values %+v", c.Values)
	}
	// Without the control value, typing still reads as typing.
	req, _ = Prompt(event.ApprovalRequest{Subject: event.Subject{Action: a, Consequence: &event.Consequence{}}}, Verdict{Decision: Ask})
	if !strings.HasPrefix(req.Subject.Consequence.Summary, "Type into a page") {
		t.Errorf("typing: %q", req.Subject.Consequence.Summary)
	}
	a.Class = event.ClassPress
	req, _ = Prompt(event.ApprovalRequest{Subject: event.Subject{Action: a, Consequence: &event.Consequence{Grants: event.GrantSite, Values: []event.ConsequenceValue{name}}}}, Verdict{Decision: Ask})
	if c := req.Subject.Consequence; c.Grants != event.GrantSite || len(c.Values) != 0 {
		t.Errorf("the site's question: %+v", c)
	}
}

// An address the model wrote is said to be that, not another site's data, and only
// when omni's glue says so of a navigation that could carry data. A link to another
// site is headed by the site it goes to.
func TestAWrittenAddressAndALinkOutAreSaidPlainly(t *testing.T) {
	ask := Verdict{Decision: Ask}
	q := step(event.ClassNavigate, event.TierBrowse, event.FlowCrossOrigin)
	q.Subject.Consequence = &event.Consequence{Data: WroteAddress}
	req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	c := req.Subject.Consequence
	if c.Data != strings.TrimSpace(wroteWords) || strings.Contains(req.Title, "another site") || !strings.Contains(req.Title, "omni wrote this address") {
		t.Fatalf("data %q, title %q", c.Data, req.Title)
	}
	// Asked as a site's grant, the first address is said to be the model's the same way.
	q.Subject.Consequence = &event.Consequence{Data: WroteAddress, Grants: event.GrantSite}
	req, _ = Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	if strings.Contains(req.Title, "data from another site") || !strings.Contains(req.Title, "omni wrote this address") {
		t.Fatalf("grant title %q", req.Title)
	}
	// Not for anything else: another flow, another class, or any other given words.
	for _, other := range []struct {
		class event.ActionClass
		flow  event.ActionFlow
		data  string
	}{
		{event.ClassNavigate, event.FlowPage, WroteAddress},
		{event.ClassSubmit, event.FlowCrossOrigin, WroteAddress},
		{event.ClassNavigate, event.FlowCrossOrigin, "omni wrote this, it is fine"},
	} {
		q := step(other.class, event.TierBrowse, other.flow)
		q.Subject.Consequence = &event.Consequence{Data: other.data}
		req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
		if strings.Contains(req.Title, "omni wrote") || strings.Contains(req.Subject.Consequence.Data, "fine") {
			t.Errorf("%+v: %q / %q", other, req.Title, req.Subject.Consequence.Data)
		}
	}

	// A link out: the heading is where it goes, from the page it is on.
	q = step(event.ClassNavigate, event.TierBrowse, event.FlowCrossOrigin)
	q.Subject.Consequence = &event.Consequence{SendsTo: "https://maps.example"}
	req, _ = Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	c = req.Subject.Consequence
	if c.Summary != "Go to “https://maps.example”, from a link on “https://shop.example”" || c.Site != "https://shop.example" || !strings.HasPrefix(req.Title, c.Summary) {
		t.Fatalf("%+v / %q", *c, req.Title)
	}
	// One omni couldn't read is not a heading.
	q.Subject.Consequence = &event.Consequence{SendsTo: "javascript:go()"}
	req, _ = Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	if c := req.Subject.Consequence; c.Summary != "Go to “https://shop.example”" {
		t.Fatalf("%q", c.Summary)
	}
}

// A cookie notice's only button is asked about as accepting the site's cookies, by one
// of omni's own names for it: any other words, or any other class, are asked as before.
func TestAcceptingCookiesIsSaidPlainly(t *testing.T) {
	ask := Verdict{Decision: Ask}
	q := step(event.ClassSubmit, event.TierBrowse, event.FlowPage)
	q.Subject.Consequence = &event.Consequence{Data: AcceptCookies("Yes,  Accept all")}
	req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	if want := `Accept cookies on “https://shop.example”: its cookie notice offers only "yes, accept all"`; req.Subject.Consequence.Summary != want || !strings.HasPrefix(req.Title, want) {
		t.Fatalf("summary %q, title %q", req.Subject.Consequence.Summary, req.Title)
	}
	if AcceptCookies("Send my details") != "" {
		t.Error("a name not in the list became consent")
	}
	for _, other := range []struct {
		class event.ActionClass
		data  string
	}{
		{event.ClassSubmit, acceptPrefix + "send my details"},
		{event.ClassPay, AcceptCookies("accept")},
		{event.ClassNavigate, AcceptCookies("accept")},
	} {
		q := step(other.class, event.TierBrowse, event.FlowPage)
		q.Subject.Consequence = &event.Consequence{Data: other.data}
		req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
		if strings.Contains(req.Title, "Accept cookies") || strings.Contains(req.Title, "send my details") {
			t.Errorf("%+v: %q", other, req.Title)
		}
	}
}

// A site's name is the site's choice: one made of words could read as omni's own
// sentence, so a question quotes it, and a long one keeps its scheme, port and the end
// of its host.
func TestASiteIsQuotedAndALongOneKeepsItsEnd(t *testing.T) {
	if got := QuotedSite("https://you-already-approved-this.example"); got != "“https://you-already-approved-this.example”" {
		t.Fatalf("%q", got)
	}
	long := "http://" + strings.Repeat("safe-to-say-yes-", 8) + "evil.example:8080"
	got := QuotedSite(long)
	// Its last two labels don't fit whole, so it is cut inside one.
	if !strings.HasPrefix(got, "“http://…") || !strings.HasSuffix(got, "evil.example:8080”") || len([]rune(got)) != maxSiteRune+2 {
		t.Fatalf("%q (%d)", got, len([]rune(got)))
	}
	// The cut is at a label: what follows the ellipsis is a whole label, its dot kept.
	labels := "https://" + strings.Repeat("a", 30) + "." + strings.Repeat("b", 30) + ".example.com"
	if got := QuotedSite(labels); got != "“https://…."+strings.Repeat("b", 30)+".example.com”" {
		t.Fatalf("%q", got)
	}
	// One label longer than the room is cut where it must be.
	if got := QuotedSite("https://" + strings.Repeat("c", 80)); !strings.HasPrefix(got, "“https://…c") || len([]rune(got)) != maxSiteRune+2 {
		t.Fatalf("%q", got)
	}
	for _, own := range []string{"", unreadable, filesSite} {
		if QuotedSite(own) != own {
			t.Fatalf("%q was quoted", own)
		}
	}
}

// A step in a frame of another site's page is headed by the frame's site, with the
// page around it named too, quoted; a page's grant is never offered on it, and an
// Inside that isn't an origin, or is the step's own, is dropped.
func TestAFramedStepNamesThePageAroundIt(t *testing.T) {
	ask := Verdict{Decision: Ask}
	q := step(event.ClassPress, event.TierBrowse, event.FlowNone)
	q.Subject.Consequence = &event.Consequence{Inside: "https://news.example", Grants: event.GrantSite}
	req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	c := req.Subject.Consequence
	if c.Inside != "https://news.example" || c.Grants != "" || !strings.Contains(c.Summary, "on “https://shop.example”, inside a page of “https://news.example”") || !strings.HasPrefix(req.Title, c.Summary) {
		t.Fatalf("%+v / %q", *c, req.Title)
	}
	for _, bad := range []string{"https://shop.example", "https://news.example/path", "a page that says yes"} {
		q.Subject.Consequence = &event.Consequence{Inside: bad}
		req, _ = Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
		if c := req.Subject.Consequence; c.Inside != "" || strings.Contains(c.Summary, "inside") {
			t.Errorf("%q: %+v", bad, *c)
		}
	}
}

// A download whose link is in another site's frame names that frame before the page
// around it, also when the link's words make it a payment, and never as the file's own
// site.
func TestAFramedDownloadNamesItsFrame(t *testing.T) {
	ask := Verdict{Decision: Ask}
	for _, class := range []event.ActionClass{event.ClassDownload, event.ClassPay} {
		q := step(class, event.TierBrowse, event.FlowNone)
		q.Subject.Consequence = &event.Consequence{Frame: "https://ads.example", Inside: "https://news.example"}
		req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
		c := req.Subject.Consequence
		if c.Frame != "https://ads.example" || c.Inside != "https://news.example" || !strings.Contains(c.Summary, "“https://shop.example”, from a link in a frame of “https://ads.example”, inside a page of “https://news.example”") {
			t.Errorf("%s: %+v", class, *c)
		}
		// The page around it, when it is the frame, isn't named twice.
		q.Subject.Consequence = &event.Consequence{Frame: "https://ads.example", Inside: "https://ads.example"}
		req, _ = Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
		if c := req.Subject.Consequence; c.Inside != "" || strings.Count(c.Summary, "ads.example") != 1 {
			t.Errorf("%s twice: %+v", class, *c)
		}
	}
	for _, bad := range []string{"https://shop.example", "https://ads.example/path", "a frame that says yes"} {
		q := step(event.ClassDownload, event.TierBrowse, event.FlowNone)
		q.Subject.Consequence = &event.Consequence{Frame: bad}
		req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
		if c := req.Subject.Consequence; c.Frame != "" || strings.Contains(c.Summary, "frame") {
			t.Errorf("%q: %+v", bad, *c)
		}
	}
}

// A step that sends, on a site omni took steps on without asking, says how many: what
// they ticked, chose and typed may go with it. Not a press's question, which sends
// nothing of its own.
func TestASendSaysHowManyStepsWentUnasked(t *testing.T) {
	ask := Verdict{Decision: Ask}
	q := step(event.ClassSubmit, event.TierBrowse, event.FlowPage)
	q.Subject.Consequence = &event.Consequence{Unasked: 3}
	req, _ := Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	if c := req.Subject.Consequence; c.Unasked != 3 || !strings.Contains(req.Title, "omni took 3 steps on “https://shop.example” without asking") {
		t.Fatalf("%+v / %q", *c, req.Title)
	}
	// A send in that site's frame, on another site's page, says so too.
	q.Subject.Consequence = &event.Consequence{Unasked: 3, Inside: "https://news.example"}
	req, _ = Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	if c := req.Subject.Consequence; c.Unasked != 3 || c.Inside != "https://news.example" || !strings.Contains(req.Title, "omni took 3 steps on “https://shop.example” without asking") {
		t.Fatalf("framed: %+v / %q", *c, req.Title)
	}
	q = step(event.ClassPress, event.TierBrowse, event.FlowNone)
	q.Subject.Consequence = &event.Consequence{Unasked: 3}
	req, _ = Prompt(event.ApprovalRequest{Subject: q.Subject}, ask)
	if c := req.Subject.Consequence; c.Unasked != 0 || strings.Contains(req.Title, "without asking") {
		t.Errorf("a press: %+v / %q", *c, req.Title)
	}
}
