package api

import (
	"maps"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/approvalview"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/project"
)

// Notice codes that carry a command. A command is an item like any other, so the
// log says what was asked and when, and whatever runs the session reads it from
// there, the same as input.
const (
	noticeInterrupt = loop.NoticeInterrupt
	noticeCancelled = loop.NoticeCancelled
	noticeResumed   = loop.NoticeResumed
	noticeForked    = loop.NoticeForked
	noticeCompact   = loop.NoticeCompactionRequested
)

// NoticeEnded says a wrapped session's launch process went without closing the
// session: it was killed, or it crashed. The daemon writes it, once it holds the
// lease that proves the process has gone, and nothing writes the session after.
const NoticeEnded = "session_ended"

// NoticeEntryTooBig is a notice going out in place of an entry too big for a frame.
// It is only ever on the wire: the log keeps the entry.
const NoticeEntryTooBig = "entry_too_big"

// NoticeCaptureLeftOut stands for an entry a client without the capture grant can't
// be sent, as omni couldn't scrub it.
const NoticeCaptureLeftOut = "capture_left_out"

// The notices a client waiting on a reply tells apart. TurnOver and CannotRun cover
// the rest.
const (
	NoticeTurnStarted     = loop.NoticeTurnStarted
	NoticeTurnCompleted   = loop.NoticeTurnCompleted
	NoticeTurnInterrupted = loop.NoticeTurnInterrupted
	NoticeResponseStopped = loop.NoticeStopped
)

// TurnOver reports whether a notice means a session is done with the input it had
// for now, which is what a client waiting on a reply is waiting for. Most of the
// time a turn ended. A run that couldn't start has no turn to end.
func TurnOver(code string) bool {
	switch code {
	case loop.NoticeTurnCompleted, loop.NoticeTurnInterrupted, loop.NoticeTurnFailed:
		return true
	}
	return CannotRun(code)
}

// CannotRun reports whether a notice says a session can't run, and why in its text.
func CannotRun(code string) bool {
	return code == loop.NoticeCannotRun || code == loop.NoticeSandbox || code == loop.NoticeGatewayGone
}

// childRef is a child session, where its parent announced it, and its latest state.
type childRef struct {
	id    event.SessionID
	seq   uint64
	state event.ChildState
}

// childLive reports whether a child's state says it has yet to be heard from. Any
// other state is how it ended.
func childLive(state event.ChildState) bool {
	return state == event.ChildRunning || state == event.ChildDetached
}

// fold is what a session's log adds up to: everything a client can be told
// without reading the log itself. It is a pure function of the entries, so a
// writer keeps one up to date and anyone else can build one from the files.
//
// The summaries keep these on disk. A new field goes in foldFile too, and any change
// to what a log adds up to changes checkpointVersion.
type fold struct {
	lastSeq uint64
	tainted bool
	// taintedBy is every kind of content that tainted it, each once, in the order
	// they came. A mark that doesn't say is a peer's: see event.Taint.Known.
	taintedBy []event.TaintKind
	// taintWhy are the reasons of the first marks, in the order they came, and
	// taintMarks how many marks there are: a person asked is told what they were.
	taintWhy   []string
	taintMarks int
	ended      bool
	running    bool // the log is inside a turn, which needs a process to mean anything
	waiting    bool // a request is queued for capacity, until its model_call
	pending    []event.ApprovalRequest
	decided    map[event.ApprovalID]event.ApprovalDecision
	inTurn     map[event.ApprovalID]bool // pending requests a turn raised
	todo       *event.Todo
	stale      bool // clients were told the list has fallen behind, and it hasn't changed since
	tasks      []event.Task
	children   []childRef
	sharing    *event.Sharing
	forkedAt   uint64 // the seq of the notice that made this a fork, if it is one
	grants     []event.Entry
	network    bool                // the latest network_grant's, which no session starts with
	gitWrite   bool                // the latest git_write_grant's
	switched   string              // the model a person chose since the fork, if any (loop.SwitchedBy)
	family     string              // the API style of the latest prefix, which the history is in
	context    *int64              // the latest usage's context size, if any said
	spent      int64               // what its model calls have cost, as loop.Spend counts it
	spentAt    *int64              // what spent was at its first child, which is where a tree begins
	days       map[string]spending // what its model calls cost, by the day they ended
	loose      []looseCall         // the calls days has no price for, to price again when one comes

	activityMs int64     // the latest entry's time
	prompt     string    // an excerpt of the first human prompt
	firstWords string    // the start of the first human message's text, as it is: not cleaned (approvalview.Session)
	lastTurn   *LastTurn // how the latest turn to finish ended
	turnOpen   bool      // the log is inside a turn, whatever is or isn't running it
	cutShort   bool      // this turn's response stopped before it was finished

	work loop.Work   // run checks, without conversation content
	mail inbox.Tally // the messages waiting for the session to read them

	// What a parent hears when a child's run ends, so that it is told without the
	// child's log being read again: loop.Outcome's reading, and the child's result
	// item, the first entry under that ID if it holds one.
	ending   loop.Outcomes
	resulted bool
	result   *event.Result
	hop      hops // how far mail has come to reach it, as deliveryHop counts with no reply
}

