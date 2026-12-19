package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// Compaction shrinks what a session sends, and nothing else. The log keeps every
// item, and a compaction is one more: the projection reads it and sends a summary
// in place of the span it names. Until that item is on the log nothing has
// happened, so a crash at any point leaves a session that is simply bigger than it
// wanted to be. See compact.

const (
	// softContext is the share of the window below which compaction isn't worth
	// thinking about. Limits.CompactAtPercent is where it can't wait.
	softContext = 0.6

	// bytesPerToken turns a request's size into tokens, for what no usage reports:
	// the next request, or a backend that reports nothing.
	bytesPerToken = 4

	// What a token costs, against an uncached input token. Only the proportions
	// matter. A provider that charges nothing extra to write its cache is at 1.
	cachedRead      = 0.1
	cacheWrite      = 1.25
	outputToken     = 5.0
	expectedSummary = 3000 // tokens

	// A summary shorter than minSummary has lost the session, and one longer than
	// maxSummary isn't a summary. Both are bytes.
	minSummary   = 200
	maxSummary   = 64 << 10
	summaryTries = 3
	summaryCall  = ":compaction:" // in the ID of a model call that asks for one

	// maxKeptBytes is how much of what users said stays word for word, newest
	// first. It is about 20k tokens.
	maxKeptBytes = 80 << 10

	// stallRun tries in a row, with fewer than stallSteps responses between them,
	// mean compaction isn't getting anywhere.
	stallRun   = 3
	stallSteps = 3

	// compactionShrink is the most a compaction can leave, as a share of what it
	// replaced, and still count as one.
	compactionShrink = 0.9
)

// pressure is what deciding to compact takes, in tokens.
type pressure struct {
	used, after, reply, window int64
	hard                       float64 // the share of the window where it can't wait
	warm                       bool    // the cache still holds this context
	write                      float64 // what a cache write costs here
	ahead                      int64   // requests the session is likely to send yet
}

// due says whether to compact now, by what it would cost. Past the hard limit
// there's no choice. Below that it is a bet: the summary and the cache for the
// smaller context cost something now, and every later request is cheaper by the
// cached read of what went. A warm cache means the big context costs little to
// keep and writing the new one is all extra. A cold one has to be rebuilt to go on
// at all, so compacting gets back what that write would have cost, and the same
// context needs far fewer requests ahead to be worth replacing.
func (p pressure) due() bool {
	used, after, window := float64(p.used), float64(p.after), float64(p.window)
	switch {
	case used+float64(p.reply) >= p.hard*window:
		return true
	case used < softContext*window || after >= used:
		return false
	}
	cost := outputToken*expectedSummary + p.write*after
	if !p.warm {
		cost += (1 - p.write) * used
	}
	return cost <= float64(p.ahead)*cachedRead*(used-after)
}

// requestsAhead guesses how many more requests the session will send: at least
// what a turn has taken on average, or as many again as this one has so far.
func requestsAhead(entries []event.Entry, turn event.TurnID) int64 {
	var turns, responses, here int64
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.Notice:
			if b.Code == NoticeTurnStarted {
				turns++
			}
		case event.ModelOutput:
			if len(b.Items) > 0 {
				responses++
				if e.TurnID == turn {
					here++
				}
			}
		}
	}
	return max(1, responses/max(1, turns), here)
}

// compactWhy is what brought on a compaction, which is what decides if it goes ahead.
type compactWhy int

const (
	compactIfDue     compactWhy = iota // only if it is worth what it costs
	compactOverflow                    // the model has refused what the session has
	compactRequested                   // someone asked: see answerRequest
)

