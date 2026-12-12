package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// session.search reads the logs as they are each time it's asked. It keeps no
// index, so there is no second copy of a session to protect, scrub or expire,
// and what was removed from a log is gone from search at once. Every entry it
// matches goes through conn.shown first, as session.read's do, so a word is
// found only if this client could read it.
//
// A search can take seconds, so it holds no lock while it reads: a scoped
// client's takes sharingMu to choose its sessions, and again to answer, leaving
// out any that stopped being shared in between.

const (
	searchDefaultHits = 20
	searchMaxHits     = 100
	searchMaxQuery    = 500 // bytes
	searchMaxWords    = 16
	searchWorkers     = 4
	searchLineRunes   = 160 // of the matching line
	searchNearRunes   = 80  // of the line before and after it
)

const (
	// searchTimeLimit is how long one call looks, once it has a slot, before it
	// answers with what it has.
	searchTimeLimit = 20 * time.Second
	// searchQueueWait is how long it waits for a slot before it gives up.
	searchQueueWait = 5 * time.Second
	// How many searches run at once: the owner's, and apart from them those of all
	// scoped clients together, which so can't hold up the owner's.
	searchOwnerSlots  = 2
	searchSharedSlots = 1
)

// searching is the daemon's state for session.search.
type searching struct {
	owner, shared chan struct{}
	limit, wait   time.Duration
	// reading, if a test sets it, is called before each session is read.
	reading func(event.SessionID)

	mu sync.Mutex
	// live is each asker's latest search, and damaged the logs already reported.
	live    map[any]*liveSearch
	damaged map[event.SessionID]bool
}

type liveSearch struct{ end context.CancelFunc }

func newSearching() *searching {
	return &searching{owner: make(chan struct{}, searchOwnerSlots), shared: make(chan struct{}, searchSharedSlots),
		limit: searchTimeLimit, wait: searchQueueWait, live: map[any]*liveSearch{}, damaged: map[event.SessionID]bool{}}
}

// asker is whose searches replace one another. The owner's are a connection's own.
// A scoped client's are the client's, however many connections it makes, so that
// it has one place in the queue and others get their turn: a channel serves those
// waiting on it in the order they came.
func (c *conn) asker() any {
	switch {
	case c.sharingName != "":
		return sharingClientPrefix + c.sharingName
	case c.remote != nil:
		return remoteClientPrefix + c.remote.Key + "/" + c.remote.Peer
	}
	return c
}

// begin is the context of an asker's next search. It ends the one before, whose
// answer whoever typed on no longer wants.
func (s *searching) begin(parent context.Context, asker any) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	mine := &liveSearch{cancel}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.live[asker]; old != nil {
		old.end()
	}
	s.live[asker] = mine
	return ctx, func() {
		cancel()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.live[asker] == mine {
			delete(s.live, asker)
		}
	}
}

// stop ends the search an asker has running.
func (s *searching) stop(asker any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old := s.live[asker]; old != nil {
		old.end()
	}
}

// healed forgets that a log was damaged, so damage to it again is reported.
func (s *searching) healed(id event.SessionID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.damaged, id)
}

// firstReport says a damaged log has not been reported before.
func (s *searching) firstReport(id event.SessionID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := !s.damaged[id]
	s.damaged[id] = true
	return first
}

func (c *call) sessionSearch(p SearchSessionsParams) (SearchSessionsResult, error) {
	if p.Cancel {
		c.s.searching.stop(c.c.asker())
		return SearchSessionsResult{Hits: []SearchHit{}}, nil
	}
	q, err := searchQueryOf(p.Query)
	if err != nil {
		return SearchSessionsResult{}, err
	}
	limit := p.Limit
	switch {
	case limit < 0:
		return SearchSessionsResult{}, invalidParams("limit %d is negative", limit)
	case limit == 0:
		limit = searchDefaultHits
	}
	limit = min(limit, searchMaxHits)
	ctx, done := c.s.searching.begin(c.ctx, c.c.asker())
	c.later = func() (any, error) {
		defer done()
		return c.search(ctx, q, p.ProjectID, limit)
	}
	return SearchSessionsResult{}, nil
}

