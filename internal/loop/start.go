package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Prepare gets a session ready for input: it builds the tools and, the first time,
// freezes the prefix and logs what the model needs to know about where it is. It
// can run any number of times.
func (s *Session) Prepare(ctx context.Context) error {
	return s.prepare(ctx, newOpening())
}

// prepare is Prepare, reading the log into o, which is left caught up with
// whatever it wrote.
func (s *Session) prepare(ctx context.Context, o *opening) error {
	if err := o.catchUp(ctx, s.cfg.Log); err != nil {
		return err
	}
	if prefix := o.prefix; prefix != nil {
		// The log decides what a session is, not whoever is running it now.
		if prefix.Family != s.family {
			// History is kept in its API's own shape and omni doesn't translate it, so a
			// model that speaks another style starts its own session.
			return StyleChange(s.cfg.Meta.ID, prefix.Family, s.family)
		}
		if s.model == "" || s.model == prefix.Model {
			s.model = prefix.Model
			s.tools = s.build()
			return nil
		}
		// A session keeps its model for life. Once that model has answered, its context
		// and its cache are that model's, and nothing switches it: not a setting, not a
		// peer, not a route. Before then nothing has been built on it, so setting
		// a model still mends a session that couldn't run; and a fork's copy ends with
		// its forked notice, so a fork may name a model its source didn't.
		// A person's switch is the exception: the model they chose since the latest fork
		// goes on, however much the old one answered, before the switch or after it in a
		// turn that was already running.
		if o.answered && o.switched != s.model {
			return ModelPinned(s.cfg.Meta.ID, prefix.Model, s.model)
		}
		s.tools = s.build()
		params, reason := prefix.Params, "forked to "+s.model
		if o.switched == s.model {
			// A person chose this model for the session: it is asked as its own
			// settings say, as a new session on it would be.
			var err error
			if params, err = s.params(); err != nil {
				return err
			}
			reason = "switched to " + s.model
		}
		if err := s.freeze(ctx, promptFor(s.model), params, reason); err != nil {
			return err
		}
		return o.catchUp(ctx, s.cfg.Log)
	}

	if s.model == "" {
		return fmt.Errorf("loop: session %s has no model", s.cfg.Meta.ID)
	}
	s.tools = s.build()
	params, err := s.params()
	if err != nil {
		return err
	}
	if err := s.freeze(ctx, promptFor(s.model), params, ""); err != nil {
		return err
	}
	if err := o.catchUp(ctx, s.cfg.Log); err != nil {
		return err
	}
	if err := s.refreshFrom(ctx, "", o); err != nil {
		return err
	}
	return o.catchUp(ctx, s.cfg.Log)
}

// ErrModelPinned is what ModelPinned wraps, for errors.Is.
var ErrModelPinned = errors.New("a session's model is pinned for its life")

// ModelPinned is the refusal when something asks a session to go on with a model other
// than the one that has been answering it. The prompt cache is per model, and so is
// what a model wrote, so a switch would rebuild the cache at best and hand one model
// another's reasoning at worst. Another model is a new session, or a fork.
func ModelPinned(id event.SessionID, has, wants string) error {
	return fmt.Errorf("loop: session %s runs on %s, and was asked to go on with %s: %w. "+
		"A model of your choice can start a new session, or a fork of this one", id, has, wants, ErrModelPinned)
}

// Pinned says which model a session is pinned to, if any: the latest prefix's, once
// that model has answered since it was frozen and since the session's fork, if it is
// one. It reads the whole log once.
func Pinned(ctx context.Context, log project.Log) (string, bool, error) {
	o := newOpening()
	if err := o.catchUp(ctx, log); err != nil {
		return "", false, err
	}
	if o.prefix == nil || !o.answered {
		return "", false, nil
	}
	return o.prefix.Model, true, nil
}

// StyleChange is the refusal when a session's model speaks another API style than its
// history is in. History is kept in its API's own shape and omni doesn't translate it.
// The loop says it when a run starts, and session.fork says it at the call.
func StyleChange(id event.SessionID, has, wants string) error {
	return fmt.Errorf("loop: session %s is %s, and the provider is %s: its history is in the %s API's format, "+
		"which omni doesn't translate, so a model of another API style needs a new session",
		id, article(has)+" session", wants, has)
}

