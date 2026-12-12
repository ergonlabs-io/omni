package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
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

const (
	searchDefaultHits = 20
	searchMaxHits     = 100
	searchMaxQuery    = 500 // bytes
	searchMaxWords    = 16
	searchWorkers     = 4
	searchLineRunes   = 160 // of the matching line
	searchNearRunes   = 80  // of the line before and after it
)

func (c *call) sessionSearch(p SearchSessionsParams) (SearchSessionsResult, error) {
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
	// A scoped client's call runs whole before a change to sharing, or after it, so
	// it can't be put off. The owner's can, and then holds up none of its other calls.
	if c.c.scoped() {
		return c.search(c.ctx, q, p.ProjectID, limit)
	}
	c.later = func() (any, error) { return c.search(c.ctx, q, p.ProjectID, limit) }
	return SearchSessionsResult{}, nil
}

// search finds the sessions that hold every word, newest match first. It reads
// them in the order they were last active, and stops once none left could hold a
// newer match than the ones it has.
func (c *call) search(ctx context.Context, q searchQuery, project event.ProjectID, limit int) (SearchSessionsResult, error) {
	sums, err := c.s.sums.all(ctx)
	if err != nil {
		return SearchSessionsResult{}, err
	}
	// Only what this client could open: the filter session.list applies.
	sums = slices.DeleteFunc(slices.Clone(sums), func(sum *summary) bool {
		return (project != "" && sum.meta.ProjectID != project) || !c.c.sessionMay(sum.meta.ID, grantObserve)
	})
	active := func(sum *summary) int64 { return max(sum.fold.activityMs, sum.meta.CreatedAtMs) }
	slices.SortFunc(sums, func(a, b *summary) int {
		return cmp.Or(cmp.Compare(active(b), active(a)), strings.Compare(string(b.meta.ID), string(a.meta.ID)))
	})

	out := SearchSessionsResult{Hits: []SearchHit{}}
	workers := min(runtime.NumCPU(), searchWorkers)
	batch := workers * 4
	for at := 0; at < len(sums); at += batch {
		if len(out.Hits) >= limit && out.Hits[limit-1].AtMs >= active(sums[at]) {
			out.More = true
			break
		}
		group := sums[at:min(at+batch, len(sums))]
		found := make([]*SearchHit, len(group))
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
					found[n], failed[n] = c.searchSession(ctx, group[n], q, &lower)
				}
			})
		}
		wg.Wait()
		if err := ctx.Err(); err != nil {
			return SearchSessionsResult{}, err
		}
		for n, hit := range found {
			if err := failed[n]; err != nil && !skippable(err) {
				// One damaged log must not hide every other session, and the answer
				// says that it isn't whole.
				c.s.logf("api: search of %s: %v", group[n].meta.ID, err)
				out.Unread++
			}
			if hit != nil {
				out.Hits = append(out.Hits, *hit)
			}
		}
		slices.SortStableFunc(out.Hits, func(a, b SearchHit) int { return cmp.Compare(b.AtMs, a.AtMs) })
	}
	if len(out.Hits) > limit {
		out.Hits, out.More = out.Hits[:limit], true
	}
	return out, nil
}

// searchMatch is one entry that holds some of the words.
type searchMatch struct {
	words               uint32 // a bit per word of the query
	seq                 uint64
	atMs                int64
	id                  event.ItemID
	kind                event.Kind
	before, line, after string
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
// words may be in different entries, or in its name.
func (c *call) searchSession(ctx context.Context, sum *summary, q searchQuery, lower *[]byte) (*SearchHit, error) {
	// By item, as a later entry of an item replaces the earlier one: what it no
	// longer says is not found.
	matches := map[event.ItemID]searchMatch{}
	_, _, err := c.s.cfg.Sessions.Scan(ctx, sum.meta.ID, sessionlog.Cursor{}, func(l sessionlog.Line) error {
		delete(matches, l.ID)
		if !searchedKinds[l.Kind] {
			return nil
		}
		// Decoding and filtering an entry costs far more than looking for the words
		// in its bytes, and most hold none.
		if raw := l.Item(); raw != nil && !q.mayBeIn(raw, lower) {
			return nil
		}
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", sessionlog.ErrCorrupt, l.Seq, err)
		}
		text := searchText(c.c.shown(e).Item)
		if m, ok := q.match(text); ok {
			m.seq, m.atMs, m.id, m.kind = l.Seq, l.EmittedAtMs, l.ID, l.Kind
			matches[l.ID] = m
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// The name a person gave is matched, and not a title made from the first
	// prompt: that is an excerpt of an entry, which is searched as it is shown.
	session := c.sessionOf(sum)
	held := q.wordsIn(strings.ToLower(session.Name))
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
	hit := &SearchHit{Session: session, AtMs: best.atMs, Seq: best.seq, ItemID: best.id, Kind: best.kind, Before: best.before, Line: best.line, After: best.after}
	if session.Title.Source == TitlePrompt && !c.c.seesCaptures() {
		session.Title.Text = event.ScrubURLs(session.Title.Text)
		hit.Session = session
	}
	if best.words == 0 {
		// Found by its name alone.
		hit.AtMs = max(sum.fold.activityMs, sum.meta.CreatedAtMs)
	}
	return hit, nil
}

// searchedKinds are the entries a transcript shows. A kind not named here is never
// searched: model_output and context_prefix hold what no client is shown as it is.
var searchedKinds = map[event.Kind]bool{
	event.KindUserMessage: true, event.KindAssistantMessage: true, event.KindReasoning: true,
	event.KindToolCall: true, event.KindDiff: true, event.KindApprovalRequest: true,
	event.KindPeerMessage: true, event.KindTodo: true, event.KindResult: true,
	event.KindNotice: true, event.KindDocumentCheck: true,
}

// searchedQuietNotices are notices a transcript doesn't show.
var searchedQuietNotices = map[string]bool{
	loop.NoticeTurnStarted: true, loop.NoticeTurnCompleted: true, loop.NoticeInterrupt: true,
	loop.NoticeCancelled: true, loop.NoticeResumed: true,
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
		if !slices.Contains(q.words, w) {
			q.words = append(q.words, w)
		}
	}
	switch {
	case len(q.words) == 0:
		return q, invalidParams("query has no words")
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

// wordsIn says which words are in text, which is lower case.
func (q searchQuery) wordsIn(text string) (words uint32) {
	for i, w := range q.words {
		if strings.Contains(text, w) {
			words |= 1 << i
		}
	}
	return words
}

// match says which words text holds, and shows the line that holds most of them
// with the lines around it.
func (q searchQuery) match(text string) (searchMatch, bool) {
	m := searchMatch{words: q.wordsIn(strings.ToLower(text))}
	if m.words == 0 {
		return m, false
	}
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.Join(strings.Fields(event.Clean(line)), " "); line != "" {
			lines = append(lines, line)
		}
	}
	best, most := -1, 0
	for i, line := range lines {
		if n := popcount(q.wordsIn(strings.ToLower(line))); n > most {
			best, most = i, n
		}
	}
	if best < 0 {
		return m, false // what held a word was taken out by cleaning it
	}
	m.line = q.cut(lines[best])
	if best > 0 {
		m.before = event.Excerpt(lines[best-1], searchNearRunes)
	}
	if best+1 < len(lines) {
		m.after = event.Excerpt(lines[best+1], searchNearRunes)
	}
	return m, true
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