// underSharing runs fn with sharing held still, for a client that sharing limits.
func (c *call) underSharing(fn func()) {
	if c.c.scoped() {
		c.s.sharingMu.RLock()
		defer c.s.sharingMu.RUnlock()
	}
	fn()
}

// searchFound is a session that holds every word.
type searchFound struct {
	sum *summary
	hit SearchHit // all of it but Session
}

// search finds the sessions that hold every word, newest match first. It reads
// them in the order they were last active, and stops once none left could hold a
// newer match than the ones it has. Ended by ctx, it answers with what it found
// and says that it didn't read everything.
func (c *call) search(ctx context.Context, q searchQuery, project event.ProjectID, limit int) (SearchSessionsResult, error) {
	out := SearchSessionsResult{Hits: []SearchHit{}}
	slots := c.s.searching.owner
	if c.c.scoped() {
		slots = c.s.searching.shared
	}
	queued := time.NewTimer(c.s.searching.wait)
	defer queued.Stop()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-queued.C:
		out.Partial = true
		return out, nil
	case <-ctx.Done():
		out.Partial = true
		return out, nil
	}
	// The time to look starts now, so a wait behind another's search takes none of it.
	ctx, cancel := context.WithTimeout(ctx, c.s.searching.limit)
	defer cancel()

	sums, err := c.s.sums.all(ctx)
	if err != nil {
		if ctx.Err() != nil {
			out.Partial = true
			return out, nil
		}
		return SearchSessionsResult{}, err
	}
	// Only what this client could open: the filter session.list applies.
	sums = slices.Clone(sums)
	c.underSharing(func() {
		sums = slices.DeleteFunc(sums, func(sum *summary) bool {
			return (project != "" && sum.meta.ProjectID != project) || !c.c.sessionMay(sum.meta.ID, grantObserve)
		})
	})
	active := func(sum *summary) int64 { return max(sum.fold.activityMs, sum.meta.CreatedAtMs) }
	slices.SortFunc(sums, func(a, b *summary) int {
		return cmp.Or(cmp.Compare(active(b), active(a)), strings.Compare(string(b.meta.ID), string(a.meta.ID)))
	})

	// A log's own bytes may be looked through only where this client is shown them
	// as they are. Otherwise which entries are passed over, or how long a search
	// takes, would tell it about what the view takes out.
	asWritten := !c.c.scoped() && c.c.seesCaptures()

	var found []searchFound
	workers := min(runtime.NumCPU(), searchWorkers)
	batch := workers * 4
	for at := 0; at < len(sums) && !out.Partial; at += batch {
		if len(found) >= limit && found[limit-1].hit.AtMs >= active(sums[at]) {
			out.More = true
			break
		}
		group := sums[at:min(at+batch, len(sums))]
		got := make([]*searchFound, len(group))
		failed := make([]error, len(group))
		var next sync.Mutex
		i := 0
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				var lower []byte
				for ctx.Err() == nil {
					next.Lock()
					n := i
					i++
					next.Unlock()
					if n >= len(group) {
						return
					}
					buf := &lower
					if !asWritten {
						buf = nil
					}
					got[n], failed[n] = c.searchSession(ctx, group[n], q, buf)
				}
			})
		}
		wg.Wait()
		out.Partial = ctx.Err() != nil
		for n, f := range got {
			if failed[n] == nil && !out.Partial {
				c.s.searching.healed(group[n].meta.ID)
			}
			if err := failed[n]; err != nil && !skippable(err) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				// One damaged log must not hide every other session, and the answer
				// says that it isn't whole.
				if c.s.searching.firstReport(group[n].meta.ID) {
					c.s.logf("api: search of %s: %v", group[n].meta.ID, err)
				}
				out.Unread++
			}
			if f != nil {
				found = append(found, *f)
			}
		}
		slices.SortStableFunc(found, func(a, b searchFound) int { return cmp.Compare(b.hit.AtMs, a.hit.AtMs) })
	}

	// Sharing can have changed while the logs were read, so it is asked again.
	c.underSharing(func() {
		found = slices.DeleteFunc(found, func(f searchFound) bool { return !c.c.sessionMay(f.sum.meta.ID, grantObserve) })
		if len(found) > limit {
			found, out.More = found[:limit], true
		}
		for _, f := range found {
			f.hit.Session = c.sessionOf(f.sum)
			out.Hits = append(out.Hits, f.hit)
		}
	})
	return out, nil
}

