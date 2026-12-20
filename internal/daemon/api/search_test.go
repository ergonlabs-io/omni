package api

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	refused(t, c, "session.search", SearchSessionsParams{Query: "aa", Limit: -1}, CodeInvalidParams)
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
	// Nor learn whether a guess is in it, from what a search for the mark left in
	// its place finds: both guesses are said elsewhere, and only one is right.
	mark := markIn(t, got[0].Line)
	h.seed(s.ID, typed("0123456789 wrongguess42"))
	right, wrong := search(t, c, mark+" 0123456789"), search(t, c, mark+" wrongguess42")
	if len(right) != 1 || len(wrong) != 1 {
		t.Errorf("%q found %d with the right guess and %d with a wrong one", mark, len(right), len(wrong))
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
		t.Fatalf("the hit = %+v", got)
	}
	// The mark left where the query was tells nothing of what it was.
	mark := "?" + event.ScrubbedQuery
	if !strings.Contains(got[0].Line, mark) {
		t.Fatalf("no scrubbed query in %q", got[0].Line)
	}
	h.seed(s.ID, typed("zebra4242 wrongguess42"))
	right, wrong := search(t, c, mark+" zebra4242"), search(t, c, mark+" wrongguess42")
	if len(right) != 1 || len(wrong) != 1 {
		t.Errorf("found %d with the right guess and %d with a wrong one", len(right), len(wrong))
	}
	// And a title made from that prompt is scrubbed wherever the client reads it.
	listed := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}).Sessions
	read := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	for _, title := range []Title{listed[0].Title, read.Title} {
		if title.Source != TitlePrompt || strings.Contains(title.Text, "zebra4242") {
			t.Errorf("title = %+v", title)
		}
	}
}

// markIn is the first word of line that redaction wrote.
func markIn(t *testing.T, line string) string {
	t.Helper()
	for _, word := range strings.Fields(line) {
		if strings.Contains(strings.ToLower(word), "redact") {
			return word
		}
	}
	t.Fatalf("no redaction mark in %q", line)
	return ""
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

	// Nor does it read what isn't shared, so how long it takes says nothing of it.
	var mu sync.Mutex
	var read []event.SessionID
	h.srv.searching.reading = func(id event.SessionID) {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, id)
	}
	search(t, c, "payroll")
	mu.Lock()
	if !slices.Equal(read, []event.SessionID{mine.ID}) {
		t.Errorf("the shared client's search read %v, want only %v", read, mine.ID)
	}
	mu.Unlock()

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
	search(t, c, "minutes")
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := strings.Count(h.logs.String(), "api: search of "+string(bad.ID)); n != 1 {
		t.Errorf("the damaged log was reported %d times", n)
	}
	h.mu.Unlock()
	whole := append([]byte{'{'}, data[1:]...)
	for _, b := range [][]byte{whole, data} {
		if err := os.WriteFile(seg, b, 0o600); err != nil {
			t.Fatal(err)
		}
		search(t, c, "minutes")
	}
	h.mu.Lock()
	if n := strings.Count(h.logs.String(), "api: search of "+string(bad.ID)); n != 2 {
		t.Errorf("damaged again, the log was reported %d times in all", n)
	}
}

func TestSearchCutsALongLineAroundTheWord(t *testing.T) {
	q, err := searchQueryOf("needle")
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("é", 400)
	before, line, after := q.excerpt(long + "\n" + long + " NEEDLE\x1b[31m " + strings.Repeat("z", 400) + "\n" + long)
	if !strings.Contains(line, "NEEDLE") || strings.ContainsRune(line, '\x1b') {
		t.Fatalf("line = %q", line)
	}
	if n := utf8.RuneCountInString(line); n > searchLineRunes+2 {
		t.Errorf("line is %d runes", n)
	}
	for _, near := range []string{before, after} {
		if n := utf8.RuneCountInString(near); n == 0 || n > searchNearRunes {
			t.Errorf("a line beside it is %d runes", n)
		}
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
	for _, word := range []string{"март", "ОТЧЁТ", "請求", "請", "&&", `"quoted`} {
		if got := search(t, c, word); len(got) != 1 {
			t.Errorf("%q found %v", word, hitIDs(got))
		}
	}
}

// The quick look through a log's bytes must not pass over what decoding would find.
func TestSearchFindsWhatALogWritesAnotherWay(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	s := h.session(c, "s")
	escaped := string(rune(92)) + "u0062anana"
	h.seed(s.ID,
		event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "run", Status: event.ToolCompleted,
			RawInput: []byte(`{"command":"echo ` + escaped + `"}`)},
		typed("\u212Aelvin scale"), typed("\u0130stanbul office"),
	)
	for _, word := range []string{"banana", "kelvin", "istanbul"} {
		if got := search(t, c, word); len(got) != 1 {
			t.Errorf("%q found %v", word, hitIDs(got))
		}
	}
}

