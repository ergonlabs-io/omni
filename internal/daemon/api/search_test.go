package api

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
)

// sessionNamed is harness.session with a name a person gave.
func (h *harness) sessionNamed(c *Client, msgID, name string) Session {
	h.t.Helper()
	dir := filepath.Join(h.home, "work", msgID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	return rpc[SessionResult](h.t, c, "session.create", CreateSessionParams{ClientMsgID: msgID, Path: dir, Name: name}).Session
}

func search(t *testing.T, c *Client, query string) []SearchHit {
	t.Helper()
	return rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Query: query}).Hits
}

func hitIDs(hits []SearchHit) []event.SessionID {
	ids := make([]event.SessionID, len(hits))
	for i, h := range hits {
		ids[i] = h.Session.ID
	}
	return ids
}

func said(text string) event.Body {
	return event.AssistantMessage{Content: textParts(text)}
}

func typed(text string) event.Body {
	return event.UserMessage{Source: event.SourceHuman, Content: textParts(text)}
}

// tick waits out the millisecond, so that what is written next is later than what
// was written last.
func tick() {
	for at := time.Now().UnixMilli(); time.Now().UnixMilli() == at; {
	}
}

func TestSearchFindsSessionsByWhatWasSaidAndDone(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	invoice, holiday, named := h.session(c, "invoice"), h.session(c, "holiday"), h.sessionNamed(c, "named", "budget-2025")
	// The words are in different entries: a person's message and a command.
	h.seed(invoice.ID,
		typed("please fix the Invoice totals"),
		event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "python3 fix.py",
			Status: event.ToolCompleted, RawInput: []byte(`{"command":"python3 fix.py"}`),
			RawOutput: []byte(`{"output":"before line\nwrote Spreadsheet Q3.xlsx\nafter line"}`)},
	)
	h.seed(holiday.ID, typed("plan a holiday"), said("Überweisung sent; see the spreadsheet"))

	got := search(t, c, "INVOICE spreadsheet")
	if want := []event.SessionID{invoice.ID}; !slices.Equal(hitIDs(got), want) {
		t.Fatalf("hits = %v, want %v", hitIDs(got), want)
	}
	hit := got[0]
	// Both lines hold one word, so the later entry's is the one shown.
	if hit.Line != "wrote Spreadsheet Q3.xlsx" || hit.Before != "before line" || hit.After != "after line" {
		t.Errorf("line = %q between %q and %q", hit.Line, hit.Before, hit.After)
	}
	if hit.Kind != event.KindToolCall || hit.ItemID == "" || hit.Seq == 0 || hit.AtMs == 0 || hit.Session.Title.Text == "" {
		t.Errorf("hit = %+v", hit)
	}
	// The hit names the entry session.read gives.
	read := rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: invoice.ID, From: hit.Seq, Limit: 1})
	if len(read.Entries) != 1 || read.Entries[0].Item.ID != hit.ItemID {
		t.Errorf("entry %d is %+v, not %s", hit.Seq, read.Entries, hit.ItemID)
	}

	if got := search(t, c, "überweisung"); !slices.Equal(hitIDs(got), []event.SessionID{holiday.ID}) {
		t.Errorf("a word outside ASCII found %v", hitIDs(got))
	}
	if got := search(t, c, "invoice holiday"); len(got) != 0 {
		t.Errorf("words that no one session holds found %v", hitIDs(got))
	}
	got = search(t, c, "budget")
	if !slices.Equal(hitIDs(got), []event.SessionID{named.ID}) || got[0].Line != "" || got[0].AtMs == 0 {
		t.Errorf("a name found %+v", got)
	}
	if got := search(t, c, "output"); len(got) != 0 {
		t.Errorf("a field's name found %v", hitIDs(got))
	}

	refused(t, c, "session.search", SearchSessionsParams{Query: "  "}, CodeInvalidParams)
	refused(t, c, "session.search", SearchSessionsParams{Query: strings.Repeat("a", searchMaxQuery+1)}, CodeInvalidParams)
	refused(t, c, "session.search", SearchSessionsParams{Query: "a", Limit: -1}, CodeInvalidParams)
}

