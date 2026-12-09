package project

import (
	"cmp"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// state is a log read once. Items are updated by new entries with the same
// ID, so final holds each item's latest form, and an item keeps the place of
// its first entry.
type state struct {
	entries []event.Entry
	final   map[event.ItemID]event.Item
	calls   map[event.ToolCallID]event.ToolCall
	prefix  *event.ContextPrefix
	// maker is the model each response came from: the one the frozen prefix named when
	// the response was first logged.
	maker map[event.ItemID]string
	// compaction is the latest one that can be used, and keep is its Keep.
	compaction *event.Compaction
	keep       map[uint64]bool
	// pictures are the images going into this request, by call and place.
	pictures map[pictureKey]picture
	// captures reads a capture's text, or is nil.
	captures func(event.Capture) ([]byte, bool)
	// logged caches each response's call IDs, by item: see loggedCalls.
	logged map[event.ItemID]loggedCalls

	// What lets a state kept from one request to the next render the next one
	// without walking what a compaction replaced: the seq of each item's first
	// entry, the compaction's kept seqs in order, and two caches, of the names the
	// replaced responses' calls took (hiddenCalls) and of CallNames (names). sorted
	// is false for entries that came out of seq order, which no log has, and then
	// nothing is cached.
	first      map[event.ItemID]uint64
	keepSorted []uint64
	sorted     bool
	hiddenRun  *hiddenCalls
	names      *namesSoFar
	// lastCall is each thread's latest model call that names a prefix and isn't a
	// side request: what mismatch compares a request with.
	lastCall map[event.ThreadID]event.Entry
}

// call is a call as the model is told of it: a capture's text where the log holds
// only its reference.
func (s *state) call(name event.ToolCallID) event.ToolCall {
	c := s.calls[name]
	if c.Capture == nil {
		return c
	}
	if s.captures != nil {
		if data, ok := s.captures(*c.Capture); ok && json.Valid(data) {
			c.RawOutput = data
			return c
		}
	}
	c.RawOutput, _ = json.Marshal(CaptureGone)
	return c
}

type pictureKey struct {
	call event.ToolCallID
	n    int
}

// A request can hold this much, and no more: below the count at which Anthropic
// tightens its limit on every image, and well inside any request size.
const (
	maxRequestImages     = 20
	maxRequestImageBytes = 20 << 20
)

// pickImages chooses what a request shows, newest first, as what the model saw last
// matters most. An image that falls out reads as text from then on.
func (s *state) pickImages(r rules, frozen event.ContextPrefix, load func(event.Image) ([]byte, bool)) {
	if r.unseen == "" || load == nil || !takesImages(frozen) {
		return
	}
	s.pictures = map[pictureKey]picture{}
	limit := maxRequestImages
	if r.batchImages {
		limit = s.imageWindow(r)
	}
	seen := map[event.ItemID]bool{}
	var total int64
	slots := 0
	for e := range s.visibleBackward(r) {
		id := e.Item.ID
		if seen[id] || s.hidden(r, e) {
			continue
		}
		seen[id] = true
		key, images := imagesOf(id, s.final[id].Body)
		for n, img := range slices.Backward(images) {
			if img == (event.Image{}) {
				continue
			}
			if len(s.pictures) == limit || slots == limit || total+img.Size > maxRequestImageBytes {
				return
			}
			if r.batchImages {
				slots++ // a pure function of the log: an image that can't be had still holds its place
			}
			if data, ok := load(img); ok {
				s.pictures[pictureKey{key, n}] = picture{img.MediaType, data}
				total += int64(len(data))
			}
		}
	}
}

// imageBatch is how many of the oldest images a batched window drops at once.
const imageBatch = 10

// imageWindow is how many of the newest images a request with batchImages shows.
// Showing the newest 20, chosen again for each request, would drop the oldest one
// with every new image, and each drop changes the request at that image's place,
// so the cache would hold only what came before it. Past 20 this drops the oldest
// ten at once and holds the rest until the count passes 20 again, so the window
// moves once in ten images. It counts every image the request could show, loadable
// or not, so it depends on the log alone.
func (s *state) imageWindow(r rules) int {
	count := 0
	seen := map[event.ItemID]bool{}
	for e := range s.visible(r) {
		id := e.Item.ID
		if seen[id] || s.hidden(r, e) {
			continue
		}
		seen[id] = true
		_, images := imagesOf(id, s.final[id].Body)
		for _, img := range images {
			if img != (event.Image{}) {
				count++
			}
		}
	}
	if count <= maxRequestImages {
		return maxRequestImages
	}
	return count - imageBatch*((count-maxRequestImages+imageBatch-1)/imageBatch)
}

// imagesOf is what an item shows, by place: a message's are at the place of their
// part, with nothing at the others.
func imagesOf(id event.ItemID, body event.Body) (event.ToolCallID, []event.Image) {
	switch b := body.(type) {
	case event.ToolCall:
		if b.Status == event.ToolCompleted {
			return b.ToolCallID, b.Images
		}
	case event.UserMessage:
		images := make([]event.Image, len(b.Content))
		for i, part := range b.Content {
			if part.Image != nil {
				images[i] = *part.Image
			}
		}
		return event.ToolCallID(id), images
	}
	return "", nil
}

// userTurn is a message, with what it attached if that's going in this request.
func (s *state) userTurn(f dialect, r rules, id event.ItemID, content []event.Part, text []string) turn {
	var shown []picture
	missing := false
	for i, part := range content {
		if part.Image == nil || r.unattached == "" {
			continue
		}
		if p, ok := s.pictures[pictureKey{event.ToolCallID(id), i}]; ok {
			shown = append(shown, p)
		} else {
			missing = true
		}
	}
	if missing {
		text = append(text, r.unattached)
	}
	if len(shown) == 0 {
		return f.user(text)
	}
	return f.userShown(text, shown)
}

// result is a call's result, with what it showed if that's going in this request.
func (s *state) result(f dialect, r rules, c call, name event.ToolCallID, text string, isError bool) json.RawMessage {
	images := s.calls[name].Images
	if r.unseen == "" || isError || len(images) == 0 {
		return f.result(c, text, isError)
	}
	var shown []picture
	for n := range images {
		if p, ok := s.pictures[pictureKey{name, n}]; ok {
			shown = append(shown, p)
		}
	}
	if len(shown) < len(images) {
		text += "\n" + r.unseen
	}
	if len(shown) > 0 {
		if block, ok := f.shown(c, text, shown); ok {
			return block
		}
		if len(shown) == len(images) {
			text += "\n" + r.unseen
		}
	}
	return f.result(c, text, false)
}

func scan(entries []event.Entry) *state {
	s := newState(len(entries))
	for _, e := range entries {
		s.add(e)
	}
	return s
}

func newState(size int) *state {
	return &state{
		entries: make([]event.Entry, 0, size),
		final:   make(map[event.ItemID]event.Item, size),
		calls:   map[event.ToolCallID]event.ToolCall{},
		maker:   map[event.ItemID]string{},
		first:   make(map[event.ItemID]uint64, size),
		sorted:  true,
	}
}

// add takes the next entry. It is the whole of reading a log: everything else
// renders what it has taken.
func (s *state) add(e event.Entry) {
	if n := len(s.entries); n > 0 && e.Seq <= s.entries[n-1].Seq {
		s.sorted = false
	}
	s.entries = append(s.entries, e)
	s.final[e.Item.ID] = e.Item
	delete(s.logged, e.Item.ID)
	if at, ok := s.first[e.Item.ID]; !ok {
		s.first[e.Item.ID] = e.Seq
	} else {
		// An old item changed: what was worked out from it is out of date.
		if s.hiddenRun != nil && at <= s.hiddenRun.to {
			s.hiddenRun = nil
		}
		if s.names != nil && at <= s.names.through {
			s.names = nil
		}
	}
	switch body := e.Item.Body.(type) {
	case event.ModelOutput:
		if _, ok := s.maker[e.Item.ID]; !ok && s.prefix != nil {
			s.maker[e.Item.ID] = s.prefix.Model
		}
	case event.ContextPrefix:
		s.prefix = &body
		s.hiddenRun, s.names = nil, nil // the dialect may have changed
	case event.ToolCall:
		s.calls[body.ToolCallID] = body
	case event.ModelCall:
		if body.PrefixHash != "" && body.ThreadKind != event.ThreadSide {
			if s.lastCall == nil {
				s.lastCall = map[event.ThreadID]event.Entry{}
			}
			s.lastCall[body.ThreadID] = e
		}
	case event.Compaction:
		// A summary of what hasn't happened yet can only be damage.
		if body.Summary != "" && body.Summarises.To < e.Seq {
			s.compaction = &body
			s.keep = make(map[uint64]bool, len(body.Keep))
			for _, seq := range body.Keep {
				s.keep[seq] = true
			}
			s.keepSorted = slices.Sorted(maps.Keys(s.keep))
			s.hiddenRun = nil
		}
	}
}

// at is the index of the entry with this seq, or of the first after it.
func (s *state) at(seq uint64) int {
	i, _ := slices.BinarySearchFunc(s.entries, seq, func(e event.Entry, seq uint64) int { return cmp.Compare(e.Seq, seq) })
	return i
}

// compacted reports whether a compaction hides part of the log under these rules,
// and so whether visible leaves anything out.
func (s *state) compacted(r rules) bool {
	return r.closing != "" && s.compaction != nil && s.sorted
}

// visible is the entries that hidden doesn't hide, in log order. It is every entry
// unless a compaction hides some, and then it is what the compaction kept and what
// came after it, so a request costs what it sends and not the history behind it.
func (s *state) visible(r rules) iter.Seq[event.Entry] {
	return func(yield func(event.Entry) bool) {
		if !s.compacted(r) {
			for _, e := range s.entries {
				if !yield(e) {
					return
				}
			}
			return
		}
		to := s.compaction.Summarises.To
		for _, seq := range s.keepSorted {
			if seq > to {
				break
			}
			if i := s.at(seq); i < len(s.entries) && s.entries[i].Seq == seq && !s.hidden(r, s.entries[i]) {
				if !yield(s.entries[i]) {
					return
				}
			}
		}
		for _, e := range s.entries[s.at(to+1):] {
			if !yield(e) {
				return
			}
		}
	}
}

// visibleBackward is visible, newest first.
func (s *state) visibleBackward(r rules) iter.Seq[event.Entry] {
	return func(yield func(event.Entry) bool) {
		var all []event.Entry
		if s.compacted(r) {
			all = slices.Collect(s.visible(r))
		} else {
			all = s.entries
		}
		for _, e := range slices.Backward(all) {
			if !yield(e) {
				return
			}
		}
	}
}

// hiddenCalls is what the responses a compaction replaced add to a request: the
// names their calls took, and those calls, as paired. It is the same for every
// request until the compaction or one of those responses changes.
type hiddenCalls struct {
	compaction *event.Compaction
	family     string
	to         uint64
	logged     *callNames
	paired     map[event.ToolCallID]bool
	// mixed says a response is among what the compaction kept, which takes names in
	// log order between the hidden ones, so they can't be counted ahead of it.
	mixed bool
}

// hiddenCalls counts the calls of the responses a compaction replaced, once. Nil
// means tail has to walk the whole log.
func (s *state) hiddenCalls(f dialect, r rules) *hiddenCalls {
	if !s.compacted(r) {
		return nil
	}
	if h := s.hiddenRun; h != nil && h.compaction == s.compaction && h.family == f.family() {
		if h.mixed {
			return nil
		}
		return h
	}
	h := &hiddenCalls{compaction: s.compaction, family: f.family(), to: s.compaction.Summarises.To,
		logged: newCallNames(logCallID), paired: map[event.ToolCallID]bool{}}
	for _, e := range s.entries[:s.at(h.to+1)] {
		id := e.Item.ID
		if s.first[id] != e.Seq {
			continue
		}
		body, ok := s.final[id].Body.(event.ModelOutput)
		switch {
		case !ok:
		case s.hidden(r, e):
			s.count(f, id, body, h.logged, h.paired)
		default:
			h.mixed = true
		}
	}
	s.hiddenRun = h
	if h.mixed {
		return nil
	}
	return h
}

// loggedCalls is the IDs a response's calls use, as count and CallNames read them,
// kept until the response changes so that an old one is parsed once.
func (s *state) loggedCalls(f dialect, id event.ItemID, output event.ModelOutput) ([]event.ToolCallID, error) {
	key := f.family()
	if c, ok := s.logged[id]; ok && c.family == key {
		return c.ids, c.err
	}
	var ids []event.ToolCallID
	items, _, err := clean(output.Items)
	if err == nil {
		var calls []call
		if calls, _, err = f.calls(items); err == nil {
			for _, c := range calls {
				ids = append(ids, c.id)
			}
		}
	}
	if s.logged == nil {
		s.logged = map[event.ItemID]loggedCalls{}
	}
	s.logged[id] = loggedCalls{key, ids, err}
	return ids, err
}

type loggedCalls struct {
	family string
	ids    []event.ToolCallID
	err    error
}

// hidden reports whether a compaction has replaced an entry. Only what stands by
// itself can be kept: half a conversation can't be sent.
func (s *state) hidden(r rules, e event.Entry) bool {
	if r.closing == "" || s.compaction == nil || e.Seq > s.compaction.Summarises.To {
		return false
	}
	switch e.Item.Body.(type) {
	case event.UserMessage, event.FolderGrant, event.NetworkGrant, event.GitWriteGrant, event.Todo:
		return !s.keep[e.Seq]
	}
	return true
}

// summary is the turns that stand for what a compaction replaced. They are the
// same whatever comes after them, and end on input, so that a compaction leaves a
// request that can be sent and a cache that lasts.
func (s *state) summary(f dialect, r rules) []turn {
	return []turn{
		f.user([]string{fmt.Sprintf(r.opener, s.compaction.Summarises.To)}),
		f.summary(s.compaction.Summary),
		f.user([]string{r.closing}),
	}
}

// count notes the calls of a response the model won't see. They still take up their
// names in the log, and have their results. The wire is another matter: those IDs
// aren't sent, so nothing later has to avoid them.
func (s *state) count(f dialect, id event.ItemID, output event.ModelOutput, logged *callNames, paired map[event.ToolCallID]bool) {
	// paired is the request's own, or the hidden span's: see hiddenCalls.
	ids, err := s.loggedCalls(f, id, output)
	if err != nil {
		return // it isn't being sent, so it can't do any harm
	}
	for _, c := range ids {
		paired[logged.take(c)] = true
	}
}

// tail renders everything after the frozen prefix. It is a list of turns in
// log order, except that a response's tool results always follow it directly,
// however late they were logged. So a message that arrived while tools ran
// sorts after the whole batch. A compaction takes out what it replaced and puts its
// summary where the replaced span ends, so what came later stays where it was.
func (s *state) tail(f dialect, r rules) ([]turn, []Repair, error) {
	var turns []turn
	var repairs []Repair
	own := map[event.ToolCallID]bool{}
	logged, wired := newCallNames(logCallID), newCallNames(wireCallID)
	// What the compaction replaced is only names taken and calls paired, counted once.
	h := s.hiddenCalls(f, r)
	if h != nil {
		logged.base = h.logged
	}
	paired := func(name event.ToolCallID) bool { return own[name] || h != nil && h.paired[name] }
	summarised := s.compaction == nil || r.closing == ""

	walk := slices.Values(s.entries)
	if h != nil {
		walk = s.visible(r)
	}
	for e := range walk {
		if !summarised && e.Seq > s.compaction.Summarises.To {
			summarised = true
			turns = append(turns, s.summary(f, r)...)
		}
		id := e.Item.ID
		if s.first[id] != e.Seq {
			continue // an item keeps the place of its first entry
		}
		if s.hidden(r, e) {
			if body, ok := s.final[id].Body.(event.ModelOutput); ok {
				s.count(f, id, body, logged, own)
			}
			continue
		}

		switch body := s.final[id].Body.(type) {
		case event.UserMessage:
			var text []string
			for _, part := range body.Content {
				if part.Type == event.PartText && part.Text != "" {
					text = append(text, part.Text)
				}
			}
			if len(text) == 0 {
				repairs = append(repairs, Repair{Kind: RepairEmptyMessage, ItemID: id})
				continue
			}
			turns = append(turns, s.userTurn(f, r, id, body.Content, text))

		case event.FolderGrant:
			turns = append(turns, f.user([]string{grantText(body)}))

		case event.NetworkGrant:
			turns = append(turns, f.user([]string{networkText(body)}))

		case event.GitWriteGrant:
			turns = append(turns, f.user([]string{gitWriteText(body)}))

		case event.Todo:
			// The list is otherwise only in the todo calls, which went with the rest.
			if r.closing != "" && s.keep[e.Seq] {
				turns = append(turns, f.user([]string{todoText(r, body)}))
			}

		case event.ModelOutput:
			if body.Family != f.family() {
				return nil, nil, fmt.Errorf("project: %s output in a %s session: item %s", body.Family, f.family(), id)
			}
			items, dropped, err := clean(body.Items)
			if err != nil {
				return nil, nil, fmt.Errorf("project: item %s: %w", id, err)
			}
			if dropped {
				repairs = append(repairs, Repair{Kind: RepairBadOutput, ItemID: id})
			}
			if s.maker[id] != s.prefix.Model {
				var foreign bool
				if items, foreign = withoutReasoning(items); foreign {
					repairs = append(repairs, Repair{Kind: RepairForeignReasoning, ItemID: id})
				}
			}
			empty := false
			if f.family() == provider.FamilyOpenAI {
				// In every version: a request that held one of these was refused, so no
				// request that ever worked changes.
				items, empty = withoutEmptyReasoning(items)
			}
			for i, item := range items {
				items[i] = wire(item)
			}
			calls, visible, err := f.calls(items)
			if err != nil {
				return nil, nil, fmt.Errorf("project: item %s: %w", id, err)
			}
			if !visible {
				repairs = append(repairs, Repair{Kind: RepairNoOutput, ItemID: id})
				continue
			}
			if empty {
				repairs = append(repairs, Repair{Kind: RepairEmptyReasoning, ItemID: id})
			}
			sent, err := f.unique(items, calls, wired)
			if err != nil {
				return nil, nil, fmt.Errorf("project: item %s: %w", id, err)
			}
			turns = append(turns, f.assistant(items))
			if len(calls) == 0 {
				continue
			}
			var results []json.RawMessage
			for i, c := range calls {
				name := logged.take(c.id)
				own[name] = true
				text, isError, repaired := outcome(s.call(name), r)
				if repaired {
					repairs = append(repairs, Repair{Kind: RepairMissingOutput, ItemID: id, ToolCallID: name})
				}
				results = append(results, s.result(f, r, sent[i], name, text, isError))
			}
			turns = append(turns, f.results(results))
		}
	}
	if !summarised {
		turns = append(turns, s.summary(f, r)...)
	}

	for e := range walk {
		if call, ok := e.Item.Body.(event.ToolCall); ok && !paired(call.ToolCallID) && !s.hidden(r, e) {
			own[call.ToolCallID] = true // one repair per call, however many updates it had
			repairs = append(repairs, Repair{Kind: RepairOrphanOutput, ItemID: e.Item.ID, ToolCallID: call.ToolCallID})
		}
	}
	return turns, repairs, nil
}

// callNames gives each call an ID no call before it has. A provider's call IDs are
// only unique within a response, and some backends number them from zero every
// time, so the nth response to use an ID gets its own. An ID a model sends can look
// just like one made here, so a name that's taken is passed over. Names depend only
// on the calls before them, which keeps them the same in every later request.
type callNames struct {
	// base is names taken before these, which these go on from without changing.
	base  *callNames
	spell func(id event.ToolCallID, nth int) event.ToolCallID
	uses  map[event.ToolCallID]int
	taken map[event.ToolCallID]bool
}

func newCallNames(spell func(event.ToolCallID, int) event.ToolCallID) *callNames {
	return &callNames{spell: spell, uses: map[event.ToolCallID]int{}, taken: map[event.ToolCallID]bool{}}
}

func (n *callNames) take(id event.ToolCallID) event.ToolCallID {
	for {
		uses := n.used(id) + 1
		n.uses[id] = uses
		name := n.spell(id, uses)
		if !n.isTaken(name) {
			n.taken[name] = true
			return name
		}
	}
}

func (n *callNames) used(id event.ToolCallID) int {
	if uses, ok := n.uses[id]; ok || n.base == nil {
		return uses
	}
	return n.base.used(id)
}

func (n *callNames) isTaken(name event.ToolCallID) bool {
	return n.taken[name] || n.base != nil && n.base.isTaken(name)
}

// logCallID is what a call goes by in the log.
func logCallID(id event.ToolCallID, nth int) event.ToolCallID {
	if nth <= 1 {
		return id
	}
	return event.ToolCallID(fmt.Sprintf("%s~%d", id, nth))
}

// wireCallID is what a call goes by in a request to a family that wants its IDs
// unique. Anthropic's IDs can't hold a ~.
func wireCallID(id event.ToolCallID, nth int) event.ToolCallID {
	if nth <= 1 {
		return id
	}
	return event.ToolCallID(fmt.Sprintf("%s_%d", id, nth))
}

// CallNames says what each call ID the log's responses have used goes by in the
// log, as of the latest response to use it.
func CallNames(entries []event.Entry) (map[event.ToolCallID]event.ToolCallID, error) {
	return scan(entries).callNames()
}

func (state *state) callNames() (map[event.ToolCallID]event.ToolCallID, error) {
	if state.prefix == nil {
		return nil, ErrNoPrefix
	}
	f, err := dialectOf(state.prefix.Family)
	if err != nil {
		return nil, err
	}
	n := state.names
	if n == nil || !state.sorted {
		n = &namesSoFar{logged: newCallNames(logCallID), names: map[event.ToolCallID]event.ToolCallID{}}
	}
	// Only what came after the last answer is new: an older response that changed
	// threw the answer away (see add).
	from := 0
	if n.through != 0 {
		from = state.at(n.through + 1)
	}
	for _, e := range state.entries[from:] {
		if state.first[e.Item.ID] != e.Seq {
			n.through = e.Seq
			continue
		}
		body, ok := state.final[e.Item.ID].Body.(event.ModelOutput)
		if !ok {
			n.through = e.Seq
			continue
		}
		ids, err := state.loggedCalls(f, e.Item.ID, body)
		if err != nil {
			state.names = n
			return nil, err
		}
		for _, c := range ids {
			n.names[c] = n.logged.take(c)
		}
		n.through = e.Seq
	}
	state.names = n
	return n.names, nil
}

// namesSoFar is CallNames as far as through, to go on from.
type namesSoFar struct {
	through uint64
	logged  *callNames
	names   map[event.ToolCallID]event.ToolCallID
}

// clean drops what a response can't put in a request: a second call with one ID,
// which has no way to be answered, and anything speaking as someone other than the
// assistant. One such item would otherwise fail every later request of the session.
func clean(items []json.RawMessage) (kept []json.RawMessage, dropped bool, err error) {
	seen := map[string]bool{}
	kept = make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var fields struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			CallID string `json:"call_id"`
			Role   string `json:"role"`
		}
		if err := json.Unmarshal(item, &fields); err != nil {
			return nil, false, fmt.Errorf("malformed output item: %w", err)
		}
		call := ""
		switch fields.Type {
		case "tool_use":
			call = fields.ID
		case "function_call", "custom_tool_call":
			call = fields.CallID
		}
		if (call != "" && seen[call]) || (fields.Role != "" && fields.Role != "assistant") {
			dropped = true
			continue
		}
		seen[call] = call != ""
		kept = append(kept, item)
	}
	return kept, dropped, nil
}