func TestSearchPassesOverWhatIsTooBigToShow(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	s := h.session(c, "s")
	h.seed(s.ID, typed("hugeword "+strings.Repeat("x ", readBudget/2)), typed("smallword"))
	if got := search(t, c, "hugeword"); len(got) != 0 {
		t.Errorf("found an entry that is shown as a notice: %v", hitIDs(got))
	}
	if got := search(t, c, "smallword"); len(got) != 1 {
		t.Errorf("found %v", hitIDs(got))
	}
}

// Every kind of entry that is searched has its words found.
func TestSearchReadsEveryKindItNames(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	said := map[event.Kind]event.Body{
		event.KindUserMessage:      typed("word0x"),
		event.KindAssistantMessage: said("word1x"),
		event.KindReasoning:        event.Reasoning{Summary: "word2x"},
		event.KindToolCall:         event.ToolCall{ToolCallID: "c1", Tool: "bash", ToolKind: event.ToolKindExecute, Title: "word3x", Status: event.ToolCompleted},
		event.KindDiff:             event.Diff{Changes: []event.FileChange{{Path: "word4x.txt", Change: "modify"}}},
		event.KindApprovalRequest:  event.ApprovalRequest{ApprovalID: "a1", Title: "word5x", Subject: event.Subject{Type: "command"}},
		event.KindPeerMessage:      event.PeerMessage{From: "other", Type: "note", Authority: "peer", Body: []byte(`{"text":"word6x"}`)},
		event.KindTodo:             event.Todo{Steps: []event.TodoStep{{Text: "word7x", Status: "pending"}}},
		event.KindResult:           event.Result{Summary: "word8x", Status: "success"},
		event.KindNotice:           event.Notice{Level: "info", Code: "note", Text: "word9x"},
		event.KindDocumentCheck:    event.DocumentCheck{Turn: "t1", Files: []event.DocumentFile{{Path: "word10x.docx"}}},
	}
	if len(said) != len(searchedKinds) {
		t.Fatalf("%d kinds are searched, and there are entries here for %d", len(searchedKinds), len(said))
	}
	for kind, body := range said {
		s := h.session(c, string(kind))
		h.seed(s.ID, body)
		if got := search(t, c, searchText(event.Item{Body: body})); len(got) != 1 || got[0].Kind != kind {
			t.Errorf("%s found %+v", kind, got)
		}
	}
}

func TestSearchCapsWhatOneCallAsks(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	for i := range 101 {
		h.seed(h.session(c, "s"+strconv.Itoa(i)).ID, typed("common budget"))
	}
	got := rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Query: "budget", Limit: 1000})
	if len(got.Hits) != 100 || !got.More {
		t.Errorf("%d hits, more %v", len(got.Hits), got.More)
	}
	// A lone letter narrows nothing, and is left out.
	if got := search(t, c, "q budget"); len(got) != searchDefaultHits {
		t.Errorf("with a lone letter: %d hits", len(got))
	}
	refused(t, c, "session.search", SearchSessionsParams{Query: "a b ?"}, CodeInvalidParams)
	words := make([]string, 17)
	for i := range words {
		words[i] = "word" + strconv.Itoa(i)
	}
	search(t, c, strings.Join(words[:16], " "))
	refused(t, c, "session.search", SearchSessionsParams{Query: strings.Join(words, " ")}, CodeInvalidParams)
}

// held is a hook on the reading of sessions, which can hold the first read until
// it is let go.
type heldReads struct {
	reads          atomic.Int32
	entered, letGo chan struct{}
}

func holdFirstRead(srv *Server) *heldReads {
	held := &heldReads{entered: make(chan struct{}), letGo: make(chan struct{})}
	srv.searching.reading = func(event.SessionID) {
		if held.reads.Add(1) == 1 {
			close(held.entered)
			<-held.letGo
		}
	}
	return held
}

type searchAnswer struct {
	got SearchSessionsResult
	err error
}

func goSearch(c *Client, query string) chan searchAnswer {
	out := make(chan searchAnswer, 1)
	go func() {
		got, err := tryCall(c, "session.search", SearchSessionsParams{Query: query})
		out <- searchAnswer{got, err}
	}()
	return out
}

func await[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(testTimeout):
		t.Fatalf("no %s", what)
		panic("unreachable")
	}
}