// searchMatch is one entry that holds some of the words.
type searchMatch struct {
	words uint32 // a bit per word of the query
	seq   uint64
	atMs  int64
	id    event.ItemID
	kind  event.Kind
}

func (m searchMatch) better(than searchMatch) bool {
	a, b := popcount(m.words), popcount(than.words)
	return a > b || a == b && m.seq > than.seq
}

func popcount(x uint32) (n int) {
	for ; x != 0; x &= x - 1 {
		n++
	}
	return n
}

// searchSession is a session's hit, or nil if it doesn't hold every word. The
// words may be in different entries, or in its name. lower is a buffer for looking
// through the log's bytes before decoding them, or nil where that isn't allowed.
func (c *call) searchSession(ctx context.Context, sum *summary, q searchQuery, lower *[]byte) (*searchFound, error) {
	if c.s.searching.reading != nil {
		c.s.searching.reading(sum.meta.ID)
	}
	// By item, as a later entry of an item replaces the earlier one: what it no
	// longer says is not found. Only the words are kept, not the text.
	matches := map[event.ItemID]searchMatch{}
	_, _, err := c.s.cfg.Sessions.Scan(ctx, sum.meta.ID, sessionlog.Cursor{}, func(l sessionlog.Line) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		delete(matches, l.ID)
		if !searchedKinds[l.Kind] {
			return nil
		}
		// Decoding an entry costs far more than looking for the words in its bytes,
		// and most hold none.
		if lower != nil {
			if raw := l.Item(); raw != nil && !q.mayBeIn(raw, lower) {
				return nil
			}
		}
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", sessionlog.ErrCorrupt, l.Seq, err)
		}
		e = c.c.shown(e)
		words := q.wordsIn(strings.ToLower(searchText(e.Item)))
		if words == 0 {
			return nil
		}
		// One too big for session.read is shown as a notice saying only that.
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if len(data) <= readBudget {
			// The kind is that of what is shown, never of an entry kept from this client.
			matches[l.ID] = searchMatch{words: words, seq: l.Seq, atMs: l.EmittedAtMs, id: l.ID, kind: e.Item.Kind()}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// The name a person gave is matched, and not a title made from the first
	// prompt: that is an excerpt of an entry, which is searched as it is shown.
	held := q.wordsIn(strings.ToLower(c.sessionOf(sum).Name))
	var best searchMatch
	for _, m := range matches {
		held |= m.words
		if m.better(best) {
			best = m
		}
	}
	if held != q.all() {
		return nil, nil
	}
	f := &searchFound{sum: sum, hit: SearchHit{AtMs: best.atMs, Seq: best.seq, ItemID: best.id, Kind: best.kind}}
	if best.words == 0 {
		// Found by its name alone.
		f.hit.AtMs = max(sum.fold.activityMs, sum.meta.CreatedAtMs)
		return f, nil
	}
	// The one entry to show is read again.
	err = c.s.cfg.Sessions.Walk(ctx, sum.meta.ID, best.seq, func(l sessionlog.Line) error {
		if l.Seq == best.seq {
			e, err := l.Entry()
			if err != nil {
				return fmt.Errorf("%w: seq %d: %v", sessionlog.ErrCorrupt, l.Seq, err)
			}
			f.hit.Before, f.hit.Line, f.hit.After = q.excerpt(searchText(c.c.shown(e).Item))
		}
		return errReadFull
	})
	if err != nil && !errors.Is(err, errReadFull) {
		return nil, err
	}
	return f, nil
}

// searchedKinds are the entries a transcript shows. A kind not named here is never
// searched: model_output and context_prefix hold what no client is shown as it is.
var searchedKinds = map[event.Kind]bool{
	event.KindUserMessage: true, event.KindAssistantMessage: true, event.KindReasoning: true,
	event.KindToolCall: true, event.KindDiff: true, event.KindApprovalRequest: true,
	event.KindPeerMessage: true, event.KindTodo: true, event.KindResult: true,
	event.KindNotice: true, event.KindDocumentCheck: true,
}

// searchedQuietNotices are notices whose words aren't searched: those a
// transcript doesn't show, and those that stand in for an entry a client may not
// have. A hit on a stand-in would name the kind of the entry it hides.
var searchedQuietNotices = map[string]bool{
	loop.NoticeTurnStarted: true, loop.NoticeTurnCompleted: true, loop.NoticeInterrupt: true,
	loop.NoticeCancelled: true, loop.NoticeResumed: true,
	noticeSharingOmitted: true, noticeSharingWithheld: true, NoticeCaptureLeftOut: true, NoticeEntryTooBig: true,
}

// searchText is what of an item a transcript shows as text, a line to each part.
func searchText(item event.Item) string {
	var parts []string
	add := func(s ...string) {
		for _, x := range s {
			if x != "" {
				parts = append(parts, x)
			}
		}
	}
	content := func(in []event.Part) {
		for _, p := range in {
			if p.Artifact != nil {
				add(p.Artifact.Name)
			} else {
				add(p.Text)
			}
		}
	}
	switch b := item.Body.(type) {
	case event.UserMessage:
		if b.Source != event.SourceSystem { // context omni adds, which isn't shown
			content(b.Content)
		}
	case event.AssistantMessage:
		content(b.Content)
	case event.PeerMessage:
		jsonStrings(b.Body, add)
	case event.Reasoning:
		add(b.Summary)
	case event.ToolCall:
		add(b.Title)
		for _, l := range b.Locations {
			add(l.Path)
		}
		jsonStrings(b.RawInput, add)
		jsonStrings(b.RawOutput, add)
	case event.Diff:
		for _, f := range b.Changes {
			add(f.Path, f.Patch)
		}
	case event.ApprovalRequest:
		add(b.Title, b.Justification)
	case event.Todo:
		for _, s := range b.Steps {
			add(s.Text)
		}
	case event.Result:
		add(b.Summary)
	case event.Notice:
		if !searchedQuietNotices[b.Code] {
			add(b.Text)
		}
	case event.DocumentCheck:
		for _, f := range b.Files {
			add(f.Path)
		}
	}
	return strings.Join(parts, "\n")
}

// jsonStrings gives add every string in raw, in order, and none of its field names.
func jsonStrings(raw json.RawMessage, add func(...string)) {
	if len(raw) == 0 {
		return
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			add(v)
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				walk(v[k])
			}
		}
	}
	walk(v)
}