// compact replaces the log up to now with a summary, if why calls for it. It reports
// whether it did. Failing is never the end of a turn: the session goes on as it was
// and the provider says if it can't.
func (s *Session) compact(ctx context.Context, turn event.TurnID, why compactWhy) bool {
	entries, err := s.cfg.Log.Read(s.logCtx, 0, 0)
	if err != nil {
		_ = s.fail(fmt.Errorf("loop: read the log: %w", err))
		return false
	}
	tries, stopped := compactionStreak(entries, turn)
	through := lastWork(entries)
	requested := why == compactRequested
	if through == 0 && requested {
		_, _ = s.notify(turn, "info", NoticeCompactionSkipped, "nothing to compact")
	}
	if (stopped && !requested) || through == 0 {
		return false
	}
	used := contextUsed(entries)
	c := event.Compaction{
		Summarises:   event.SeqRange{From: 1, To: through},
		Keep:         keepers(entries, through),
		PrefixEpoch:  epochOf(entries) + 1,
		Model:        s.model,
		TokensBefore: used,
		Requested:    requested,
		Summary:      strings.Repeat("x", expectedSummary*bytesPerToken),
	}
	warm := s.warm(entries)
	if why == compactIfDue {
		after, err := sizeAfter(entries, c)
		if err != nil {
			return false // the step will say what is wrong with this log
		}
		if !s.pressure(entries, turn, used, after, warm).due() {
			return false
		}
	}
	// The breaker is for a loop nobody asked for. A request still counts as a try, as
	// it leaves a compaction or a notice like any other.
	if tries >= stallRun && !requested {
		text := fmt.Sprintf("stopped compacting for this turn: %d tries in a row gained nothing", tries)
		_, _ = s.notify(turn, "error", NoticeCompactionStopped, text)
		return false
	}

	var failed error
	for _, cut := range cuts(entries, through) {
		c.Summarises.To = cut
		c.Keep = keepers(entries, cut)
		var summary string
		summary, failed = s.summaryOf(ctx, turn, entries, cut, !warm)
		if ctx.Err() != nil || s.failure() != nil {
			return false
		}
		var failure *provider.Error
		if errors.As(failed, &failure) && failure.Kind == provider.KindContextOverflow {
			continue // a shorter stretch is a request that has fitted before
		}
		if failed == nil {
			c.Summary = summary
			if failed = s.install(turn, entries, c); failed == nil {
				return true
			}
		}
		break
	}
	if s.failure() == nil {
		_, _ = s.notify(turn, "warn", NoticeCompactionFailed, fmt.Sprintf("could not compact: %v", failed))
	}
	return false
}

// CompactionAnswer is what became of a request to compact. With Failed and Compaction
// both empty there was nothing to do.
type CompactionAnswer struct {
	Compaction *event.Compaction
	Failed     string
}

// AnswerToCompaction reports whether an entry settles the requests before it. Any
// outcome does, whichever path reached it: a compaction the session had to do anyway
// has done what was asked, and one that has just failed isn't tried again straight
// away. So two requests at once, or one landing during a compaction, get one answer.
func AnswerToCompaction(e event.Entry) (CompactionAnswer, bool) {
	switch b := e.Item.Body.(type) {
	case event.Compaction:
		return CompactionAnswer{Compaction: &b}, true
	case event.Notice:
		switch b.Code {
		case NoticeCompactionSkipped:
			return CompactionAnswer{}, true
		case NoticeCompactionFailed:
			return CompactionAnswer{Failed: b.Text}, true
		case NoticeCancelled:
			return CompactionAnswer{Failed: "the session ended before it could compact"}, true
		}
	}
	return CompactionAnswer{}, false
}

// CompactionWanted reports whether the log holds a request nothing has answered. A
// fork doesn't inherit one: it was asked of the session it came from.
func CompactionWanted(entries []event.Entry) bool {
	for _, e := range slices.Backward(entries) {
		if _, answered := AnswerToCompaction(e); answered {
			return false
		}
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeCompactionRequested:
				return true
			case NoticeForked:
				return false
			}
		}
	}
	return false
}

// answerRequest compacts if someone has asked, and reports whether they had. It is
// called where nothing is in flight, so a request waits for a step to end and stops
// nothing. It takes the place of the check that would have run here.
func (s *Session) answerRequest(ctx context.Context, turn event.TurnID) bool {
	entries, err := s.cfg.Log.Read(s.logCtx, 0, 0)
	if err != nil {
		_ = s.fail(fmt.Errorf("loop: read the log: %w", err))
		return false
	}
	if !CompactionWanted(entries) {
		return false
	}
	// A person is waiting on this, whatever the turn around it is for.
	defer func(p capacity.Priority) { s.priority = p }(s.priority)
	s.priority = capacity.Active
	if err := s.admitted(ctx); err != nil {
		_, _ = s.notify(turn, "warn", NoticeCompactionFailed, fmt.Sprintf("could not compact: %v", err))
		return true
	}
	s.compact(ctx, turn, compactRequested)
	// A daemon going down leaves the request for the next one to answer.
	if ctx.Err() != nil && s.failure() == nil && !s.stopping() {
		_, _ = s.notify(turn, "warn", NoticeCompactionFailed, "could not compact: interrupted")
	}
	return true
}