// While a shared client's search reads, what is shared can be changed, and what
// stops being shared isn't in its answer.
func TestSearchHoldsNoLockWhileItReads(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	s := h.session(owner, "s")
	h.seed(s.ID, typed("payroll"))
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	held := holdFirstRead(h.srv)
	c := h.shared(r)
	answer := goSearch(c, "payroll")
	await(t, held.entered, "search")
	var letGo sync.Once
	defer letGo.Do(func() { close(held.letGo) })

	// Its connection goes on answering, and the owner can stop sharing, which cuts
	// the shared client off.
	rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	h.shareProject(s.ProjectID)
	letGo.Do(func() { close(held.letGo) })
	if got := await(t, answer, "answer"); len(got.got.Hits) != 0 {
		t.Errorf("after sharing ended: %v", hitIDs(got.got.Hits))
	}
}

// What a shared client may see is asked again before it is answered, whether or
// not a change to it cut the client off.
func TestSearchAsksAgainBeforeItAnswers(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	s := h.session(owner, "s")
	h.seed(s.ID, typed("payroll"))
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	// Runs once the sessions are chosen, and leaves this one shared with nobody.
	h.srv.searching.reading = func(id event.SessionID) {
		h.srv.sharing.mu.Lock()
		defer h.srv.sharing.mu.Unlock()
		if h.srv.sharing.sessions == nil {
			h.srv.sharing.sessions = map[event.SessionID]sharedSession{}
		}
		h.srv.sharing.sessions[id] = sharedSession{list: sharedList{ok: true}}
	}
	got := rpc[SearchSessionsResult](t, h.shared(r), "session.search", SearchSessionsParams{Query: "payroll"})
	if len(got.Hits) != 0 || got.More {
		t.Errorf("answer = %+v", got)
	}
}

// Shared clients together run one search at a time, which holds up none of the
// owner's.
func TestSearchRunsOneSharedSearchAtATime(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	s := h.session(owner, "s")
	h.seed(s.ID, typed("payroll"))
	other := h.enroll(owner, "other")
	h.shareProject(s.ProjectID, entry(r.Name, "view"), entry(other.Name, "view"))
	held := holdFirstRead(h.srv)
	first := goSearch(h.shared(r), "payroll")
	await(t, held.entered, "search")

	if got := search(t, owner, "payroll"); len(got) != 1 {
		t.Errorf("the owner found %v", hitIDs(got))
	}
	second := goSearch(h.shared(other), "payroll")
	select {
	case <-second:
		t.Error("a second shared search ran beside the first")
	case <-time.After(200 * time.Millisecond):
	}
	if n := held.reads.Load(); n != 2 {
		t.Errorf("%d reads, want the first shared search's and the owner's", n)
	}
	close(held.letGo)
	for _, answer := range []chan searchAnswer{first, second} {
		if got := await(t, answer, "answer"); got.err != nil || len(got.got.Hits) != 1 {
			t.Errorf("answer = %+v %v", got.got, got.err)
		}
	}
}

func TestSearchEndsTheOneBefore(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	h.seed(h.session(c, "s").ID, typed("payroll"))
	held := holdFirstRead(h.srv)
	first := goSearch(c, "payroll")
	await(t, held.entered, "search")
	second := await(t, goSearch(c, "payroll"), "second answer")
	close(held.letGo)
	if second.err != nil || len(second.got.Hits) != 1 || second.got.Partial {
		t.Errorf("the second = %+v %v", second.got, second.err)
	}
	if got := await(t, first, "first answer"); got.err != nil || !got.got.Partial || got.got.Unread != 0 {
		t.Errorf("the first = %+v %v", got.got, got.err)
	}
}

func TestSearchStopsAtItsTimeLimit(t *testing.T) {
	h := newHarness(t)
	h.srv.searching.limit = time.Nanosecond
	c := h.client("owner")
	h.seed(h.session(c, "s").ID, typed("payroll"))
	got := rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Query: "payroll"})
	if !got.Partial || len(got.Hits) != 0 || got.Unread != 0 {
		t.Errorf("answer = %+v", got)
	}
}

func TestSearchStopsOnceNothingNewerIsLeft(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	for i := range searchWorkers * 8 {
		h.seed(h.session(c, "old"+strconv.Itoa(i)).ID, typed("payroll"))
	}
	tick()
	h.seed(h.session(c, "new").ID, typed("payroll"))
	var reads atomic.Int32
	h.srv.searching.reading = func(event.SessionID) { reads.Add(1) }
	got := rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Query: "payroll", Limit: 1})
	if len(got.Hits) != 1 || !got.More {
		t.Fatalf("answer = %+v", got)
	}
	if n := int(reads.Load()); n > searchWorkers*4 {
		t.Errorf("read %d sessions for one hit", n)
	}
}