// freeze logs a prefix for the session's model. The tools are rendered for it,
// as the model decides what the edit tool looks like.
func (s *Session) freeze(ctx context.Context, system string, params []byte, reason string) error {
	item, err := project.Freeze(project.Spec{
		Family:   s.family,
		Model:    s.model,
		System:   system,
		Tools:    Specs(s.tools, s.model),
		Params:   params,
		CacheKey: string(s.cfg.Meta.ID),
		Reason:   reason,
		Images:   s.cfg.Images,
	})
	if err != nil {
		return err
	}
	_, err = s.cfg.Log.Append(ctx, s.cfg.Lease.Epoch(), item)
	return err
}

// effort is how both APIs spell a reasoning effort, under different names.
type effort struct {
	Effort string `json:"effort"`
}

// thinking is the Messages API's thinking setting.
type thinking struct {
	Type string `json:"type"`
}

// params are the request fields frozen with a new session. Only Anthropic requires a
// response limit in the request, so OpenAI's is sent only if config set one.
//
// An Anthropic model that takes adaptive thinking is asked for it unless config says
// not to. Without it Claude 4.6 to 4.8 don't think at all, whatever the effort; the
// Claude 5 models and Fable think either way, and saying so keeps every session's
// request the same shape. A model that thinks only on a token budget is sent nothing:
// the newer ones refuse a budget, and the older ones run without thinking, as they
// always have here. max_tokens covers the thinking and the answer together.
func (s *Session) params() ([]byte, error) {
	var p struct {
		MaxTokens       int       `json:"max_tokens,omitempty"`
		MaxOutputTokens int       `json:"max_output_tokens,omitempty"`
		Thinking        *thinking `json:"thinking,omitempty"`
		OutputConfig    *effort   `json:"output_config,omitempty"`
		Reasoning       *effort   `json:"reasoning,omitempty"`
	}
	want := s.cfg.ReasoningEffort
	// A value the model's API doesn't take would be frozen into the session and refused
	// on every request, so this is said before there's a prefix, while mending config is
	// enough to mend the session.
	if efforts := provider.ReasoningEfforts(s.family); want != "" && !slices.Contains(efforts, want) {
		return nil, fmt.Errorf("reasoning_effort %q isn't one the %s API takes (%s): change it under [models] in omni.conf",
			want, s.family, strings.Join(efforts, ", "))
	}
	if provider.MessagesShaped(s.family) {
		p.MaxTokens = s.lim.MaxTokens
		if (s.cfg.Thinking == nil || *s.cfg.Thinking) && provider.TakesAdaptiveThinking(s.model) {
			p.Thinking = &thinking{"adaptive"}
		}
		if want != "" {
			p.OutputConfig = &effort{want}
		}
	} else {
		p.MaxOutputTokens = s.cfg.Limits.MaxTokens
		if want != "" {
			p.Reasoning = &effort{want}
		}
	}
	return json.Marshal(p)
}

const (
	environmentItem  = "context:environment:"
	instructionsItem = "context:instructions:"
	originalsItem    = "context:originals:"
	mcpItem          = "context:mcp:"
	revertItem       = "context:revert:"
	documentsItem    = "context:documents:"
)

// noMCP is what the model is told when servers it was told about have gone.
const noMCP = "This project has no MCP servers any more."

// refresh logs what has changed about the world the model is working in. All of
// it goes in the tail as system input: the prefix never changes, so this can't
// cost the cache, and each block is logged only when it differs from the last.
func (s *Session) refresh(ctx context.Context, turn event.TurnID) error {
	o := newOpening()
	if err := o.catchUp(ctx, s.cfg.Log); err != nil {
		return err
	}
	return s.refreshFrom(ctx, turn, o)
}

// refreshFrom is refresh, for a log read as far as o.
func (s *Session) refreshFrom(ctx context.Context, turn event.TurnID, o *opening) error {
	// A turn can't name these: one that is resumed refreshes twice.
	suffix := strconv.FormatUint(o.last, 10)
	// The date where the person is: in UTC an evening west of Greenwich is tomorrow.
	date := s.cfg.Now().Format(time.DateOnly)
	if err := s.block(turn, o.blocks[environmentItem], environmentItem, suffix, environment(s.workspace, date, s.cfg.Scratch, s.cfg.Documents != nil, s.cfg.NoCheckNote)); err != nil {
		return err
	}

	if err := s.refreshMCP(turn, o.blocks[mcpItem], suffix); err != nil {
		return err
	}

	if err := s.refreshSkills(turn, o.skills, o.blocks[skillsItem], suffix); err != nil {
		return err
	}

	if err := s.refreshMemory(ctx, turn, o.memory, o.blocks[memoryItem], suffix); err != nil {
		return err
	}

	if err := s.tellReverts(turn, o.reverts, o.blocks[revertItem], suffix); err != nil {
		return err
	}

	if err := s.tellDocuments(turn, o.documents, suffix); err != nil {
		return err
	}

	found, err := loadInstructions(s.workspace, s.cfg.Sandbox.CheckRead)
	if err != nil {
		// Instructions are advice. Losing them is worth saying, not stopping for.
		return s.warn(turn, "could not read project instructions: "+err.Error())
	}
	before := o.blocks[instructionsItem]
	if found.text == "" {
		found.text = noInstructions
	}
	if before == "" && found.text == noInstructions {
		return nil
	}
	if err := s.block(turn, before, instructionsItem, suffix, found.text); err != nil {
		return err
	}
	if found.truncated && before != found.text {
		return s.warn(turn, fmt.Sprintf("project instructions were cut at %d bytes", maxInstructionBytes))
	}
	return nil
}

