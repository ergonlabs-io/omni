package project

import (
	"encoding/json"
	"fmt"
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
	for _, e := range slices.Backward(s.entries) {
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
	for _, e := range s.entries {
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
	s := &state{
		entries: entries,
		final:   make(map[event.ItemID]event.Item, len(entries)),
		calls:   map[event.ToolCallID]event.ToolCall{},
		maker:   map[event.ItemID]string{},
	}
	for _, e := range entries {
		s.final[e.Item.ID] = e.Item
		switch body := e.Item.Body.(type) {
		case event.ModelOutput:
			if _, ok := s.maker[e.Item.ID]; !ok && s.prefix != nil {
				s.maker[e.Item.ID] = s.prefix.Model
			}
		case event.ContextPrefix:
			s.prefix = &body
		case event.ToolCall:
			s.calls[body.ToolCallID] = body
		case event.Compaction:
			// A summary of what hasn't happened yet can only be damage.
			if body.Summary != "" && body.Summarises.To < e.Seq {
				s.compaction = &body
				s.keep = make(map[uint64]bool, len(body.Keep))
				for _, seq := range body.Keep {
					s.keep[seq] = true
				}
			}
		}
	}
	return s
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
func (s *state) count(f dialect, output event.ModelOutput, logged *callNames, paired map[event.ToolCallID]bool) {
	items, _, err := clean(output.Items)
	if err != nil {
		return // it isn't being sent, so it can't do any harm
	}
	calls, _, err := f.calls(items)
	if err != nil {
		return
	}
	for _, c := range calls {
		paired[logged.take(c.id)] = true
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
	seen := make(map[event.ItemID]bool, len(s.final))
	paired := map[event.ToolCallID]bool{}
	logged, wired := newCallNames(logCallID), newCallNames(wireCallID)
	summarised := s.compaction == nil || r.closing == ""

	for _, e := range s.entries {
		if !summarised && e.Seq > s.compaction.Summarises.To {
			summarised = true
			turns = append(turns, s.summary(f, r)...)
		}
		id := e.Item.ID
		if seen[id] {
			continue
		}
		seen[id] = true
		if s.hidden(r, e) {
			if body, ok := s.final[id].Body.(event.ModelOutput); ok {
				s.count(f, body, logged, paired)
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
				paired[name] = true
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

	for _, e := range s.entries {
		if call, ok := e.Item.Body.(event.ToolCall); ok && !paired[call.ToolCallID] && !s.hidden(r, e) {
			paired[call.ToolCallID] = true // one repair per call, however many updates it had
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
	spell func(id event.ToolCallID, nth int) event.ToolCallID
	uses  map[event.ToolCallID]int
	taken map[event.ToolCallID]bool
}

func newCallNames(spell func(event.ToolCallID, int) event.ToolCallID) *callNames {
	return &callNames{spell: spell, uses: map[event.ToolCallID]int{}, taken: map[event.ToolCallID]bool{}}
}

func (n *callNames) take(id event.ToolCallID) event.ToolCallID {
	for {
		n.uses[id]++
		name := n.spell(id, n.uses[id])
		if !n.taken[name] {
			n.taken[name] = true
			return name
		}
	}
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
	state := scan(entries)
	if state.prefix == nil {
		return nil, ErrNoPrefix
	}
	f, err := dialectOf(state.prefix.Family)
	if err != nil {
		return nil, err
	}
	logged := newCallNames(logCallID)
	names := map[event.ToolCallID]event.ToolCallID{}
	seen := make(map[event.ItemID]bool, len(state.final))
	for _, e := range entries {
		if seen[e.Item.ID] {
			continue
		}
		seen[e.Item.ID] = true
		body, ok := state.final[e.Item.ID].Body.(event.ModelOutput)
		if !ok {
			continue
		}
		items, _, err := clean(body.Items)
		if err != nil {
			return nil, err
		}
		calls, _, err := f.calls(items)
		if err != nil {
			return nil, err
		}
		for _, c := range calls {
			names[c.id] = logged.take(c.id)
		}
	}
	return names, nil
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