// A notice standing in for a hidden entry is not found: a hit would tell that the
// entry is there, and its kind.
func TestSearchNeverMatchesAStandIn(t *testing.T) {
	codes := standInCodes(t)
	for _, code := range codes {
		if text := searchText(event.Item{ID: "itm", Body: event.Notice{Level: "info", Code: code, Text: "words"}}); text != "" {
			t.Errorf("the stand-in %s is searched as %q", code, text)
		}
	}
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	s := h.session(owner, "s")
	h.seed(s.ID, event.PeerMessage{From: "other", Type: "note", Authority: "peer", Body: []byte(`{"text":"hello"}`)})
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	for _, word := range []string{"omitted", "outside", "scope"} {
		if got := search(t, h.shared(r), word); len(got) != 0 {
			t.Errorf("%q found %+v", word, got)
		}
	}
	// Were one searched after all, its hit would still not name the hidden kind.
	delete(searchedQuietNotices, noticeSharingOmitted)
	defer func() { searchedQuietNotices[noticeSharingOmitted] = true }()
	got := search(t, h.shared(r), "omitted")
	if len(got) != 1 || got[0].Kind != event.KindNotice {
		t.Errorf("a searched stand-in gives %+v, want a hit of kind notice", got)
	}
}

// standInCodes is the code of every notice the package puts in an entry's place,
// read from the source: a notice that takes another item's ID stands in for it.
func standInCodes(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	consts, used := map[string]string{}, []ast.Expr{}
	// field is the value a composite literal gives a field.
	field := func(lit *ast.CompositeLit, name string) ast.Expr {
		for _, e := range lit.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == name {
					return kv.Value
				}
			}
		}
		return nil
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if i < len(n.Values) {
						if v, ok := n.Values[i].(*ast.BasicLit); ok && v.Kind == token.STRING {
							consts[id.Name], _ = strconv.Unquote(v.Value)
						}
					}
				}
			case *ast.CompositeLit:
				id, ok := field(n, "ID").(*ast.SelectorExpr)
				if !ok || id.Sel.Name != "ID" {
					return true
				}
				if body, ok := field(n, "Body").(*ast.CompositeLit); ok {
					if sel, ok := body.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Notice" {
						used = append(used, field(body, "Code"))
					}
				}
			}
			return true
		})
	}
	// Those of sharing (two), the organization's policy (two), captures and size.
	if len(used) < 6 {
		t.Fatalf("found %d stand-ins in the source", len(used))
	}
	var codes []string
	for _, e := range used {
		id, ok := e.(*ast.Ident)
		if !ok || consts[id.Name] == "" {
			t.Fatalf("a stand-in's code at %s isn't a constant of this package", fset.Position(e.Pos()))
		}
		codes = append(codes, consts[id.Name])
	}
	return codes
}

// heldAll is a hook that holds every read of a session until letGo is closed, and
// says as each one starts.
func heldAll(srv *Server) (entered chan struct{}, letGo func()) {
	entered = make(chan struct{}, 100)
	gate := make(chan struct{})
	srv.searching.reading = func(event.SessionID) {
		entered <- struct{}{}
		<-gate
	}
	var once sync.Once
	return entered, func() { once.Do(func() { close(gate) }) }
}

func TestSearchRunsTwoOfTheOwnersAtATime(t *testing.T) {
	h := newHarness(t)
	entered, letGo := heldAll(h.srv)
	defer letGo()
	c := h.client("owner")
	h.seed(h.session(c, "s").ID, typed("payroll"))
	var answers []chan searchAnswer
	for _, name := range []string{"first", "second", "third"} {
		answers = append(answers, goSearch(h.client(name), "payroll"))
	}
	await(t, entered, "first search")
	await(t, entered, "second search")
	select {
	case <-entered:
		t.Error("a third search ran beside two")
	case <-time.After(200 * time.Millisecond):
	}
	letGo()
	for _, answer := range answers {
		if got := await(t, answer, "answer"); got.err != nil || len(got.got.Hits) != 1 {
			t.Errorf("answer = %+v %v", got.got, got.err)
		}
	}
}