// refreshMCP tells the model what servers there are, and the names of the tools of
// those that have started. A project's servers are advice as well: a file that
// can't be read leaves the session without them.
func (s *Session) refreshMCP(turn event.TurnID, before, suffix string) error {
	text, err := s.mcp.Summary()
	if err != nil {
		if _, err := s.notify(turn, "warn", NoticeMCPConfig, "could not read the project's MCP servers: "+err.Error()); err != nil {
			return err
		}
	}
	if text == "" {
		if before == "" {
			return nil
		}
		text = noMCP
	}
	return s.block(turn, before, mcpItem, suffix, text)
}

func (s *Session) warn(turn event.TurnID, text string) error {
	_, err := s.notify(turn, "warn", NoticeInstructions, text)
	return err
}

// block logs a context block if it differs from the block's latest, before.
func (s *Session) block(turn event.TurnID, before, name, suffix, text string) error {
	if before == text {
		return nil
	}
	_, err := s.add(turn, event.ItemID(name+suffix), event.UserMessage{
		Content: []event.Part{{Type: event.PartText, Text: text}},
		Source:  event.SourceSystem,
	})
	return err
}

// prior is the text of the latest item whose ID starts with prefix.
func prior(entries []event.Entry, prefix string) string {
	for i := len(entries) - 1; i >= 0; i-- {
		id := string(entries[i].Item.ID)
		if len(id) >= len(prefix) && id[:len(prefix)] == prefix {
			if m, ok := entries[i].Item.Body.(event.UserMessage); ok && len(m.Content) > 0 {
				return m.Content[0].Text
			}
		}
	}
	return ""
}

// recover closes what a dead writer left open. A call with no outcome may have
// run, so nothing here runs it again, and anything it started that is still going
// is stopped, so that the model doesn't check on a command that is still changing
// things. One that could have changed anything is unknown, and the model is told to
// check before repeating it; the rest are cancelled. A call still waiting on an
// approval is the exception: it can't have run, and its request ends here, because
// nothing is waiting for the answer. Background tasks are lost, since nothing
// recorded how they ended. If the session won't carry on by itself, the turn is
// closed too.
func (s *Session) recover(o *opening, resume bool) error {
	waiting := map[event.ToolCallID]bool{}
	for _, r := range o.unanswered {
		if err := s.endRequest("", r, event.ReasonSessionStopped); err != nil {
			return err
		}
		waiting[r.ToolCallID] = true
	}

	// What a fork copied is running in its source, if anywhere, and isn't this
	// session's to stop: opening has dropped the processes of those.
	for _, server := range o.openServers() {
		if err := s.endServer(server.id, server.server); err != nil {
			return err
		}
	}

	for _, open := range o.openCalls() {
		c, id, turn := open.call, open.call.ToolCallID, open.turn
		state := s.orphan(c)
		if state != "" {
			c.RawOutput, _ = json.Marshal(struct {
				Note string `json:"note"`
			}{state})
		}
		done := time.Now().UnixMilli()
		c.CompletedAtMs = &done
		if waiting[id] {
			c.Status = event.ToolCancelled
			c.RawOutput, _ = json.Marshal(struct {
				Error string `json:"error"`
			}{"not run: the session stopped while this waited for approval"})
			if _, err := s.add(turn, tools.CallItemID(id), c); err != nil {
				return err
			}
			continue
		}
		if s.effectOf(c) == tools.ReadOnly {
			c.Status = event.ToolCancelled
			if _, err := s.add(turn, tools.CallItemID(id), c); err != nil {
				return err
			}
			continue
		}
		c.Status = event.ToolUnknown
		if _, err := s.add(turn, tools.CallItemID(id), c); err != nil {
			return err
		}
		text := fmt.Sprintf("%s (%s) was running when the session stopped, and may have taken effect. It will not be run again.", c.Tool, c.Title)
		if state != "" {
			text += " " + state
		}
		if _, err := s.notify(turn, "warn", NoticeOutcomeUnknown, text); err != nil {
			return err
		}
	}

	for _, id := range o.taskOrder {
		t := o.tasks[id]
		task := t.task
		if event.TaskFinished(task.State) {
			continue
		}
		if p := o.taskProcess(id); p != nil {
			tools.StopOrphan(*p, s.lim.Grace)
		}
		task.State = event.TaskLost
		if _, err := s.add(t.turn, tools.TaskItemID(id), task); err != nil {
			return err
		}
		// A fork never had these to lose: it only has them in the history it copied.
		if !t.forked {
			if err := s.postTaskEvent(tools.TaskEvent{Task: id, Seq: 1, TaskStatus: tools.TaskStatus{State: event.TaskLost}}); err != nil {
				return err
			}
		}
	}

	if t := o.turn; t != nil && !resume {
		_, err := s.notify(t.id, "warn", NoticeTurnFailed, "the session stopped during this turn")
		return err
	}
	return nil
}