type searchQuery struct {
	words []string // lower case, each once
	// quick is a part of each word that a log's bytes hold when the text holds the
	// word, to pass over a line without decoding it. Nil if a word has no such part.
	quick [][]byte
	// wide says a part isn't plain ASCII letters and digits, which makes the quick
	// look fold every letter and keep any line with an escape that could hide it.
	wide bool
}

func searchQueryOf(query string) (searchQuery, error) {
	var q searchQuery
	if len(query) > searchMaxQuery {
		return q, invalidParams("query is over %d bytes", searchMaxQuery)
	}
	for _, w := range strings.Fields(strings.ToLower(event.Clean(query))) {
		// A lone letter or sign is in nearly every entry, so it narrows nothing. A
		// lone character of another script can be a whole word.
		if len(w) > 1 && !slices.Contains(q.words, w) {
			q.words = append(q.words, w)
		}
	}
	switch {
	case len(q.words) == 0:
		return q, invalidParams("query has no words of 2 characters or more")
	case len(q.words) > searchMaxWords:
		return q, invalidParams("query has over %d words", searchMaxWords)
	}
	for _, w := range q.words {
		// ASCII letters and digits are written as they are, in either case.
		runs := strings.FieldsFunc(w, func(r rune) bool { return r >= utf8.RuneSelf || !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		longest := ""
		for _, r := range runs {
			if len(r) > len(longest) {
				longest = r
			}
		}
		if longest == "" {
			// A quote or a backslash is always written escaped.
			if strings.ContainsAny(w, `"\`) {
				q.quick = nil
				break
			}
			longest, q.wide = w, true
		}
		q.quick = append(q.quick, []byte(longest))
	}
	return q, nil
}

func (q searchQuery) all() uint32 { return 1<<len(q.words) - 1 }

// mayBeIn reports whether a line could hold any of the words. lower is a buffer
// kept between calls.
func (q searchQuery) mayBeIn(raw []byte, lower *[]byte) bool {
	if q.quick == nil {
		return true
	}
	var b []byte
	if q.wide {
		if bytes.Contains(raw, []byte(`\u`)) || bytes.Contains(raw, []byte(`\/`)) {
			return true
		}
		b = bytes.ToLower(raw)
	} else {
		if foldsToASCII(raw) || escapesLetter(raw) {
			return true
		}
		b = append((*lower)[:0], raw...)
		for i, ch := range b {
			if 'A' <= ch && ch <= 'Z' {
				b[i] = ch + 'a' - 'A'
			}
		}
		*lower = b
	}
	return slices.ContainsFunc(q.quick, func(w []byte) bool { return bytes.Contains(b, w) })
}

// foldsToASCII says raw holds one of the two letters outside ASCII whose lower
// case is in it: the dotted capital I and the Kelvin sign.
func foldsToASCII(raw []byte) bool {
	return bytes.Contains(raw, []byte("\u0130")) || bytes.Contains(raw, []byte("\u212a"))
}

// escapesLetter says raw writes an ASCII letter or digit as a JSON escape.
func escapesLetter(raw []byte) bool {
	for {
		i := bytes.Index(raw, []byte(`\u00`))
		if i < 0 || i+6 > len(raw) {
			return false
		}
		n, err := strconv.ParseUint(string(raw[i+4:i+6]), 16, 8)
		if r := rune(n); err == nil && r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return true
		}
		raw = raw[i+4:]
	}
}

// wordsIn says which words are in text, which is lower case.
func (q searchQuery) wordsIn(text string) (words uint32) {
	for i, w := range q.words {
		if strings.Contains(text, w) {
			words |= 1 << i
		}
	}
	return words
}

// excerpt is the line of text that holds most of the words, with the lines around
// it.
func (q searchQuery) excerpt(text string) (before, line, after string) {
	var lines []string
	for l := range strings.SplitSeq(text, "\n") {
		if l = strings.Join(strings.Fields(event.Clean(l)), " "); l != "" {
			lines = append(lines, l)
		}
	}
	best, most := -1, 0
	for i, l := range lines {
		if n := popcount(q.wordsIn(strings.ToLower(l))); n > most {
			best, most = i, n
		}
	}
	if best < 0 {
		return "", "", ""
	}
	if best > 0 {
		before = event.Excerpt(lines[best-1], searchNearRunes)
	}
	if best+1 < len(lines) {
		after = event.Excerpt(lines[best+1], searchNearRunes)
	}
	return before, q.cut(lines[best]), after
}

// cut is a long line around its first word of the query.
func (q searchQuery) cut(line string) string {
	runes := []rune(line)
	if len(runes) <= searchLineRunes {
		return line
	}
	lower := strings.ToLower(line)
	first := -1
	for _, w := range q.words {
		if i := strings.Index(lower, w); i >= 0 && (first < 0 || i < first) {
			first = i
		}
	}
	// Lowering maps a rune to a rune, so a count of runes holds in both.
	at := utf8.RuneCountInString(lower[:max(first, 0)])
	from := max(min(at-searchLineRunes/4, len(runes)-searchLineRunes), 0)
	out := string(runes[from : from+searchLineRunes])
	if from > 0 {
		out = "…" + out
	}
	if from+searchLineRunes < len(runes) {
		out += "…"
	}
	return out
}