// withoutReasoning drops a response's thinking and reasoning items. They are signed
// or encrypted for the model that wrote them, and another model can't read them: the
// API refuses them, or worse, takes them as something else. Whether a model changed
// is not for this to guess. Callers send a response through here only when the
// model that wrote it is not the one the prefix names.
func withoutReasoning(items []json.RawMessage) (kept []json.RawMessage, dropped bool) {
	kept = make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var fields struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(item, &fields) // clean has already read it
		switch fields.Type {
		case "thinking", "redacted_thinking", "reasoning", "compaction":
			dropped = true
		default:
			kept = append(kept, item)
		}
	}
	return kept, dropped
}

// withoutEmptyReasoning drops OpenAI reasoning that has no encrypted content. Requests
// are stateless (store is false), so the provider has nothing behind such an item's ID
// and refuses the request. The items that came with it lose their IDs too, which tie
// them to the reasoning that is gone; a call is answered by its call_id.
func withoutEmptyReasoning(items []json.RawMessage) (kept []json.RawMessage, dropped bool) {
	kept = make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var fields struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
		}
		_ = json.Unmarshal(item, &fields) // clean has already read it
		if fields.Type == "reasoning" && fields.EncryptedContent == "" {
			dropped = true
			continue
		}
		kept = append(kept, item)
	}
	if !dropped {
		return items, false
	}
	for i, item := range kept {
		var fields map[string]json.RawMessage
		if json.Unmarshal(item, &fields) != nil {
			continue
		}
		switch string(fields["type"]) {
		case `"message"`, `"function_call"`, `"custom_tool_call"`:
		default:
			continue
		}
		delete(fields, "id")
		if without, err := json.Marshal(fields); err == nil {
			kept[i] = without
		}
	}
	return kept, true
}