// The time a search has to look starts once it has a slot, not while it waits.
func TestSearchTimeStartsWithItsTurn(t *testing.T) {
	h := newSharingHarness(t)
	h.srv.searching.limit, h.srv.searching.wait = 2*time.Second, testTimeout
	owner := h.client("owner")
	r, other := h.enroll(owner, "reviewer"), h.enroll(owner, "other")
	s := h.session(owner, "s")
	h.seed(s.ID, typed("payroll"))
	h.shareProject(s.ProjectID, entry(r.Name, "view"), entry(other.Name, "view"))
	held := holdFirstRead(h.srv)
	first := goSearch(h.shared(r), "payroll")
	await(t, held.entered, "search")
	second := goSearch(h.shared(other), "payroll")
	// sleep: the second search has to wait longer than its time limit.
	<-time.After(2500 * time.Millisecond)
	close(held.letGo)
	await(t, first, "first answer")
	if got := await(t, second, "second answer"); got.err != nil || got.got.Partial || len(got.got.Hits) != 1 {
		t.Errorf("after waiting its turn: %+v %v", got.got, got.err)
	}
}

func TestSearchGivesUpWaitingForASlot(t *testing.T) {
	h := newSharingHarness(t)
	h.srv.searching.wait = 50 * time.Millisecond
	owner := h.client("owner")
	r, other := h.enroll(owner, "reviewer"), h.enroll(owner, "other")
	s := h.session(owner, "s")
	h.seed(s.ID, typed("payroll"))
	h.shareProject(s.ProjectID, entry(r.Name, "view"), entry(other.Name, "view"))
	held := holdFirstRead(h.srv)
	var once sync.Once
	letGo := func() { once.Do(func() { close(held.letGo) }) }
	defer letGo()
	first := goSearch(h.shared(r), "payroll")
	await(t, held.entered, "search")
	got := await(t, goSearch(h.shared(other), "payroll"), "answer while the slot is taken")
	if got.err != nil || !got.got.Partial || len(got.got.Hits) != 0 {
		t.Errorf("answer = %+v %v", got.got, got.err)
	}
	letGo()
	await(t, first, "first answer")
}

// A scoped client has one search however many connections it makes, so it takes
// one place in the queue.
func TestSearchGivesAClientOnePlace(t *testing.T) {
	h := newSharingHarness(t)
	owner := h.client("owner")
	r := h.enroll(owner, "reviewer")
	s := h.session(owner, "s")
	h.seed(s.ID, typed("payroll"))
	h.shareProject(s.ProjectID, entry(r.Name, "view"))
	held := holdFirstRead(h.srv)
	first := goSearch(h.shared(r), "payroll")
	await(t, held.entered, "search")
	second := goSearch(h.shared(r), "payroll")
	// sleep: nothing says a search has joined the queue.
	<-time.After(200 * time.Millisecond)
	close(held.letGo)
	if got := await(t, first, "first answer"); got.err != nil || !got.got.Partial {
		t.Errorf("the first = %+v %v", got.got, got.err)
	}
	if got := await(t, second, "second answer"); got.err != nil || got.got.Partial || len(got.got.Hits) != 1 {
		t.Errorf("the second = %+v %v", got.got, got.err)
	}
}

func TestSearchCanBeCancelled(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	h.seed(h.session(c, "s").ID, typed("payroll"))
	held := holdFirstRead(h.srv)
	first := goSearch(c, "payroll")
	await(t, held.entered, "search")
	stopped := rpc[SearchSessionsResult](t, c, "session.search", SearchSessionsParams{Cancel: true})
	close(held.letGo)
	if len(stopped.Hits) != 0 {
		t.Errorf("cancelling answered %+v", stopped)
	}
	if got := await(t, first, "answer"); got.err != nil || !got.got.Partial {
		t.Errorf("the cancelled search = %+v %v", got.got, got.err)
	}
}

// A title made from a prompt goes with what is scrubbed from it, in the list and the
// view alike, as soon as the scrub returns.
func TestScrubRefreshesThePromptTitle(t *testing.T) {
	h, f := terminalHarness(t)
	c := h.client("setup")
	s := h.session(c, "s")
	secret := "hunter2-fake-secret-9911"
	h.seed(s.ID, typed("log in with "+secret+" please"))
	listed := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}).Sessions
	if len(listed) != 1 || !strings.Contains(listed[0].Title.Text, secret) {
		t.Fatalf("before the scrub the list shows %+v", listed)
	}
	f.connectAs(theirClient)
	person := h.client("person")
	rpc[ScrubResult](t, person, "session.scrub", ScrubParams{SessionID: s.ID, Secret: secret, Token: tokenOf(t, person)})
	listed = rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}).Sessions
	read := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if len(listed) != 1 {
		t.Fatalf("listed %+v", listed)
	}
	for _, title := range []Title{listed[0].Title, read.Title} {
		if strings.Contains(title.Text, secret) {
			t.Errorf("the title still holds what was scrubbed: %+v", title)
		}
	}
}