// compactIdle answers a request between turns. It starts no turn and sends no user
// message, but it can be interrupted like one. seq is the end of the log as read.
func (s *Session) compactIdle(ctx context.Context, seq uint64) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.turn = &activeTurn{seq: seq, cancel: cancel}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.turn = nil
		s.mu.Unlock()
	}()
	s.answerRequest(ctx, "")
	return s.failure()
}

func (s *Session) pressure(entries []event.Entry, turn event.TurnID, used, after int64, warm bool) pressure {
	write := 1.0
	if provider.MessagesShaped(s.family) {
		write = cacheWrite
	}
	return pressure{
		used:   used,
		after:  after,
		reply:  int64(s.lim.MaxTokens),
		window: s.lim.ContextWindow,
		hard:   float64(s.lim.CompactAtPercent) / 100,
		warm:   warm,
		write:  write,
		ahead:  requestsAhead(entries, turn),
	}
}

// warm reports whether the provider should still hold this session's context, going
// by when it was last sent. It is an estimate: a provider gives no way to ask.
func (s *Session) warm(entries []event.Entry) bool {
	for _, e := range slices.Backward(entries) {
		if _, ok := e.Item.Body.(event.ModelCall); ok {
			return s.cfg.Now().Sub(time.UnixMilli(e.EmittedAtMs)) < s.lim.CacheTTL
		}
	}
	return false
}