// outcome is what the model is told about a call. repaired means nothing on
// the log says how it ended. A status this build doesn't know counts as that
// too, as it can't be read as a success.
func outcome(c event.ToolCall, r rules) (text string, isError, repaired bool) {
	output := string(wire(c.RawOutput))
	if r.plain {
		if text := plain(c.Tool, c.RawOutput); text != "" {
			output = text
		}
	}
	switch c.Status {
	case event.ToolCompleted:
		return output, false, false
	case event.ToolFailed:
		return r.ended(c.Status, output, r.failed), true, false
	case event.ToolCancelled:
		return r.ended(c.Status, output, r.cancelled), true, false
	case event.ToolUnknown:
		return r.ended(c.Status, output, r.unknown), true, false
	}
	return r.interrupted, true, true
}

// ended is the text of a call that didn't complete.
func (r rules) ended(status event.ToolStatus, output, empty string) string {
	switch head := r.status[status]; {
	case output == "":
		return empty
	case head == "":
		return output
	default:
		return head + "\n" + output
	}
}

func todoText(r rules, t event.Todo) string {
	text := r.todo
	for _, step := range t.Steps {
		text += fmt.Sprintf("\n[%s] %s", step.Status, step.Text)
	}
	return text
}

func networkText(g event.NetworkGrant) string {
	if g.Allow {
		return "Network access changed: commands now reach the network without escalating."
	}
	return "Network access changed: commands no longer reach the network unless they escalate."
}

func gitWriteText(g event.GitWriteGrant) string {
	if g.Allow {
		return "Git access changed: commands may now write git's config (git config, git remote add, git init over a repository). Hooks stay locked."
	}
	return "Git access changed: git's config is locked again."
}

func grantText(g event.FolderGrant) string {
	access := "read-only"
	if g.Access == event.AccessRW {
		access = "read-write"
	}
	// The paths themselves stay out: a repo wrote them, and this is a user turn.
	if n := len(g.ReadOnly); n > 0 {
		return fmt.Sprintf("Folder access changed: %s is now %s, except read-only paths inside it: %d.", g.Path, access, n)
	}
	return fmt.Sprintf("Folder access changed: %s is now %s.", g.Path, access)
}