func TestSearchIsNewestMatchFirst(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	older, newer := h.session(c, "older"), h.session(c, "newer")
	h.seed(older.ID, typed("the ledger"))
	tick()
	h.seed(newer.ID, typed("the ledger again"))
	tick()
	// The session with the older match was used since, and the order is the matches'.
	h.seed(older.ID, typed("something else"))

	got := search(t, c, "ledger")
	if want := []event.SessionID{newer.ID, older.ID}; !slices.Equal(hitIDs(got), want) {
		t.Fatalf("hits = %v, want %v", hitIDs(got), want)
	}
	one := rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Query: "ledger", Limit: 1})
	if !slices.Equal(hitIDs(one.Hits), []event.SessionID{newer.ID}) || !one.More {
		t.Errorf("one hit = %v, more %v", hitIDs(one.Hits), one.More)
	}
}

// A search stops once no session left to read could hold a newer match, and not
// merely once it has enough.
func TestSearchReadsOnPastItsLimit(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	var busy []Session
	for i := range searchWorkers*4 + 1 {
		s := h.session(c, "busy"+strconv.Itoa(i))
		h.seed(s.ID, typed("quarterly report"))
		busy = append(busy, s)
	}
	tick()
	late := h.session(c, "late")
	h.seed(late.ID, typed("quarterly report, newest"))
	tick()
	for _, s := range busy {
		h.seed(s.ID, typed("carry on"))
	}
	got := rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Query: "quarterly", Limit: 1})
	if !slices.Equal(hitIDs(got.Hits), []event.SessionID{late.ID}) {
		t.Fatalf("hits = %v, want the session with the newest match, %v", hitIDs(got.Hits), late.ID)
	}
}

func TestSearchMatchesOnlyWhatALogStillSays(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	s := h.session(c, "s")
	call := func(title string, status event.ToolStatus) event.Item {
		return event.Item{ID: "itm_call", Body: event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: title, Status: status}}
	}
	appendItemsOutside(t, h.store, s.ID,
		call("supersededword", event.ToolInProgress),
		call("finished", event.ToolCompleted),
		event.Item{ID: "itm_gone", Body: typed("tombstonedword")},
		// None of these is shown as said.
		event.Item{ID: "itm_sys", Body: event.UserMessage{Source: event.SourceSystem, Content: textParts("injectedword")}},
		event.Item{ID: "itm_quiet", Body: event.Notice{Level: "info", Code: "turn_started", Text: "quietword"}},
	)
	if got := search(t, c, "tombstonedword"); len(got) != 1 {
		t.Fatalf("before it was removed: %v", hitIDs(got))
	}
	seq := search(t, c, "tombstonedword")[0].Seq
	ctx := context.Background()
	hold, err := h.store.Hold(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Tombstone([]uint64{seq}, "test"); err != nil {
		t.Fatal(err)
	}
	hold.Release()

	for _, word := range []string{"supersededword", "tombstonedword", "injectedword", "quietword"} {
		if got := search(t, c, word); len(got) != 0 {
			t.Errorf("%s found %+v", word, got)
		}
	}
	if got := search(t, c, "finished"); len(got) != 1 {
		t.Errorf("the call's latest title found %v", hitIDs(got))
	}
}

// A word a client's view hides must not be found by that client: not in a result,
// and not by there being one.
func TestSearchNeverMatchesWhatTheViewHides(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	s := h.session(owner, "s")
	secret, token := "fake-secret-sharing-0123456789", fakeGitHubToken()
	h.seed(s.ID,
		typed("the key is "+secret+" for the upload"),
		event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "push", Status: event.ToolCompleted,
			RawOutput: []byte(`{"output":"token ` + token + ` accepted"}`)},
	)
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	c := h.shared(r)

	for _, hidden := range []string{secret, "0123456789", token, token[4:20]} {
		if got := search(t, c, hidden); len(got) != 0 {
			t.Errorf("the shared client found %q: %+v", hidden, got)
		}
		// Nor beside a word it can see.
		if got := search(t, c, "upload "+hidden); len(got) != 0 {
			t.Errorf("the shared client found %q with a shown word: %+v", hidden, got)
		}
	}
	got := search(t, c, "upload")
	if len(got) != 1 {
		t.Fatalf("a shown word found %v", hitIDs(got))
	}
	if shown := got[0].Before + got[0].Line + got[0].After; strings.Contains(shown, secret) {
		t.Errorf("the result shows the secret: %q", shown)
	}
}

// A client that may not have captures gets web addresses scrubbed, and can't find
// what that took out.
func TestSearchMatchesScrubbedAddresses(t *testing.T) {
	h := newHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "s")
	h.seed(s.ID, typed("open https://example.test/callback?code=zebra4242 please"))
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	c := h.client("observer")
	if got := search(t, c, "zebra4242"); len(got) != 0 {
		t.Errorf("found what was scrubbed: %+v", got)
	}
	got := search(t, c, "please")
	if len(got) != 1 || strings.Contains(got[0].Line+got[0].Session.Title.Text, "zebra4242") {
		t.Errorf("the hit = %+v", got)
	}
}