// checkpointVersion marks what a saved fold means. Change it whenever fold.apply
// starts reading a log differently, because a saved fold holds the old reading.
const checkpointVersion = 17

// titleLength is how long a title taken from a prompt can be, in characters.
const titleLength = 80

func foldOf(entries []event.Entry) *fold {
	f := &fold{decided: map[event.ApprovalID]event.ApprovalDecision{}, inTurn: map[event.ApprovalID]bool{}}
	for _, e := range entries {
		f.apply(e)
	}
	return f
}

// wants reports whether apply does anything with a kind but note its seq and time.
// It is how a reader of a long log skips decoding most of it.
func (f *fold) wants(k event.Kind) bool {
	switch k {
	case event.KindSharing, event.KindApprovalRequest, event.KindApprovalDecision, event.KindTodo, event.KindTask,
		event.KindChildSession, event.KindTaint, event.KindFolderGrant, event.KindNetworkGrant, event.KindGitWriteGrant,
		event.KindUsage, event.KindNotice, event.KindContextPrefix, event.KindPeerMessage, event.KindUserMessage, event.KindAssistantMessage:
		return true
	case event.KindResult:
		return !f.resulted
	case event.KindModelCall:
		return f.waiting
	}
	return loop.WorkReads(k)
}

func (f *fold) apply(e event.Entry) {
	f.lastSeq = e.Seq
	f.activityMs = max(f.activityMs, e.EmittedAtMs)
	f.work.Add(e)
	f.mail.Add(e)
	f.ending.Add(e)
	f.hop.add(e)
	if e.Item.ID == resultItem && !f.resulted {
		f.resulted = true
		if r, ok := e.Item.Body.(event.Result); ok {
			f.result = &r
		}
	}
	switch b := e.Item.Body.(type) {
	case event.UserMessage:
		if f.prompt == "" && b.Source == event.SourceHuman {
			f.prompt = promptExcerpt(b.Content)
		}
		if f.firstWords == "" && b.Source == event.SourceHuman {
			f.firstWords = firstWords(b.Content)
		}
	case event.ApprovalRequest:
		if _, done := f.decided[b.ApprovalID]; done {
			return
		}
		f.inTurn[b.ApprovalID] = e.TurnID != ""
		i := slices.IndexFunc(f.pending, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
		if i < 0 {
			f.pending = append(f.pending, b)
		} else {
			f.pending[i] = b
		}
	case event.ApprovalDecision:
		f.pending = slices.DeleteFunc(f.pending, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
		if _, done := f.decided[b.ApprovalID]; !done {
			f.decided[b.ApprovalID] = b // the first decision is the one that counts
		}
	case event.Todo:
		f.todo, f.stale = &b, false
	case event.Task:
		i := slices.IndexFunc(f.tasks, func(t event.Task) bool { return t.TaskID == b.TaskID })
		if i < 0 {
			f.tasks = append(f.tasks, b)
		} else {
			f.tasks[i] = b
		}
	case event.ChildSession:
		if f.spentAt == nil {
			at := f.spent
			f.spentAt = &at
		}
		if i := slices.IndexFunc(f.children, func(c childRef) bool { return c.id == b.SessionID }); i >= 0 {
			f.children[i].state = b.State
		} else {
			f.children = append(f.children, childRef{b.SessionID, e.Seq, b.State})
		}
	case event.Sharing:
		if b.Action == "override" {
			if b.Inherit {
				f.sharing = nil
			} else {
				f.sharing = &b
			}
		}
	case event.Taint:
		f.tainted = true
		if k := b.Known(); !slices.Contains(f.taintedBy, k) {
			f.taintedBy = append(f.taintedBy, k)
		}
		f.taintMarks++
		if len(f.taintWhy) < approvalview.MaxWhyShown {
			f.taintWhy = append(f.taintWhy, b.Reason)
		}
	case event.FolderGrant:
		f.grants = append(f.grants, e)
	case event.NetworkGrant:
		f.network = b.Allow
	case event.GitWriteGrant:
		f.gitWrite = b.Allow
	case event.ContextPrefix:
		f.family = b.Family
	case event.Usage:
		if b.Context != nil && b.Context.Used != nil {
			f.context = b.Context.Used
		}
		f.spent += loop.Spend(b)
		f.charge(b, e.EmittedAtMs)
	case event.ModelCall:
		f.waiting = false
	case event.Notice:
		f.switched = loop.SwitchedBy(f.switched, b)
		switch b.Code {
		case loop.NoticeWaiting:
			f.waiting = true
		case noticeCancelled:
			f.ended = true
		case NoticeEnded:
			f.ended = true
		case noticeResumed:
			f.ended = false
		case noticeForked:
			// A copy of a session with its own sharing list is hidden, never wider:
			// it holds the source's history, and an override the owner set was made
			// for the source. The owner shares the copy on purpose, or not at all.
			if f.sharing != nil {
				f.sharing = &event.Sharing{Action: "override", By: f.sharing.By}
			}
			// A fork starts live whatever its history says, and nothing is
			// waiting for an answer to a question asked in another session.
			// The children in that history are the source's.
			f.ended = false
			f.pending = nil
			f.turnOpen, f.waiting = false, false
			f.children = nil
			f.forkedAt = e.Seq
			// What the history cost was spent by the source, and is counted there.
			f.spent, f.spentAt, f.days = 0, nil, nil
		case loop.NoticeStopped:
			f.cutShort = true
		case loop.NoticeTodoStale:
			f.stale = true
		case loop.NoticeTurnStarted:
			f.endTurn(event.ReasonSessionStopped) // the last one didn't say how it ended
			f.running, f.turnOpen, f.cutShort, f.waiting = true, true, false, false
		case loop.NoticeTurnCompleted, loop.NoticeTurnInterrupted, loop.NoticeTurnFailed:
			f.endTurn(event.ApprovalReason(b.Code))
			f.lastTurn = &LastTurn{Outcome: f.outcome(b), AtMs: e.EmittedAtMs}
			f.running, f.turnOpen, f.waiting = false, false, false
		}
	}
}

// outcome reads the notice that ended a turn. A log says less than a client needs
// here: a response cut off by its provider still ends in turn_completed, after
// a notice of its own, and a turn found open by recovery ends in a turn_failed that
// is only a warning, because nothing went wrong in it.
func (f *fold) outcome(end event.Notice) string {
	switch {
	case end.Code == loop.NoticeTurnInterrupted:
		return TurnInterrupted
	case end.Code == loop.NoticeTurnCompleted && f.cutShort:
		return TurnStopped
	case end.Code == loop.NoticeTurnCompleted:
		return TurnCompleted
	case end.Level == "warn":
		return TurnStopped
	}
	return TurnFailed
}

// promptExcerpt is what a person typed. A file's note is the daemon's words, so a
// message of nothing but files goes by their names.
func promptExcerpt(parts []event.Part) string {
	var text, names []string
	for _, p := range parts {
		switch {
		case p.Artifact != nil:
			names = append(names, p.Artifact.Name)
		case p.Type == event.PartText:
			text = append(text, p.Text)
		}
	}
	if len(text) == 0 {
		text = names
	}
	return event.Excerpt(strings.Join(text, " "), titleLength)
}

// firstWordsLength is how much of a first message a fold keeps for a dialog, in
// characters: more than a dialog shows of it (approvalview.MaxPromptShown bytes).
const firstWordsLength = 200

// firstWords is the start of a message's text, as it was written, for the daemon's
// dialog to quote: nothing is cleaned out of it, so the dialog's own marking shows
// all of what is there.
func firstWords(parts []event.Part) string {
	var text []string
	for _, p := range parts {
		if p.Artifact == nil && p.Type == event.PartText {
			text = append(text, p.Text)
		}
	}
	runes := []rune(strings.Join(text, " "))
	return string(runes[:min(len(runes), firstWordsLength)])
}

// endTurn ends the requests of a turn that's over. The loop writes that down before
// it says so, and this is what a log with no such decision folds to: the same
// thing, so a request can't outlive its turn in any log.
func (f *fold) endTurn(why event.ApprovalReason) {
	f.pending = slices.DeleteFunc(f.pending, func(r event.ApprovalRequest) bool {
		if !f.inTurn[r.ApprovalID] {
			return false
		}
		f.decided[r.ApprovalID] = event.Expired(r.ApprovalID, why)
		return true
	})
}

// abandon is a fold learning that nothing is running its session. A log that stops
// inside a turn says that turn is going on, but whatever ran it has died, so nothing
// can act on an answer to what it asked. The loop writes that down when it next
// runs, and looking at a session writes nothing.
func (f *fold) abandon() {
	if f.running {
		f.endTurn(event.ReasonSessionStopped)
		f.running, f.waiting = false, false
	}
}

// foldFile is a fold as it is kept on disk.
type foldFile struct {
	Sharing    *event.Sharing                              `json:"sharing,omitempty"`
	LastSeq    uint64                                      `json:"lastSeq"`
	Tainted    bool                                        `json:"tainted,omitempty"`
	TaintedBy  []event.TaintKind                           `json:"taintedBy,omitempty"`
	TaintWhy   []string                                    `json:"taintWhy,omitempty"`
	TaintMarks int                                         `json:"taintMarks,omitempty"`
	Ended      bool                                        `json:"ended,omitempty"`
	Running    bool                                        `json:"running,omitempty"`
	Waiting    bool                                        `json:"waiting,omitempty"`
	Pending    []event.ApprovalRequest                     `json:"pending,omitempty"`
	Decided    map[event.ApprovalID]event.ApprovalDecision `json:"decided,omitempty"`
	InTurn     map[event.ApprovalID]bool                   `json:"inTurn,omitempty"`
	Todo       *event.Todo                                 `json:"todo,omitempty"`
	Stale      bool                                        `json:"stale,omitempty"`
	Tasks      []event.Task                                `json:"tasks,omitempty"`
	Children   []childFile                                 `json:"children,omitempty"`
	ForkedAt   uint64                                      `json:"forkedAt,omitempty"`
	Grants     []event.Entry                               `json:"grants,omitempty"`
	Network    bool                                        `json:"network,omitempty"`
	GitWrite   bool                                        `json:"gitWrite,omitempty"`
	Switched   string                                      `json:"switched,omitempty"`
	Family     string                                      `json:"family,omitempty"`
	Context    *int64                                      `json:"context,omitempty"`
	Spent      int64                                       `json:"spent,omitempty"`
	SpentAt    *int64                                      `json:"spentAt,omitempty"`
	Days       map[string]spending                         `json:"days,omitempty"`
	Loose      []looseCall                                 `json:"loose,omitempty"`
	ActivityMs int64                                       `json:"activityMs,omitempty"`
	Prompt     string                                      `json:"prompt,omitempty"`
	FirstWords string                                      `json:"firstWords,omitempty"`
	LastTurn   *LastTurn                                   `json:"lastTurn,omitempty"`
	TurnOpen   bool                                        `json:"turnOpen,omitempty"`
	CutShort   bool                                        `json:"cutShort,omitempty"`
	Work       loop.WorkState                              `json:"work"`
	Mail       []event.ItemID                              `json:"mail,omitempty"`
	Ending     loop.Outcomes                               `json:"ending"`
	Resulted   bool                                        `json:"resulted,omitempty"`
	Result     *event.Result                               `json:"result,omitempty"`
	Hop        int64                                       `json:"hop,omitempty"`
}

type childFile struct {
	ID    event.SessionID  `json:"id"`
	Seq   uint64           `json:"seq"`
	State event.ChildState `json:"state,omitempty"`
}

func (f *fold) file() foldFile {
	children := make([]childFile, len(f.children))
	for i, c := range f.children {
		children[i] = childFile{c.id, c.seq, c.state}
	}
	return foldFile{
		Sharing: f.sharing, LastSeq: f.lastSeq, Tainted: f.tainted, TaintedBy: f.taintedBy, TaintWhy: f.taintWhy, TaintMarks: f.taintMarks, Ended: f.ended, Running: f.running, Waiting: f.waiting,
		Pending: f.pending, Decided: f.decided, InTurn: f.inTurn, Todo: f.todo, Stale: f.stale, Tasks: f.tasks,
		Children: children, ForkedAt: f.forkedAt, Grants: f.grants, Network: f.network, GitWrite: f.gitWrite, Switched: f.switched, Family: f.family, Context: f.context,
		Spent: f.spent, SpentAt: f.spentAt, Days: f.days, Loose: f.loose,
		ActivityMs: f.activityMs, Prompt: f.prompt, FirstWords: f.firstWords, LastTurn: f.lastTurn,
		TurnOpen: f.turnOpen, CutShort: f.cutShort,
		Work: f.work.State(), Mail: f.mail.Waiting(),
		Ending: f.ending, Resulted: f.resulted, Result: f.result, Hop: f.hop.hop,
	}
}

func (s foldFile) fold() *fold {
	f := &fold{
		sharing: s.Sharing, lastSeq: s.LastSeq, tainted: s.Tainted, taintedBy: s.TaintedBy, taintWhy: s.TaintWhy, taintMarks: s.TaintMarks, ended: s.Ended, running: s.Running, waiting: s.Waiting,
		pending: s.Pending, decided: s.Decided, inTurn: s.InTurn, todo: s.Todo, stale: s.Stale, tasks: s.Tasks,
		forkedAt: s.ForkedAt, grants: s.Grants, network: s.Network, gitWrite: s.GitWrite, switched: s.Switched, family: s.Family, context: s.Context,
		spent: s.Spent, spentAt: s.SpentAt, days: s.Days, loose: s.Loose,
		activityMs: s.ActivityMs, prompt: s.Prompt, firstWords: s.FirstWords, lastTurn: s.LastTurn,
		turnOpen: s.TurnOpen, cutShort: s.CutShort,
		work: s.Work.Work(), mail: inbox.TallyOf(s.Mail),
		ending: s.Ending, resulted: s.Resulted, result: s.Result, hop: hops{s.Hop},
	}
	for _, c := range s.Children {
		f.children = append(f.children, childRef{c.ID, c.Seq, c.State})
	}
	if f.decided == nil {
		f.decided = map[event.ApprovalID]event.ApprovalDecision{}
	}
	if f.inTurn == nil {
		f.inTurn = map[event.ApprovalID]bool{}
	}
	return f
}

// view is a copy of a fold that outlives the writer's lock.
// model is what a session runs on: the one a person last chose for it, or else the
// one on its record.
func (f *fold) model(meta event.SessionMeta) string {
	if f.switched != "" {
		return f.switched
	}
	return meta.Model
}

func (f *fold) view() *fold {
	v := *f
	v.decided = maps.Clone(f.decided)
	v.inTurn = maps.Clone(f.inTurn)
	v.pending = slices.Clone(f.pending)
	v.taintedBy = slices.Clone(f.taintedBy)
	v.taintWhy = slices.Clone(f.taintWhy)
	v.tasks = slices.Clone(f.tasks)
	v.children = slices.Clone(f.children)
	v.grants = slices.Clone(f.grants)
	v.days = maps.Clone(f.days)
	v.loose = slices.Clone(f.loose)
	v.work = f.work.Clone()
	v.mail = f.mail.Clone()
	return &v
}

// session is the client's view of a session. live says something is writing it (see
// Server.alive), and today is the day it is, as dayOf writes one.
func (f *fold) session(meta event.SessionMeta, live bool, today string) Session {
	state := StateIdle
	switch {
	case f.ended:
		state = StateEnded
	case len(f.pending) > 0:
		state = StateRequiresAction
	case f.running && live && f.waiting:
		state = StateWaiting
	case f.running && live:
		state = StateRunning
	case meta.Kind != nativeKind && !live:
		// A wrapped session's writer is its launch process, and that has gone
		// or stopped answering.
		state = StateUnknown
	}
	folders := project.WithGrants(meta.Folders, f.grants)
	if folders == nil {
		folders = []event.Folder{}
	}
	return Session{
		ID:                meta.ID,
		Name:              meta.Name,
		ProjectID:         meta.ProjectID,
		Folders:           folders,
		FolderEnforcement: folderEnforcement(meta),
		Kind:              meta.Kind,
		State:             state,
		Parent:            meta.Parent,
		Model:             f.model(meta),
		Tainted:           f.tainted,
		CreatedAtMs:       meta.CreatedAtMs,
		LastSeq:           f.lastSeq,

		Title:            f.title(meta),
		LastActivityAtMs: max(meta.CreatedAtMs, f.activityMs),
		LastTurn:         f.finishedTurn(meta, live),
		InputRefused:     inputRefused(meta, live),
		ApprovalRefused:  f.approvalRefused(meta),
		Network:          f.network,
		GitWrite:         f.gitWrite,
		Spend:            f.spend(meta, today),
	}
}

// approvalRefusedReason is the refusal itself, so a client that shows it ahead of time
// says what the daemon would. The approval's own ID stays out of the command: it can
// come from the agent, and this is something a person pastes into a shell.
const approvalRefusedReason = "This session took in something from outside, so only you can say yes: in the omni app, or with omni approve in a terminal of your own, outside any session."

// grantRefusedReason is why a client with no token can't open a tainted session's
// network or git config, or widen its folders.
const grantRefusedReason = "This session took in something from outside, so only a person at a terminal of their own can give it more access."

// personOnlyReason is why a person-only question waits for a person's own client,
// whatever the session's taint.
const personOnlyReason = "Only a person can say yes to this: in the omni app, or with omni approve in a terminal of your own, outside any session."

// approvalRefused is what guard.check holds back from a client with no token.
func (f *fold) approvalRefused(meta event.SessionMeta) *ApprovalRefusal {
	if !f.tainted {
		return nil
	}
	return &ApprovalRefusal{
		Reason:  approvalRefusedReason,
		Command: "omni approve --session " + string(meta.ID),
		Answers: []event.ApprovalOption{event.RejectOnce},
	}
}

// inputRefused is why a session can't take a message. Only a wrapped one can't, and
// only one a person started in a terminal: its agent reads that terminal, and what's
// on the log never reaches it, so taking the message would look like sending it. A
// headless one reads the log. live is as for session.
func inputRefused(meta event.SessionMeta, live bool) string {
	switch {
	case meta.Wake != nil:
		return "This session answers a peer's question by itself, and takes no messages."
	case meta.Kind == nativeKind:
		return ""
	case live && meta.Headless:
		return ""
	case live:
		return "This session runs in a terminal, and omni can't pass it a message. Type it there instead."
	}
	return "No process is answering for this session, so it can't take messages."
}

// stopRefused is why a wrapped session can't be interrupted, or cancelled while its
// agent runs: nothing on the log reaches an agent in a terminal, so saying so would
// look like stopping it. A headless one reads the log, and can be. live is as for
// session.
func stopRefused(meta event.SessionMeta, live bool) string {
	switch {
	case live && meta.Headless:
		return ""
	case live:
		return "This session runs in a terminal, and omni can't stop it. Stop it there instead."
	}
	return "No process is answering for this session, so there's nothing to interrupt."
}

func (f *fold) title(meta event.SessionMeta) Title {
	switch {
	case meta.Name != "":
		return Title{Text: meta.Name, Source: TitleName}
	case f.prompt != "":
		return Title{Text: f.prompt, Source: TitlePrompt}
	}
	return Title{Source: TitleNone}
}

// finishedTurn is lastTurn, allowing for a native session whose log stops inside a
// turn that nothing is running. Whatever was running it died, and no notice will
// say so until something next runs the session, which may be never. A session
// someone else runs may just not be open here, so that says nothing.
func (f *fold) finishedTurn(meta event.SessionMeta, live bool) *LastTurn {
	if f.turnOpen && meta.Kind == nativeKind && !(f.running && live) {
		return &LastTurn{Outcome: TurnStopped, AtMs: f.activityMs}
	}
	return f.lastTurn
}

// folderEnforcement says how far a session's folder list can be trusted. A
// native session's tools refuse to run without a sandbox, so its list is a hard
// boundary, unless it started in sandbox.external, where only the host holds its
// commands. A wrapped agent's isn't, and saying so is what stops a client showing
// one as if it were.
func folderEnforcement(meta event.SessionMeta) string {
	switch {
	case meta.Kind != nativeKind:
		return EnforcedByAgent
	case meta.Sandbox != "":
		// A mode this daemon doesn't know is no claim to omni's sandbox.
		return EnforcedExternally
	}
	return EnforcedBySandbox
}

func (f *fold) state(meta event.SessionMeta, live bool, epoch uint64, today string) SessionState {
	pending := f.pending
	if pending == nil {
		pending = []event.ApprovalRequest{}
	}
	tasks := f.tasks
	if tasks == nil {
		tasks = []event.Task{}
	}
	return SessionState{
		Session:          f.session(meta, live, today),
		PendingApprovals: pending,
		Todo:             f.todo,
		TodoStale:        f.stale,
		Tasks:            tasks,
		HeadSeq:          f.lastSeq,
		WriterEpoch:      epoch,
	}
}