// summaryOf asks the session's own model for a summary. Its model and its prefix are
// why this is cheap, as the request is what the cache already holds. A response goes
// nowhere until it is whole and checked, and a bad one is asked for again, not
// installed.
func (s *Session) summaryOf(ctx context.Context, turn event.TurnID, entries []event.Entry, through uint64, cold bool) (string, error) {
	// A warm cache holds the images and captures the last request showed, so the
	// summary request shows them too, or it would match the cache only up to the
	// first. A cold one holds nothing worth matching.
	var seen shown
	var p project.Policy
	if !cold {
		p.Images, p.Captures = s.loaders(&seen)
	}
	req, err := project.Summarise(entries, through, cold, p)
	if err != nil {
		return "", err
	}
	ref, err := s.cfg.Requests.PutRequest(req.Thread, req.Body)
	if err == nil {
		err = s.cfg.Requests.Sync(ref)
	}
	if err == nil {
		err = s.outlived(seen)
	}
	if err != nil {
		return "", s.fail(fmt.Errorf("loop: store request: %w", err))
	}
	began := time.Now()
	for attempt := 1; ; attempt++ {
		if err := s.stillAdmitted(ctx); err != nil {
			return "", err
		}
		slot, err := s.take(ctx, turn)
		if err != nil {
			return "", err
		}
		began = began.Add(slot.Queued())
		id := event.ItemID("call:" + string(turn) + summaryCall + randomID())
		record := req.ModelCall(ref)
		record.QueueMs = slot.Queued().Milliseconds()
		if _, err := s.add(turn, id, record); err != nil {
			slot.Release()
			return "", err
		}
		res, err := s.attempt(ctx, turn, 0, attempt, req, slot)
		if logErr := s.settle(ctx, turn, id, record, res, err); logErr != nil {
			return "", logErr
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err == nil {
			summary, why := usable(res)
			if why == nil {
				return summary, nil
			}
			if attempt >= summaryTries {
				return "", why
			}
			continue
		}
		var failure *provider.Error
		errors.As(err, &failure)
		wait, retry := s.retryWait(failure, attempt, began)
		if !retry {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(wait):
		}
	}
}

// usable checks that a response is a summary, since one that becomes the session's
// memory can't be taken back. A call or a cut-off answer is the model not having
// done what it was asked.
func usable(res *response) (string, error) {
	summary := strings.TrimSpace(res.text.String())
	switch {
	case len(res.done.ToolCalls) > 0:
		return "", errors.New("the summary asked for a tool")
	case res.done.StopReason != provider.StopEnd:
		return "", errors.New("the summary stopped early: " + res.done.StopReason)
	case len(summary) < minSummary:
		return "", fmt.Errorf("the summary is too short to trust, at %d bytes", len(summary))
	case len(summary) > maxSummary:
		return "", fmt.Errorf("the summary is too long, at %d bytes", len(summary))
	}
	return summary, nil
}

// install puts a finished compaction on the log. The steps are in the order a crash
// can leave them. A prefix moved on without a compaction changes no bytes. Segments
// with no item are overwritten by the next try. The pointer is logged last and the
// next turn writes one if it is missing, as a run's start does.
func (s *Session) install(turn event.TurnID, entries []event.Entry, c event.Compaction) error {
	after, err := sizeAfter(entries, c)
	if err != nil {
		return err
	}
	if float64(after) >= compactionShrink*float64(c.TokensBefore) {
		return fmt.Errorf("the context would only go from %d to %d tokens", c.TokensBefore, after)
	}
	c.TokensAfter = after

	moved, ok, err := project.Advance(entries)
	if err != nil {
		return err
	}
	if ok {
		if _, err := s.add(turn, moved.ID, moved.Body); err != nil {
			return err
		}
	}
	id := event.ItemID(fmt.Sprintf("compaction:%d", c.PrefixEpoch))
	if _, err := s.add(turn, id, c); err != nil {
		return err
	}
	return s.pointToOriginals(s.logCtx, turn)
}

// sizeAfter is the tokens of the session's next request if c were on the log.
func sizeAfter(entries []event.Entry, c event.Compaction) (int64, error) {
	item := event.Item{ID: "compaction:next", Version: event.Version, Body: c}
	last := event.Entry{Seq: lastSeq(entries) + 1, Item: item}
	req, err := project.Project(append(slices.Clip(entries), last), project.Policy{Version: project.CompactsAt(entries)})
	if err != nil {
		return 0, err
	}
	return int64(len(req.Body) / bytesPerToken), nil
}

// contextUsed is how big the session's next request is, in tokens: what the last one
// was reported as, or what this one measures, whichever is more. The second can only
// matter when the last was small or nothing reports, and tool results since then
// count. A report from before the last compaction says nothing, and neither does
// one for a summary, which may not have been sent the whole context.
func contextUsed(entries []event.Entry) int64 {
	var reported int64
scan:
	for _, e := range slices.Backward(entries) {
		switch b := e.Item.Body.(type) {
		case event.Compaction:
			break scan
		case event.Usage:
			if b.Context != nil && b.Context.Used != nil && !strings.Contains(string(e.Item.ID), summaryCall) {
				reported = *b.Context.Used
				break scan
			}
		}
	}
	req, err := project.Project(entries, project.Policy{})
	if errors.Is(err, project.ErrInvalid) {
		// Between turns a log ends in an answer, and no request does.
		next := event.Item{ID: "input:next", Version: event.Version, Body: event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: "next"}}, Source: event.SourceHuman}}
		last := event.Entry{Seq: lastSeq(entries) + 1, Item: next}
		req, err = project.Project(append(slices.Clip(entries), last), project.Policy{})
	}
	if err != nil {
		return reported
	}
	return max(reported, int64(len(req.Body)/bytesPerToken))
}

// lastWork is the end of what a compaction can cover: the last thing a model said or
// a tool did. Whatever follows it is input the model hasn't seen, and it stays live,
// so it reaches the model as what it is. Zero means nothing has happened since the
// last compaction. A response still being written has nothing in its slot, and one
// that was filled has an entry later than anything before it.
func lastWork(entries []event.Entry) uint64 {
	for _, e := range slices.Backward(entries) {
		switch b := e.Item.Body.(type) {
		case event.Compaction:
			return 0
		case event.ToolCall:
			return e.Seq
		case event.ModelOutput:
			if len(b.Items) > 0 {
				return e.Seq
			}
		}
	}
	return 0
}