// endServer stops an MCP server a dead run left, with the checks a command gets, and
// closes its record. A server that could not be stopped keeps its record, so that the
// next run tries again. The model is told nothing: a server belongs to no call.
func (s *Session) endServer(id event.ItemID, server event.MCPServer) error {
	state := tools.OrphanGone
	if server.Process != nil {
		state = tools.StopOrphan(*server.Process, s.lim.Grace)
	}
	// A server left running counts as something the session left behind, as a
	// command's process group does in orphan.
	if state == tools.OrphanStuck || state == tools.OrphanUnproven {
		s.procs.Outlived()
	}
	switch state {
	case tools.OrphanStuck:
		_, err := s.notify("", "warn", NoticeOutcomeUnknown, fmt.Sprintf("MCP server %s was left running as process group %d, and could not be stopped.", server.Server, server.Process.PGID))
		return err
	case tools.OrphanUnproven:
		_, err := s.notify("", "warn", NoticeOutcomeUnknown, fmt.Sprintf("MCP server %s has gone, but something in process group %d is still running. It was left alone, as it can't be shown to be the server.", server.Server, server.Process.PGID))
		return err
	}
	server.State = event.ServerStopped
	_, err := s.add("", id, server)
	return err
}

// orphan stops whatever a call left running and says what became of it, which is
// what the model and the user are told. It says nothing of a call that started no
// process it can tell about.
func (s *Session) orphan(c event.ToolCall) string {
	if c.Process == nil {
		switch c.Tool {
		case "spawn":
			return "If it started a child, the child carries on from its log, and how it ends comes as a message."
		case "message":
			return "If it was sent, any reply comes as a message."
		}
		return ""
	}
	switch tools.StopOrphan(*c.Process, s.lim.Grace) {
	case tools.OrphanStopped:
		return "It was still running after the session stopped, and has now been stopped."
	case tools.OrphanStuck:
		s.procs.Outlived()
		return fmt.Sprintf("It is still running as process group %d, and could not be stopped.", c.Process.PGID)
	case tools.OrphanUnproven:
		s.procs.Outlived()
		return fmt.Sprintf("Its main process has gone, but something in process group %d is still running. It was left alone, as it can't be shown to be this command.", c.Process.PGID)
	}
	return "It is no longer running."
}

func (s *Session) effectOf(c event.ToolCall) tools.Effect {
	tool, ok := s.tools[c.Tool]
	if !ok {
		return tools.External
	}
	return tool.Classify(c.RawInput)
}

// startedTurn is a turn and where it started.
type startedTurn struct {
	id  event.TurnID
	seq uint64
}

// openTurn is the turn the log stops inside, if any.
func openTurn(entries []event.Entry) *startedTurn {
	var open *startedTurn
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeTurnStarted:
				open = &startedTurn{id: e.TurnID, seq: e.Seq}
			case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
				open = nil
			}
		}
	}
	return open
}

// turnOpen reports whether the log stops inside a turn.
func turnOpen(entries []event.Entry) bool { return openTurn(entries) != nil }

// article puts "a" or "an" before a family's name.
func article(name string) string {
	if name != "" && strings.ContainsRune("aeiou", rune(name[0])) {
		return "an " + name
	}
	return "a " + name
}