func TestSearchStaysInWhatIsShared(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	mine, theirs := h.session(owner, "visible"), h.sessionNamed(owner, "private", "secretproject")
	if mine.ProjectID == theirs.ProjectID {
		t.Fatal("the two sessions share a project")
	}
	h.seed(mine.ID, typed("payroll for March"))
	h.seed(theirs.ID, typed("payroll for April"))
	h.shareProject(mine.ProjectID, entry(r.Name, "view"))
	c := h.shared(r)

	if got := search(t, owner, "payroll"); len(got) != 2 {
		t.Fatalf("the owner found %v", hitIDs(got))
	}
	in := rpc[SearchSessionsResult](t, owner, "session.search", SearchSessionsParams{Query: "payroll", ProjectID: theirs.ProjectID})
	if !slices.Equal(hitIDs(in.Hits), []event.SessionID{theirs.ID}) {
		t.Errorf("within a project: %v", hitIDs(in.Hits))
	}
	if got := search(t, c, "payroll"); !slices.Equal(hitIDs(got), []event.SessionID{mine.ID}) {
		t.Errorf("the shared client found %v, want only %v", hitIDs(got), mine.ID)
	}
	for _, p := range []SearchSessionsParams{{Query: "april"}, {Query: "secretproject"}, {Query: "payroll", ProjectID: theirs.ProjectID}} {
		if got := rpc[SearchSessionsResult](t, c, "session.search", p); len(got.Hits) != 0 || got.More || got.Unread != 0 {
			t.Errorf("%+v told the shared client %+v", p, got)
		}
	}

	h.shareProject(mine.ProjectID)
	if got, err := tryCall(c, "session.search", SearchSessionsParams{Query: "payroll"}); err == nil && len(got.Hits) != 0 {
		t.Errorf("after sharing ended: %v", hitIDs(got.Hits))
	}
}

func tryCall(c *Client, method string, params any) (SearchSessionsResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var out SearchSessionsResult
	err := c.Call(ctx, method, params, &out)
	return out, err
}

func TestSearchSaysWhenALogCannotBeRead(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	good, bad := h.session(c, "good"), h.session(c, "bad")
	h.seed(good.ID, typed("minutes"))
	h.seed(bad.ID, typed("minutes"), typed("more"))
	if got := search(t, c, "minutes"); len(got) != 2 {
		t.Fatalf("found %v", hitIDs(got))
	}
	seg := filepath.Join(h.home, "sessions", string(bad.ID), "log", "000001.seg")
	data, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = 'x'
	if err := os.WriteFile(seg, data, 0o600); err != nil {
		t.Fatal(err)
	}
	got := rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Query: "minutes"})
	if !slices.Equal(hitIDs(got.Hits), []event.SessionID{good.ID}) || got.Unread != 1 {
		t.Errorf("hits %v, unread %d", hitIDs(got.Hits), got.Unread)
	}
}

func TestSearchCutsALongLineAroundTheWord(t *testing.T) {
	q, err := searchQueryOf("needle")
	if err != nil {
		t.Fatal(err)
	}
	m, ok := q.match(strings.Repeat("é", 400) + " NEEDLE\x1b[31m " + strings.Repeat("z", 400))
	if !ok || !strings.Contains(m.line, "NEEDLE") || strings.ContainsRune(m.line, '\x1b') {
		t.Fatalf("match = %v %q", ok, m.line)
	}
	if n := utf8.RuneCountInString(m.line); n > searchLineRunes+2 {
		t.Errorf("line is %d runes", n)
	}
}

// A word with no ASCII letters is looked for too, however the log wrote it.
func TestSearchFindsWordsOutsideASCII(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	s := h.session(c, "s")
	h.seed(s.ID,
		typed("Отчёт за МАРТ"),
		event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "run", Status: event.ToolCompleted,
			RawInput: []byte(`{"command":"echo \u8acb\u6c42"}`), RawOutput: []byte(`{"output":"a \"quoted\" && b"}`)},
	)
	for _, word := range []string{"март", "ОТЧЁТ", "請求", "&&", `"`} {
		if got := search(t, c, word); len(got) != 1 {
			t.Errorf("%q found %v", word, hitIDs(got))
		}
	}
}