// cuts is where to try ending a compaction, starting from through. The later ones
// are for a session the model refuses even to read: each ends just before a response,
// so that its request is one that has been sent before and has fitted. They never
// reach back past the last compaction, as that would summarise without its summary.
func cuts(entries []event.Entry, through uint64) []uint64 {
	var floor uint64
	starts := map[event.ItemID]uint64{}
	var steps []uint64
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.Compaction:
			floor = e.Seq
			steps = nil
			clear(starts)
		case event.ModelOutput:
			if _, seen := starts[e.Item.ID]; !seen {
				starts[e.Item.ID] = e.Seq
			}
			if len(b.Items) > 0 && starts[e.Item.ID]-1 > floor {
				steps = append(steps, starts[e.Item.ID]-1)
			}
		}
	}
	out := []uint64{through}
	for _, part := range []int{2, 4} {
		if len(steps) >= part && steps[len(steps)/part] < out[len(out)-1] {
			out = append(out, steps[len(steps)/part])
		}
	}
	return out
}

// keptReverts is how many put backs a compaction keeps word for word.
const keptReverts = 5

// keptRevertBytes is how much of the put backs before the newest a compaction keeps.
const keptRevertBytes = 16 << 10

// keepers picks what stays word for word in a span: the latest of the context blocks,
// the latest few put backs (the person chose them, and a summary could blur that), and of each grant, folder, network and git-write, since they say how things stand now and nothing would restate
// them, the current todo list, and what users have said, newest first and whole,
// up to maxKeptBytes. The newest always stays, however long.
func keepers(entries []event.Entry, through uint64) []uint64 {
	var keep []uint64
	blocks := map[string]bool{}
	grants := map[string]bool{}
	todo := false
	reverts, revertsLeft := 0, keptRevertBytes
	left := maxKeptBytes
	for _, e := range slices.Backward(entries) {
		if e.Seq > through {
			continue
		}
		switch b := e.Item.Body.(type) {
		case event.FolderGrant:
			if !grants[b.Path] {
				grants[b.Path] = true
				keep = append(keep, e.Seq)
			}
		case event.NetworkGrant, event.GitWriteGrant:
			if kind := string(b.ItemKind()); !grants[kind] {
				grants[kind] = true
				keep = append(keep, e.Seq)
			}
		case event.Todo:
			// A list cleared since has nothing to carry, and hides the ones before it.
			if !todo && len(b.Steps) > 0 {
				keep = append(keep, e.Seq)
			}
			todo = true
		case event.UserMessage:
			if b.Source == event.SourceSystem {
				id := string(e.Item.ID)
				// Each put back stays, to a few: an earlier one is as much the person's
				// choice as the latest, and the summary still says its work was done.
				// A file can be called anything, so a note can be long: past the
				// newest, they share a budget of their own, apart from what users
				// said, so the newest of those still always stays.
				if strings.HasPrefix(id, revertItem) {
					size := 0
					for _, p := range b.Content {
						size += len(p.Text)
					}
					switch {
					case reverts == 0:
						reverts++
						keep = append(keep, e.Seq)
					case reverts < keptReverts && size <= revertsLeft:
						reverts++
						revertsLeft -= size
						keep = append(keep, e.Seq)
					}
					continue
				}
				for _, name := range []string{environmentItem, instructionsItem, mcpItem, skillsItem, memoryItem} {
					if strings.HasPrefix(id, name) && !blocks[name] {
						blocks[name] = true
						keep = append(keep, e.Seq)
					}
				}
				continue
			}
			// What sessions say goes into the summary, and can't push out what a
			// person said however much of it there is.
			if b.Source == event.SourcePeer {
				continue
			}
			size := 0
			for _, part := range b.Content {
				size += len(part.Text)
			}
			if left == maxKeptBytes || size <= left {
				keep = append(keep, e.Seq)
			}
			left = max(0, left-size)
		}
	}
	slices.Sort(keep)
	return keep
}

// epochOf is how many compactions a log has.
func epochOf(entries []event.Entry) int {
	epoch := 0
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.Compaction); ok {
			epoch = max(epoch, c.PrefixEpoch)
		}
	}
	return epoch
}

// compactionStreak counts the compaction tries that have got nowhere: those in a row, going
// back from the end, with too few responses after each to call it progress. A
// session told it has stalled gets a fresh count next turn, as a new message can be
// what it needed, and none at all for the rest of this one.
func compactionStreak(entries []event.Entry, turn event.TurnID) (tries int, stopped bool) {
	responses := 0
	for _, e := range slices.Backward(entries) {
		switch b := e.Item.Body.(type) {
		case event.ModelOutput:
			if len(b.Items) > 0 {
				responses++
			}
		case event.Compaction:
			if responses >= stallSteps {
				return tries, false
			}
			tries++
			responses = 0
		case event.Notice:
			switch b.Code {
			case NoticeCompactionStopped:
				return tries, e.TurnID == turn
			case NoticeCompactionFailed:
				if responses >= stallSteps {
					return tries, false
				}
				tries++
				responses = 0
			}
		}
	}
	return tries, false
}

// pointToOriginals tells the model where to read what compaction took out of its
// context. The log is the record, and neither it nor the session's own folder is
// anywhere a sandboxed tool can look, so each span is written out as a file where
// they can. Those files are the log's, rendered, and any that a new run's scratch
// doesn't have are written again. Where they are goes in the tail like any other
// fact about the world, so that a new place costs the cache nothing.
func (s *Session) pointToOriginals(ctx context.Context, turn event.TurnID) error {
	if s.cfg.OutputDir == "" {
		return nil
	}
	entries, err := s.cfg.Log.Read(ctx, 0, 0)
	if err != nil {
		return s.fail(fmt.Errorf("loop: read the log: %w", err))
	}
	paths, err := writeSegments(filepath.Join(s.cfg.OutputDir, "compacted"), entries)
	if err != nil {
		// Without them the summary still stands: the model just can't look further.
		_, err = s.notify(turn, "warn", NoticeNoOriginals, fmt.Sprintf("could not write out the compacted log: %v", err))
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	text := "The originals of what was compacted are in these files, one for each compaction, with every entry's log sequence number. Read or search them when you need a detail the summary doesn't have:\n" + strings.Join(paths, "\n")
	return s.block(turn, prior(entries, originalsItem), originalsItem, fmt.Sprint(lastSeq(entries)), text)
}

// writeSegments writes each span the log's compactions took out that isn't there
// yet, and returns all their paths.
func writeSegments(dir string, entries []event.Entry) ([]string, error) {
	var paths []string
	var from uint64 = 1
	for _, e := range entries {
		c, ok := e.Item.Body.(event.Compaction)
		if !ok || c.Summarises.To < from {
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("log-%d-%d.txt", from, c.Summarises.To))
		paths = append(paths, path)
		if _, err := os.Stat(path); err != nil {
			if err := writeSegment(path, entries, from, c.Summarises.To); err != nil {
				return nil, err
			}
		}
		from = c.Summarises.To + 1
	}
	return paths, nil
}

// writeSegment renders a span to path, which appears only once it is whole.
func writeSegment(path string, entries []event.Entry, from, to uint64) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "log-*.tmp") // 0600, as these can hold anything
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(renderSegment(entries, from, to))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// renderSegment is the span as text. An item that was updated shows its last form at
// its first place, as it does to the model. What's only there for the machinery of
// requests is left out.
func renderSegment(entries []event.Entry, from, to uint64) []byte {
	final := make(map[event.ItemID]event.Item, len(entries))
	for _, e := range entries {
		final[e.Item.ID] = e.Item
	}
	var b bytes.Buffer
	seen := map[event.ItemID]bool{}
	for _, e := range entries {
		if e.Seq < from || e.Seq > to || seen[e.Item.ID] {
			continue
		}
		seen[e.Item.ID] = true
		item := final[e.Item.ID]
		switch body := item.Body.(type) {
		case event.ModelCall, event.ModelOutput, event.Usage, event.ContextPrefix, event.MCPServer:
		case event.UserMessage:
			fmt.Fprintf(&b, "[%d] user (%s)\n%s\n\n", e.Seq, body.Source, joinText(body.Content))
		case event.AssistantMessage:
			fmt.Fprintf(&b, "[%d] assistant\n%s\n\n", e.Seq, joinText(body.Content))
		case event.ToolCall:
			fmt.Fprintf(&b, "[%d] tool %s, %s\ninput: %s\noutput: %s\n\n", e.Seq, body.Tool, body.Status, body.RawInput, body.RawOutput)
		default:
			fmt.Fprintf(&b, "[%d] %s\n\n", e.Seq, item.Text())
		}
	}
	return b.Bytes()
}

func joinText(parts []event.Part) string {
	var text []string
	for _, p := range parts {
		if p.Text != "" {
			text = append(text, p.Text)
		}
	}
	return strings.Join(text, "\n")
}
