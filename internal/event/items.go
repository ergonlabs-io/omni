package event

import (
	"encoding/json"
	"slices"
	"strings"
)

// The types below are open enums: the constants are the values known today,
// and a reader must tolerate any other.
type (
	// MessageSource says where a UserMessage came from.
	MessageSource string
	// InputMode says when a person's UserMessage reaches the model.
	InputMode string
	// MessagePhase says what an AssistantMessage is for.
	MessagePhase string
	// ToolKind is what a tool does, whatever it is called.
	ToolKind string
	// ToolStatus is where a ToolCall has got to.
	ToolStatus string
	// ChangeKind is what happened to a file in a Diff.
	ChangeKind string
	// StepStatus is where a TodoStep has got to.
	StepStatus string
	// ApprovalOption is one way to answer an ApprovalRequest.
	ApprovalOption string
	// ApprovalReason is the daemon's own account of an approval. It never holds
	// text from a model.
	ApprovalReason string
	// Escalation is what allowing a request widens a sandbox to, for one command.
	// It says what will be enforced, so only a tool that enforces it sets it.
	Escalation string
	// ActionClass is what a browser or computer-use step would bring about, by its
	// consequence and not by what it is called on screen.
	ActionClass string
	// ActionTier is which browser a step would run in, and so whose sign-ins it has.
	ActionTier string
	// ActionFlow is where the data a step carries comes from.
	ActionFlow string
	// Undo says whether what a step brings about can be taken back.
	Undo string
	// ValueLabel names an exact value a step uses, in omni's terms.
	ValueLabel string
	// StepOutcome is how a browser or computer-use step ended.
	StepOutcome string
	// ThreadKind says what a model call was for.
	ThreadKind string
	// LinkMethod says what evidence a ThreadLink rests on.
	LinkMethod string
	// LinkConfidence says how far a ThreadLink can be trusted.
	LinkConfidence string
	// TaskState is where a background task has got to.
	TaskState string
	// ChildState is where a child session has got to.
	ChildState string
	// ResultStatus is how a child session ended.
	ResultStatus string
)

const (
	SourceHuman  MessageSource = "human"
	SourceParent MessageSource = "parent"
	SourcePeer   MessageSource = "peer"
	SourceSystem MessageSource = "system"

	// ModeSteer is the default: the message goes in at the next request, after the
	// response being written and any calls running have finished. It is never
	// written: a message without a mode steers.
	ModeSteer InputMode = "steer"
	// ModeNow cuts off the response being written, and the running calls that are
	// safe to stop, and the message goes in at once, in the same turn. Only a
	// person's message has it: from any other source it means nothing.
	ModeNow InputMode = "now"

	PhaseCommentary  MessagePhase = "commentary"
	PhaseFinalAnswer MessagePhase = "final_answer"

	ToolKindRead    ToolKind = "read"
	ToolKindEdit    ToolKind = "edit"
	ToolKindDelete  ToolKind = "delete"
	ToolKindMove    ToolKind = "move"
	ToolKindSearch  ToolKind = "search"
	ToolKindExecute ToolKind = "execute"
	ToolKindThink   ToolKind = "think"
	ToolKindFetch   ToolKind = "fetch"
	ToolKindOther   ToolKind = "other"

	ToolPending    ToolStatus = "pending"
	ToolInProgress ToolStatus = "in_progress"
	ToolCompleted  ToolStatus = "completed"
	ToolFailed     ToolStatus = "failed"
	ToolCancelled  ToolStatus = "cancelled"
	ToolUnknown    ToolStatus = "unknown" // it may have run; nothing recorded how it ended

	ChangeAdd    ChangeKind = "add"
	ChangeDelete ChangeKind = "delete"
	ChangeModify ChangeKind = "modify"
	ChangeMove   ChangeKind = "move"
	ChangeCopy   ChangeKind = "copy"
	ChangeBinary ChangeKind = "binary"

	StepPending    StepStatus = "pending"
	StepInProgress StepStatus = "in_progress"
	StepCompleted  StepStatus = "completed"

	AllowOnce    ApprovalOption = "allow_once"
	AllowAlways  ApprovalOption = "allow_always"
	RejectOnce   ApprovalOption = "reject_once"
	RejectAlways ApprovalOption = "reject_always"

	EscalateNetwork Escalation = "network" // the session's folders, plus network
	EscalateFull    Escalation = "full"    // the whole filesystem, plus network

	// Why a request was raised.
	ReasonSandboxEscalation ApprovalReason = "sandbox_escalation"
	ReasonMCPServer         ApprovalReason = "mcp_server"      // starting one, which runs what the project says to
	ReasonMCPTool           ApprovalReason = "mcp_tool"        // calling one of its tools
	ReasonMCPSampling       ApprovalReason = "mcp_sampling"    // it wants a model to answer it
	ReasonMCPElicitation    ApprovalReason = "mcp_elicitation" // it wants a person to answer it
	ReasonSchedule          ApprovalReason = "schedule"        // a standing permission to run later
	ReasonPolicy            ApprovalReason = "policy"          // a rule says to ask
	ReasonAction            ApprovalReason = "action"          // a browser or computer-use step's consequence
	ReasonPersonOnly        ApprovalReason = "person_only"     // the same, and only a person at a terminal can say yes

	// What a step brings about, lowest first. Unknown is above all of them: a step
	// nobody could classify is treated as the worst it could be.
	ClassRead     ActionClass = "read"     // reading or scrolling a page
	ClassNavigate ActionClass = "navigate" // going to a URL
	ClassDismiss  ActionClass = "dismiss"  // closing a cookie banner or a notice, by a button omni names
	ClassPress    ActionClass = "press"    // ticking a box, choosing an option, or opening a tab or a menu: the page's own controls, which send nothing of their own
	ClassType     ActionClass = "type"     // putting text into a page, which its script can read as it is typed
	ClassDownload ActionClass = "download"
	ClassSubmit   ActionClass = "submit"   // submitting, sending or publishing
	ClassSignIn   ActionClass = "signin"   // signing in, a password or a second factor
	ClassSecurity ActionClass = "security" // a permission, a security setting or a new account
	ClassDelete   ActionClass = "delete"   // deleting data
	ClassPay      ActionClass = "pay"
	ClassCaptcha  ActionClass = "captcha"
	ClassTrade    ActionClass = "trade" // buying or selling stocks, securities or crypto
	ClassUnknown  ActionClass = "unknown"

	TierBrowse   ActionTier = "0" // logged out, an empty profile
	TierAccounts ActionTier = "1" // the project's profile, with sites a person signed in to
	TierAsMe     ActionTier = "2" // the person's own Chrome
	// TierFiles is a step on the session's own files through omni's document worker,
	// such as a script's _doc.read. Its origin is always FilesOrigin.
	TierFiles ActionTier = "files"
	// TierPractice is a step in the practice browser: practice sites on this
	// computer that omni started, with a fresh profile, behind an interceptor that
	// stops anything but a GET before it is sent.
	TierPractice ActionTier = "practice"
	TierUnknown  ActionTier = "unknown"

	// Where a step's data comes from, lowest first, with unknown above them all.
	FlowNone        ActionFlow = "none"         // it carries none
	FlowRequest     ActionFlow = "request"      // the person's own request
	FlowPage        ActionFlow = "page"         // pages of the origin it goes to
	FlowCrossOrigin ActionFlow = "cross-origin" // another origin
	FlowCredential  ActionFlow = "credential"   // a stored password, card or code
	FlowUnknown     ActionFlow = "unknown"

	// Whether a step can be taken back. Unknown is the worst of them.
	UndoYes      Undo = "yes"       // it can, or nothing leaves the browser
	UndoMaybeNot Undo = "maybe_not" // once done, it may not be possible to take back
	UndoNo       Undo = "no"        // it can't
	UndoUnknown  Undo = "unknown"

	// What an exact value in a consequence is.
	ValueTyped       ValueLabel = "typed"        // the text a step types
	ValueAddress     ValueLabel = "address"      // the address a step goes to
	ValueTypedBefore ValueLabel = "typed_before" // text typed on this site earlier, which a submit may send
	ValueControl     ValueLabel = "control"      // what a click lands on: its role and the page's name for it
	ValueSavedAs     ValueLabel = "saved_as"     // the name a download is kept under, in the task's folder

	// How a step ended.
	StepDone     StepOutcome = "done"
	StepFailed   StepOutcome = "failed"   // it was tried, and didn't work
	StepRefused  StepOutcome = "refused"  // omni's rules, or the browser, wouldn't take it
	StepRejected StepOutcome = "rejected" // a person said no, or nobody said yes
	StepStopped  StepOutcome = "stopped"  // the turn was stopped first
	StepUnknown  StepOutcome = "unknown"  // it may have happened: no answer came

	// Why an automatic decision ended a request. A turn's are its notice codes.
	ReasonSessionStopped  ApprovalReason = "session_stopped" // what was running it died
	ReasonTurnCompleted   ApprovalReason = "turn_completed"
	ReasonTurnInterrupted ApprovalReason = "turn_interrupted"
	ReasonTurnFailed      ApprovalReason = "turn_failed"
	ReasonTreeLimit       ApprovalReason = "tree_limit"   // a child's tree ran out of time or budget first
	ReasonPlanExpired     ApprovalReason = "plan_expired" // a browser step's plan expired before anyone answered
	ReasonCutOff          ApprovalReason = "cut_off"      // a person's message sent now cut its call off
	ReasonStopped         ApprovalReason = "stopped"      // the person said no to another step and asked the agent to stop

	ThreadMain     ThreadKind = "main"
	ThreadSubagent ThreadKind = "subagent"
	ThreadSide     ThreadKind = "side" // a helper request; never a thread of its own

	LinkHeader       LinkMethod = "header"
	LinkToolResult   LinkMethod = "tool_result"
	LinkNotification LinkMethod = "notification"
	LinkTaskName     LinkMethod = "task_name"
	LinkPromptMatch  LinkMethod = "prompt_match"

	ConfidenceExact     LinkConfidence = "exact"
	ConfidenceAmbiguous LinkConfidence = "ambiguous" // e.g. sibling prompts were identical
)

// Part types. Other types are open.
const (
	PartText = "text"
	// PartArtifact is a client's reference to a file it uploaded. It only exists in
	// input: what the log holds is a PartText the daemon wrote, with Artifact set.
	PartArtifact = "artifact"
)

// Part is one block of message content. A text part with Artifact set stands for an
// attached file: Text is the daemon's own note telling the model where its copy is,
// which a client shows as the file rather than as something anyone said.
type Part struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	Artifact *Artifact `json:"artifact,omitempty"`
	// Image is set on an attached picture, which goes to the model with the note.
	Image *Image `json:"image,omitempty"`
}

// Artifact is a file attached to a session, as the log knows it. Name is what the
// person's client called it, cleaned up, and nothing in it is a daemon fact. Session
// is the session that holds the copy, which a fork's copied entries keep. There is
// no path here: where it came from was never the daemon's to know, and where the
// copy is follows from Session and ID. In input only ID is set.
type Artifact struct {
	// HasMacros marks macro-enabled documents; omni never executes their macros.
	HasMacros bool `json:"hasMacros,omitempty"`
	// Encrypted marks a PDF that is encrypted. Most open with no password; one that
	// needs a password is asked of the person when the agent reads it.
	Encrypted bool       `json:"encrypted,omitempty"`
	ID        ArtifactID `json:"id"`
	Session   SessionID  `json:"session,omitempty"`
	Name      string     `json:"name,omitempty"`
	Size      int64      `json:"size,omitempty"`
	MediaType string     `json:"mediaType,omitempty"`
	SHA256    string     `json:"sha256,omitempty"`
}

// UserMessage is input to a session.
type UserMessage struct {
	// Hop is the daemon-owned depth of peer or parent input; absent means zero.
	Hop     int64         `json:"hop,omitempty"`
	Content []Part        `json:"content"`
	Source  MessageSource `json:"source"`
	// Mode is when it reaches the model; absent is ModeSteer.
	Mode InputMode `json:"mode,omitempty"`
}

// Now reports whether the message cuts in: a person's, sent with ModeNow.
func (m UserMessage) Now() bool { return m.Mode == ModeNow && m.Source == SourceHuman }

// AssistantMessage is model output.
type AssistantMessage struct {
	Content []Part       `json:"content"`
	Phase   MessagePhase `json:"phase,omitempty"`
}

// Reasoning is the provider's summary of its reasoning, when it gives one.
type Reasoning struct {
	Summary string `json:"summary"`
}

// ToolCall records a tool call by a native or wrapped agent. ToolKind, Title
// and Locations let a client render any tool without switching on its name.
// A call's progress is new entries with the same Item.ID, each a whole
// ToolCall, so the result arrives as RawOutput on the entry that completes it.
type ToolCall struct {
	ToolCallID    ToolCallID      `json:"toolCallId"`
	Tool          string          `json:"tool"` // raw tool name
	ToolKind      ToolKind        `json:"toolKind"`
	Title         string          `json:"title"` // what a client shows
	Locations     []Location      `json:"locations,omitempty"`
	Status        ToolStatus      `json:"status"`
	RawInput      json.RawMessage `json:"rawInput,omitempty"`
	RawOutput     json.RawMessage `json:"rawOutput,omitempty"`
	StartedAtMs   int64           `json:"startedAtMs,omitempty"`
	CompletedAtMs *int64          `json:"completedAtMs,omitempty"`
	// Images are what a finished call showed the model. RawOutput says so in words too.
	Images []Image `json:"images,omitempty"`
	// Capture is set when what the call brought back is a capture: a browser's page
	// text or snapshot. The text is kept apart from the log, for a short time, and
	// RawOutput holds only omni's words saying so. See Capture.
	Capture *Capture `json:"capture,omitempty"`
	// Process is what the call started, for whoever has to find it after the
	// process that ran the call has died.
	Process *ProcessRef `json:"process,omitempty"`
	// Seen is the file a read showed the model, by its hash, so a new daemon knows
	// the read happened and an edit after a restart needs no second read.
	Seen *FileSeen `json:"seen,omitempty"`
}

// FileSeen is a file as a read found it: its absolute path and the hash of all of
// it, in the form a Diff's hashes take. It never holds the file's text.
type FileSeen struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

// Image is a picture a tool call showed the model, as the log knows it. The bytes are
// kept beside the log, by digest, in the store of Session: a fork's copied entries
// keep that, so they still find them.
type Image struct {
	MediaType string    `json:"mediaType"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	Session   SessionID `json:"session,omitempty"`
	// Capture marks a picture of a page, which is kept with the session's captures,
	// for a short time, and reaches only the session that took it.
	Capture bool `json:"capture,omitempty"`
}

// Capture is what a browser showed omni of a page, as the log knows it: never the
// text itself. Page text, snapshots and screenshots are the most private things a
// session holds, so they are marked where they come in, kept apart from the log
// beside it, by digest, in the store of Session, and removed after the capture
// retention (sessions.capture_retention_days). Only the session that took one sends
// it to its model: a fork's copied entries don't, and a client that doesn't hold the
// capture grant never gets one.
type Capture struct {
	SHA256  string    `json:"sha256"`
	Size    int64     `json:"size"`
	Session SessionID `json:"session,omitempty"`
}

// ProcessRef identifies a process group across a crash. A pid can be reused, so
// Start, which is opaque and only compared, says whether the leader now holding
// that pid is the one that was started. Boot, as opaque, names the boot it was
// started in: a start time can come round again after a reboot (Linux counts it
// from boot), so a ref from another boot names nothing now running. Mark, as
// opaque, is the label the sandbox put on every process the command started, which
// finds them once they have left the group: see tools.Command.Mark.
type ProcessRef struct {
	PGID  int    `json:"pgid"`
	Start string `json:"start"`
	Boot  string `json:"boot,omitempty"`
	Mark  string `json:"mark,omitempty"`
}

// Location is a place in the workspace that a tool call touches.
type Location struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// Diff is the set of file changes made by a tool call, or with no ToolCallID, by
// all of a turn's calls together.
type Diff struct {
	ToolCallID ToolCallID   `json:"toolCallId,omitempty"`
	Changes    []FileChange `json:"changes"`
}

// FileChange is one file's part of a Diff.
type FileChange struct {
	Path   string     `json:"path"`
	Change ChangeKind `json:"change"`
	// From is where a moved file was: Path is where it is now. Only for ChangeMove,
	// which has no patch, since the file is the same to the byte. For ChangeCopy it is
	// the file the turn left as it was, whose bytes the new one has.
	From    string `json:"from,omitempty"`
	OldHash string `json:"oldHash,omitempty"`
	NewHash string `json:"newHash,omitempty"`
	Patch   string `json:"patch,omitempty"`
	Added   int    `json:"added,omitempty"`
	Removed int    `json:"removed,omitempty"`
	// Omitted counts semantic changes excluded by the Office diff budget.
	Omitted int `json:"omitted,omitempty"`
	// Binary says the file isn't text, such as a picture, so it has no patch. A change
	// to one in place is ChangeBinary; one added, deleted, moved or copied keeps that
	// kind, and says it here.
	Binary bool `json:"binary,omitempty"`
}

// Todo is the session's whole todo list, replaced each time.
type Todo struct {
	Steps []TodoStep `json:"steps"`
}

// TodoStep is one line of a Todo.
type TodoStep struct {
	Text   string     `json:"text"`
	Status StepStatus `json:"status"`
	TaskID TaskID     `json:"taskId,omitempty"`
}

// ApprovalRequest asks a client to decide on something the session wants to
// do. ApprovalID is separate from ToolCallID because not every subject is a
// tool call.
type ApprovalRequest struct {
	ApprovalID ApprovalID `json:"approvalId"`
	ToolCallID ToolCallID `json:"toolCallId,omitempty"`
	TaskID     TaskID     `json:"taskId,omitempty"`
	Subject    Subject    `json:"subject"`
	Title      string     `json:"title"`
	// ReasonCode is why the daemon asked, in its own words.
	ReasonCode ApprovalReason `json:"reasonCode,omitempty"`
	// Justification is why the agent says it needs this. It is a model's text, so
	// it proves nothing, whatever it looks like.
	Justification string           `json:"justification,omitempty"`
	Options       []ApprovalOption `json:"options"`
	ExpiresAtMs   *int64           `json:"expiresAtMs,omitempty"`
	// Wake is set on an approval to wake a fork of the session to answer a peer's
	// question that waits on its log (subject type "wake"). Every field is a daemon
	// fact: the paired peer, its pinned key, and the question's item on this log.
	Wake *WakeRef `json:"wake,omitempty"`
	// Question and Summary are what the person is asked, in omni's words: a question
	// by kind, and one plain line of what a yes would do (internal/describe). omni
	// works both out from the Subject when the request is asked, never from Title or
	// Justification; a client shows them as omni's, over the exact Subject.
	Question string `json:"question,omitempty"`
	Summary  string `json:"summary,omitempty"`
	// Described says Summary says what the step does. Without it, Summary says omni
	// can't, and the exact command is all there is to go by.
	Described bool `json:"described,omitempty"`
}

// Subject is what an approval is about. Type is open: "tool", "message" and
// "ask" exist today, and an "ask" carries a ResponseSchema.
type Subject struct {
	Type    string `json:"type"`
	Tool    string `json:"tool,omitempty"`
	Command string `json:"command,omitempty"`
	// Escalation is what allowing this grants. It is a daemon fact: a client can
	// show it in its own voice, unlike anything in Title or Justification.
	Escalation Escalation `json:"escalation,omitempty"`
	// Hosts are what a yes opens to the session's commands from now on, as host:port,
	// each spelled and checked by omni's egress proxy. A daemon fact.
	Hosts []string `json:"hosts,omitempty"`
	// Unasked is how many files steps nobody was asked about have left in the
	// session's own unasked folder, set on a command's question when there are any:
	// a command a person allows can run or read them, and what they do isn't shown.
	// A daemon fact, counted when the question is asked; it names no file, as the
	// names were chosen by what the session read.
	Unasked int `json:"unasked,omitempty"`
	// Source is who's asking, when that isn't the session: mcp:<server>. It is a
	// daemon fact as well, so a client can say so in its own voice.
	Source string `json:"source,omitempty"`
	// Action is what a browser or computer-use step would do, in the daemon's terms.
	// Every field is a daemon fact, and a request that has one takes its title from
	// it alone: see policy.Prompt.
	Action *Action `json:"action,omitempty"`
	// Consequence is what a step with an Action would bring about, as omni words it.
	Consequence *Consequence `json:"consequence,omitempty"`
	// Document is what a document edit would change, worked out by omni's document
	// worker on a private copy before the person is asked. omni sets it, never the
	// model; but its Patch is the document's own words, so a client shows it as
	// content, never as omni's.
	Document *DocumentPreview `json:"document,omitempty"`
	// Schedule is what a schedule a session asks to set up comes to, in omni's words,
	// set only on that ask.
	Schedule *ScheduleTerms `json:"schedule,omitempty"`
	// Wrapped says the step is a wrapped agent's own tool (Claude Code's, Codex's),
	// which omni only passes on: a tool of its that shares a name with one of omni's
	// ("edit", "trash") is not omni's, and isn't said in omni's words for it.
	Wrapped bool `json:"wrapped,omitempty"`
	// Server is what omni worked out about an MCP server it is asked to start or
	// connect to, set only for that.
	Server         *ServerStart    `json:"server,omitempty"`
	ResponseSchema json.RawMessage `json:"responseSchema,omitempty"`
	// FieldOrder is the order the asker listed ResponseSchema's properties in. An
	// object doesn't keep one once it has been decoded, in omni or in a client.
	FieldOrder []string `json:"fieldOrder,omitempty"`
}

// ScheduleTerms is a schedule a session asks to set up, as a person is told of it.
// When is omni's own words for its timetable and end ("every Monday at 09:00, until
// Monday 18 January 2027"). The rest is the agent's words, exactly as the schedule
// keeps them, which a client shows quoted: Title, the short name it gave it; Prompt,
// what each run is given; Check, the command run first each time; and Cron, the exact
// timetable of one that repeats.
type ScheduleTerms struct {
	When   string `json:"when"`
	Title  string `json:"title,omitempty"`
	Prompt string `json:"prompt"`
	Check  string `json:"check,omitempty"`
	Cron   string `json:"cron,omitempty"`
	// Where, Limits, Watch and Awake are omni's own words for the rest of what a yes
	// agrees to: which session each run goes into, how long and how much a run can use,
	// what the command run first decides (empty where there is none), and when it runs.
	Where  string `json:"where,omitempty"`
	Limits string `json:"limits,omitempty"`
	Watch  string `json:"watch,omitempty"`
	Awake  string `json:"awake,omitempty"`
}

// ServerStart is an MCP server as omni found it before asking to start one. omni
// works each field out, but Dir and Host come from a settings file a repository may
// have written, so a client shows them quoted, as it shows Command.
type ServerStart struct {
	// Origin is where the server is configured: ServerOriginProject or ServerOriginUser.
	Origin string `json:"origin"`
	// Dir is where a command starts, when its entry names a folder. Empty is omni's
	// own: the root of the filesystem, which nothing a session does can change.
	Dir string `json:"dir,omitempty"`
	// DirWritable says the session can write Dir, so it could leave there what the
	// server's program looks for where it starts.
	DirWritable bool `json:"dirWritable,omitempty"`
	// Host is a URL's host as DNS spells it, an international name in punycode.
	Host string `json:"host,omitempty"`
	// Place is where Host is: ServerPlaceLoopback, ServerPlacePrivate or
	// ServerPlacePublic. A connection that would go anywhere nearer is refused.
	Place string `json:"place,omitempty"`
	// LookAlike, if set, says why Host could pass for another name, as omni words it.
	LookAlike string `json:"lookAlike,omitempty"`
}

const (
	ServerOriginProject = "project"
	ServerOriginUser    = "user"

	ServerPlaceLoopback = "loopback"
	ServerPlacePrivate  = "private"
	ServerPlacePublic   = "public"
)

// Action is one browser or computer-use step, as policy rules on it and as a person
// is asked about it. Nothing here is a page's or a model's words: the daemon works
// each field out for itself, and one it can't is unknown.
// FilesOrigin is where a TierFiles step acts: the session's own files, which have no
// site. It is no http or https origin, so no browser step can have it.
const FilesOrigin = "file://"

type Action struct {
	// Origin is where the step acts, as scheme://host[:port], or FilesOrigin.
	Origin string      `json:"origin"`
	Tier   ActionTier  `json:"tier"`
	Class  ActionClass `json:"class"`
	Flow   ActionFlow  `json:"flow"`
}

// Consequence is what a step would bring about, as a person is asked about it. omni
// words every sentence here from the step's Action and fixed text (policy.Prompt),
// and keeps them as fields so that any client can lay them out, or word them in its
// own voice from the fields beside them. Nothing a page says reaches it, and nothing a
// model says does either, except as Values: exact values, which a client shows as
// values, quoted, under its own label for each.
type Consequence struct {
	// Summary is what happens and where, in one sentence: "Pay on https://shop.example".
	Summary string `json:"summary"`
	// Site is the origin the step acts on, or omni's words for one it couldn't read.
	Site string `json:"site"`
	// Inside is the origin of the page around the frame the step acts in, when that
	// frame is another site's: Site is the frame's.
	Inside string `json:"inside,omitempty"`
	// Frame is the origin of the frame a download's link is in, when that frame is
	// another site's than the page around it (Inside): Site is where the file comes from.
	Frame string `json:"frame,omitempty"`
	// SendsTo is another origin that what the step sends goes to.
	SendsTo string `json:"sendsTo,omitempty"`
	// Unasked is how many steps omni took on Site without asking, under the person's
	// yes to it, before a step that sends: what those ticked, chose and typed may go
	// with it. A count, never the page's names for what they pressed.
	Unasked int `json:"unasked,omitempty"`
	// Browser is which browser, and so whose sign-ins, in omni's words.
	Browser string `json:"browser"`
	// Data is where what the step carries comes from, in omni's words.
	Data string `json:"data,omitempty"`
	Undo Undo   `json:"undo"`
	// UndoText is Undo, in omni's words.
	UndoText string `json:"undoText"`
	// PersonOnly says only a person at a terminal of their own can say yes.
	PersonOnly bool `json:"personOnly,omitempty"`
	// Values are the exact values the step uses, cut to fit. A typed text is left out
	// of them, as is an address's query and fragment: the log is kept and sent to
	// clients that hold no capture grant, and a typed text may be a secret.
	Values []ConsequenceValue `json:"values,omitempty"`
	// Detail is where the exact values are kept, as a capture: a JSON list of
	// ConsequenceValue with the typed texts and the whole addresses. Only a client
	// that holds the capture grant is given it, and reads it as it reads any capture.
	Detail *Capture `json:"detail,omitempty"`
	// Grants says a yes also covers more steps of the same kind, for the rest of the
	// session: site, going to that site's front page and the links its pages offer,
	// and typing the person's own words there. Only the daemon sets it, and the
	// question says so in omni's words.
	Grants ConsequenceGrant `json:"grants,omitempty"`
}

// ConsequenceGrant is what a yes to a browser step covers beyond the step itself.
type ConsequenceGrant string

const (
	GrantSite ConsequenceGrant = "site"
)

// DocumentPreview is a document edit as it would land, made on a private copy that
// nothing in the session's files can see, so a person can judge it before saying
// yes. A yes puts exactly that copy in place, and only if the document still has
// the hash it had when the preview was made.
type DocumentPreview struct {
	// Path is the document the edit saves to, relative to the session's working
	// tree when it is inside it.
	Path string `json:"path"`
	// Source is the document the edits were made to, when they are saved
	// somewhere else (omni doc edit --out).
	Source string `json:"source,omitempty"`
	// New says nothing is at Path yet: the preview compares with Source.
	New bool `json:"new,omitempty"`
	// Before is the hash of what is at Path now, After the hash of what a yes puts there.
	Before string `json:"before,omitempty"`
	After  string `json:"after"`
	// Patch is the change as `omni doc diff` prints it: each changed item of the
	// document's view, its anchor, and any text a reader wouldn't see quoted after a
	// [label]. It is the document's content, which may be hostile: a client shows
	// it verbatim as data, never as a sentence of omni's.
	Patch string `json:"patch"`
	// Changes is how many changes there are, Omitted how many of them Patch leaves out.
	Changes int `json:"changes"`
	Omitted int `json:"omitted,omitempty"`
	// Cut says Patch stops short of the whole change: Omitted changes are missing,
	// or it was cut to fit.
	Cut bool `json:"cut,omitempty"`
	// Cells is the whole change again as a workbook's cells, set only when that is
	// all of it: every change is a cell's value, none is left out, cut or hidden. It
	// lets a question show a table's change in a form that fits. Sheet names and
	// values are the document's words, which a client shows quoted, as Patch.
	Cells []DocumentCell `json:"cells,omitempty"`
}

// DocumentCell is one cell a document edit changes: its value before and after,
// with nil for an empty cell.
type DocumentCell struct {
	Sheet  string     `json:"sheet"`
	Cell   string     `json:"cell"`
	Before *CellValue `json:"before,omitempty"`
	After  *CellValue `json:"after,omitempty"`
}

// CellValue is what a cell holds: its kind in omni's words (CellText, CellNumber,
// CellBool, CellFormula, or the engine's own name for another), and the value
// exactly, a formula with its "=".
type CellValue struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// The kinds of value a cell can hold that a question names.
const (
	CellText    = "text"
	CellNumber  = "number"
	CellBool    = "bool"
	CellFormula = "formula"
)

// ConsequenceValue is one exact value a step uses. Label is omni's; Value may be a
// model's words, which is why a client shows it as a value and never as a sentence.
type ConsequenceValue struct {
	Label ValueLabel `json:"label"`
	Value string     `json:"value"`
	// Cut is how many characters of the value were left out at its end, to fit; a
	// value cut short is never shown as if it were whole.
	Cut int `json:"cut,omitempty"`
}

// Activity is a browser or computer-use step as it ended, for the activity log a
// person reads afterwards. Every field is the daemon's own: Text is worded from
// Action, Outcome and fixed text (policy.Did), never from a page or a model.
type Activity struct {
	ToolCallID ToolCallID  `json:"toolCallId"`
	Tool       string      `json:"tool"`
	Action     Action      `json:"action"`
	Outcome    StepOutcome `json:"outcome"`
	// Asked says a person was asked first.
	Asked bool   `json:"asked,omitempty"`
	Text  string `json:"text"`
}

// DocumentCheck is what omni's guard found in the Office files a turn changed,
// however they were changed: whether each still opens, what it lost that it had
// before the turn, and whether its formulas' saved values are right. The guard
// only reports; it never changes a file. Every sentence is omni's own; Items may
// carry a document's words (a sheet or table name), quoted and cut.
type DocumentCheck struct {
	// Turn is the turn whose changes were checked.
	Turn  TurnID         `json:"turn"`
	Files []DocumentFile `json:"files"`
	// Added is the files the turn's calls made that weren't there before it, of any
	// kind, relative to the working tree: what the model is asked to look over for
	// working copies and scratch it left in the person's folder.
	Added []string `json:"added,omitempty"`
}

// DocumentFile is one file's check.
type DocumentFile struct {
	// Path is relative to the session's working tree.
	Path string `json:"path"`
	// Opens says it passed omni's own check and reopened in the document engine.
	Opens bool `json:"opens"`
	// New says there was no file before the turn to compare it with.
	New bool `json:"new,omitempty"`
	// Formulas is how many formula cells two engines recalculated.
	Formulas int               `json:"formulas,omitempty"`
	Findings []DocumentFinding `json:"findings,omitempty"`
}

// DocumentFinding is one thing a check caught.
type DocumentFinding struct {
	// Kind is what was caught: not_opened, dropped, lost_parts, removed_text,
	// added_macros, added_links, empty_values, stale_values, disagreement or
	// not_checked.
	Kind string `json:"kind"`
	// Feature is what was dropped, such as "comments" or "tables".
	Feature string   `json:"feature,omitempty"`
	Count   int      `json:"count,omitempty"`
	Items   []string `json:"items,omitempty"`
	// Recalculate says recalculating the workbook would put it right.
	Recalculate bool   `json:"recalculate,omitempty"`
	Text        string `json:"text"`
}

// ApprovalDecision answers an ApprovalRequest.
type ApprovalDecision struct {
	ApprovalID  ApprovalID     `json:"approvalId"`
	Decision    ApprovalOption `json:"decision"`
	By          string         `json:"by"`
	IsAutomatic bool           `json:"isAutomatic"`
	// ReasonCode says why an automatic decision was made.
	ReasonCode ApprovalReason `json:"reasonCode,omitempty"`
	// Response is the answer to an "ask", in the shape its ResponseSchema gives. It
	// goes to whoever asked, and never into the conversation.
	Response json.RawMessage `json:"response,omitempty"`
	// Message is what the person said to the agent with a no: why, or what to do
	// instead. Only a no carries one, and only from a client on this device that no
	// session started, so the agent hears it as the person's.
	Message string `json:"message,omitempty"`
	// Stop says the person, with this no, asked the agent to stop trying: the native
	// loop runs nothing more in the turn and has the model answer them in words. Only
	// a no carries it, from the same clients as Message, and only for a native session
	// that is nobody's child, where omni's own loop can hold to it.
	Stop bool `json:"stop,omitempty"`
	// Confirmed says the person allowed this in omni's own dialog. Only the daemon
	// sets it, when it asked them there; a client can't.
	Confirmed bool `json:"confirmed,omitempty"`
}

// MaxDecisionMessage is the most a person's words with a no can take.
const MaxDecisionMessage = 2000

// Said is what a no tells the agent, as sentences to add to the refusal it reads: what
// the person said with it, if anything, and what a no means. It is "" for a yes, and
// for a no omni gave when nobody answered.
//
// What a no means is said here, where the agent reads it as it happens, rather than in
// every request's instructions: a model told only that one step was refused has gone on
// looking for another way round it, as far as a request for full access to the machine.
func (d ApprovalDecision) Said() string { return SaidOnce([]ApprovalDecision{d}) }

// SaidOnce is Said of several nos to one step, such as a command's hosts asked about
// one by one: each different thing the person said with them, and then what a no
// means, once. A stop in any of them is the meaning said.
func SaidOnce(ds []ApprovalDecision) string {
	var said string
	var heard, stop bool
	seen := map[string]bool{}
	for _, d := range ds {
		if (d.Decision != RejectOnce && d.Decision != RejectAlways) || d.IsAutomatic {
			continue
		}
		heard, stop = true, stop || d.Stop
		if d.Message != "" && !seen[d.Message] {
			seen[d.Message] = true
			said += " The person said: \u201c" + d.Message + "\u201d"
		}
	}
	switch {
	case stop:
		return said + " " + StoppedText
	case heard:
		return said + " " + RefusedText
	}
	return ""
}

// RefusedText is what the agent reads of any no a person gave.
const RefusedText = "A no is about what you were trying to do, not only this step: don't look for another way to do it. " +
	"If the person said what to do instead, do that; if not, stop and tell them plainly what you couldn't do."

// StoppedText is what the agent reads of a no that asked it to stop.
const StoppedText = "The person asked you to stop: don't try anything else, and don't look for another way to do this."

// DecidedByOmni is the By of a decision no client made. A client's identity is
// never this: the daemon builds it as the name's length, the name and the ID
// (such as "7:omni-cli:ab12"), so it always has a length and an ID, and
// daemon.hello refuses a client whose name is this in any case or padding.
const DecidedByOmni = "omni"

// Expired ends a request nobody will answer now, which is never a yes.
func Expired(id ApprovalID, why ApprovalReason) ApprovalDecision {
	return ApprovalDecision{ApprovalID: id, Decision: RejectOnce, By: DecidedByOmni, IsAutomatic: true, ReasonCode: why}
}

// PeerMessage is a message from another agent. Authority is issued by the
// daemon, never claimed by the peer, and so is Urgent: that it may interrupt the
// turn it finds running. A request for that in Body counts for nothing here.
type PeerMessage struct {
	// PeerKey is the paired device's authenticated fingerprint, set by remote
	// admission. Local and older messages leave it empty.
	PeerKey string `json:"peerKey,omitempty"`
	// Hop is daemon-owned causal depth, independent of anything in Body.
	Hop       int64           `json:"hop,omitempty"`
	From      string          `json:"from"`
	Type      string          `json:"type"`
	Body      json.RawMessage `json:"body"`
	Authority string          `json:"authority"`
	Urgent    bool            `json:"urgent,omitempty"`
	// Quiet is the daemon's to say too: this starts no turn, and goes in with whatever
	// next does.
	Quiet bool `json:"quiet,omitempty"`
	// SenderTainted is the daemon's to say, from the sender's log. The session it
	// lands on is tainted before it is there to be read.
	SenderTainted bool `json:"senderTainted,omitempty"`
	// Schedule says a schedule sent this, and it is the daemon's word on whose it is.
	Schedule *ScheduleFiring `json:"schedule,omitempty"`
	// Grant is the daemon's word on what its owner's policy lets the recipient do for
	// a session on another device that asked for something: set only when a rule
	// allowed a request. A peer's message with none is information.
	Grant *MessageGrant `json:"grant,omitempty"`
}

// MessageGrant is what a rule allowed a request from another device to have done.
// The type is the message's own; nothing here is the sender's to say but Topic, which
// the rule matched and the daemon cleaned.
type MessageGrant struct {
	Topic string `json:"topic,omitempty"`
	// Source is where the rule that allowed it is: a file and line, never the rule.
	Source string `json:"source"`
}

// ScheduleFiring is what a firing says of itself. Who wrote a prompt never changes,
// and it is on the log so that no client has to take a schedule's word for it.
type ScheduleFiring struct {
	ID     string `json:"id"`
	SlotMs int64  `json:"slotMs"` // the time it was for
	// LateMs is how long after that it fired, if that is worth saying.
	LateMs int64 `json:"lateMs,omitempty"`
	// WrittenBy is the session that wrote the prompt, or the client of the person who did.
	WrittenBy      string `json:"writtenBy"`
	WrittenByAgent bool   `json:"writtenByAgent,omitempty"`
	// ApprovedBy is the client of the person who approved it. It is empty for a short
	// one-shot a session set with a person there, the one case that takes no approval.
	ApprovedBy string `json:"approvedBy,omitempty"`
	// Check is what a watch's check found, which is why this fired.
	Check *ScheduleCheck `json:"check,omitempty"`
}

// ScheduleCheck is what a watch's check found. Output has been redacted and cut to fit,
// and it is a command's output, so nothing here is anyone's request.
type ScheduleCheck struct {
	ExitCode    int    `json:"exitCode"`
	Output      string `json:"output"`
	OutputBytes int64  `json:"outputBytes"` // as redacted, before it was cut
}

// Task states. States are open, so a client must treat one it doesn't know as
// still live. These are the ones omni writes.
const (
	TaskRunning   TaskState = "running"
	TaskCompleted TaskState = "completed"
	TaskFailed    TaskState = "failed"
	TaskCancelled TaskState = "cancelled"
	TaskKilled    TaskState = "killed" // by a signal, or at the limit of its lifetime
	TaskLost      TaskState = "lost"   // nothing recorded how it ended
)

// TaskFinished reports whether a task state means the task is over.
func TaskFinished(state TaskState) bool {
	switch state {
	case TaskCompleted, TaskFailed, TaskCancelled, TaskKilled, TaskLost:
		return true
	}
	return false
}

// Task is a state change of a background task. The task's own kind is
// taskKind on the wire, because "kind" is the item's.
type Task struct {
	TaskID    TaskID    `json:"taskId"`
	TaskKind  string    `json:"taskKind"`
	State     TaskState `json:"state"`
	SessionID SessionID `json:"sessionId,omitempty"`
	// ExitCode and Signal say how a process ended, once it has.
	ExitCode *int   `json:"exitCode,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

// ChildSession links to a nested session.
type ChildSession struct {
	SessionID  SessionID  `json:"sessionId"`
	ToolCallID ToolCallID `json:"toolCallId"`
	State      ChildState `json:"state"`
	// Artifacts is what the child's result will carry whatever it does, on the link
	// that first names it, so that a restart can't lose them.
	Artifacts []string `json:"artifacts,omitempty"`
}

// The states of a ChildSession. One that has finished has its Result's status.
const (
	ChildRunning  ChildState = "running"
	ChildDetached ChildState = "detached" // its parent ended first; it goes on by itself
)

// What of a background child's starts a turn in its parent, as a ParentRef's Wake.
const (
	WakeOnResult = "on_result" // its result, or a question
	WakeOnEvent  = "on_event"  // anything it sends
	WakeSilent   = "silent"    // nothing: it waits for the parent's next turn
)

// Result is a child session's final result. It is on the child's log and its
// parent's, where SessionID and ToolCallID say which child and which call.
type Result struct {
	Summary    string       `json:"summary"`
	Artifacts  []string     `json:"artifacts,omitempty"`
	Status     ResultStatus `json:"status"`
	SessionID  SessionID    `json:"sessionId,omitempty"`
	ToolCallID ToolCallID   `json:"toolCallId,omitempty"`
}

// The statuses of a Result.
const (
	ResultCompleted   ResultStatus = "completed"
	ResultFailed      ResultStatus = "failed"
	ResultInterrupted ResultStatus = "interrupted"
	ResultCancelled   ResultStatus = "cancelled"
	ResultOverBudget  ResultStatus = "over_budget" // its tree's limits stopped it
	// Its turn ended, but not with an answer: the summary says what there is.
	ResultCutOff   ResultStatus = "cut_off"   // its answer stopped early, at its output limit or for another reason
	ResultRefused  ResultStatus = "refused"   // the model refused to answer
	ResultNoAnswer ResultStatus = "no_answer" // its last response was empty, after a tool result
)

// ModelCall records one model request. Bodies are stored by reference, never
// inline.
//
// ThreadID is the thread the request belongs to, as observed on the wire, so a
// wrapped agent's subagents can be told apart. A wrapped agent often reveals
// which tool call spawned a thread only after the thread has started, so Link
// starts partial or absent and is filled in by a later entry with the same
// Item.ID: the same latest-wins update that moves a tool call along.
//
// A wrapped session writes one entry when the request goes out and another with
// the same Item.ID when the response ends, so a call a kill cut short still
// shows. ResponseRef, Status and Flags arrive with the second. Refs to a wrapped
// session's bodies are paths relative to the session directory.
type ModelCall struct {
	Model      string      `json:"model"`
	PrefixHash string      `json:"prefixHash,omitempty"`
	ThreadID   ThreadID    `json:"threadId"`
	ThreadKind ThreadKind  `json:"threadKind"`
	BodyRef    BlobRef     `json:"bodyRef"`
	Link       *ThreadLink `json:"link,omitempty"`

	ResponseRef BlobRef `json:"responseRef,omitempty"`
	Status      int     `json:"status,omitempty"`
	// Gateway names the gateway a native session sent this to, if it did. A session
	// holds no other record of it, and it's how a session finds out its gateway has gone.
	Gateway string `json:"gateway,omitempty"`
	// Flags say why the call's record can't be taken at face value. They are the
	// ledger's: "dropped_frames" means response bytes were lost, and
	// "body_not_durable" that BodyRef may not have survived a power loss, and
	// "response_not_durable" the same of ResponseRef.
	Flags []string `json:"flags,omitempty"`
	// QueueMs is how long the request waited for model capacity before it was sent.
	QueueMs int64 `json:"queueMs,omitempty"`

	// PrefixParts and ProjectionVersion say what PrefixHash was made from, so a
	// later request whose hash differs can name what changed. Only a native
	// session has them.
	PrefixParts       []PrefixPart `json:"prefixParts,omitempty"`
	ProjectionVersion int          `json:"projectionVersion,omitempty"`
}

// PrefixPart is the hash of one component of a request's frozen prefix, such
// as the system prompt or one tool.
type PrefixPart struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

// ContextPrefix is the frozen start of every request a native session sends.
// It is in the log so that the log alone decides a request's bytes, including
// after a restart under a newer build. A later one replaces it, which breaks
// the prompt cache, so Reason has to say why.
type ContextPrefix struct {
	Family            string           `json:"family"`
	Model             string           `json:"model"`
	System            string           `json:"system"`
	Tools             []ToolDefinition `json:"tools"`
	Params            json.RawMessage  `json:"params,omitempty"` // other request fields, as a JSON object
	CacheKey          string           `json:"cacheKey,omitempty"`
	ProjectionVersion int              `json:"projectionVersion"`
	Reason            string           `json:"reason,omitempty"`
	Images            *bool            `json:"images,omitempty"` // whether the model takes images, if config said
}

// ToolDefinition is a tool as the model is told about it.
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ModelOutput is a finished response in its provider's own shape, which is
// what the next request has to echo: it holds thinking signatures and encrypted
// reasoning that nothing else can rebuild. AssistantMessage and Reasoning are
// the same response for people to read.
type ModelOutput struct {
	Family string            `json:"family"`
	Items  []json.RawMessage `json:"items"`
}

// Tombstone is what is left of an entry whose content was removed, such as one a
// secret got into. It is written over the entry where it stands, so the entry
// keeps its seq, its envelope and its item's ID, and nothing that counts or
// points at entries moves. Of is the kind it was, and Hash the entry's whole line
// as it was, as "sha256:" and hex, for anyone who kept a copy to check it against.
// Either can be absent when the entry was too small to hold it: the session's
// record of its tombstones always has both. A reader that folds by item ID sees a
// tombstone as the item's latest state and shows nothing of what it was.
type Tombstone struct {
	Of   Kind   `json:"of,omitempty"`
	Hash string `json:"hash,omitempty"`
}

// ThreadLink ties a child thread to the thread and tool call that spawned it.
type ThreadLink struct {
	ParentSession SessionID      `json:"parentSession"`
	ParentThread  ThreadID       `json:"parentThread"`
	ChildThread   ThreadID       `json:"childThread"`
	SpawnCallID   ToolCallID     `json:"spawnCallId,omitempty"`
	SpawnTool     string         `json:"spawnTool,omitempty"` // raw tool name, e.g. "Agent" or "spawn_agent"
	SubagentType  string         `json:"subagentType,omitempty"`
	AgentName     string         `json:"agentName,omitempty"`
	Method        LinkMethod     `json:"linkMethod"`
	Confidence    LinkConfidence `json:"confidence"`
	ResolvedAtSeq uint64         `json:"resolvedAtSeq,omitempty"` // the parent log's entry that settled it
}

// Usage reports tokens and cost. Throughout, a missing field means unknown,
// which is different from zero: a subscription session has tokens and no
// Cost.
type Usage struct {
	Scope   string        `json:"scope"`
	Models  []ModelUsage  `json:"models,omitempty"`
	Context *ContextUsage `json:"context,omitempty"`
	Cost    *Cost         `json:"cost,omitempty"`
	// Schemas is what tool definitions cost, by where they came from.
	Schemas []SchemaUsage `json:"schemas,omitempty"`
}

// SchemaUsage is what one source of tool definitions adds to a session. Sizes are
// measured in bytes as sent, because a token count for text no model has been
// charged for could only be a guess. Each is a known zero when it says zero.
type SchemaUsage struct {
	Source string `json:"source"` // such as mcp:github
	Tools  int    `json:"tools"`
	// CatalogBytes is all its definitions: what loading them up front would cost.
	CatalogBytes int64 `json:"catalogBytes"`
	// NameBytes is its tool names, which go in the context while it runs.
	NameBytes int64 `json:"nameBytes"`
	// LoadedBytes is the definitions the model asked for and got.
	LoadedBytes int64 `json:"loadedBytes"`
}

// ModelUsage is one model's share of a Usage.
type ModelUsage struct {
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	InputTokens      *int64 `json:"inputTokens,omitempty"`
	OutputTokens     *int64 `json:"outputTokens,omitempty"`
	CacheReadTokens  *int64 `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens *int64 `json:"cacheWriteTokens,omitempty"`
	ReasoningTokens  *int64 `json:"reasoningTokens,omitempty"`

	// The cache writes by lifetime, which price differently: 5m and 1h on
	// Anthropic, 30m and 12h on OpenAI.
	CacheWrite5mTokens  *int64 `json:"cacheWrite5mTokens,omitempty"`
	CacheWrite1hTokens  *int64 `json:"cacheWrite1hTokens,omitempty"`
	CacheWrite30mTokens *int64 `json:"cacheWrite30mTokens,omitempty"`
	CacheWrite12hTokens *int64 `json:"cacheWrite12hTokens,omitempty"`

	// ServiceTier, Speed and InferenceGeo are the provider's words for how the
	// call was served, which a price depends on.
	ServiceTier  string `json:"serviceTier,omitempty"`
	Speed        string `json:"speed,omitempty"`
	InferenceGeo string `json:"inferenceGeo,omitempty"`

	// Flags say why the counts can't be taken at face value. They are the
	// ledger's, and a stream cut short has "incomplete".
	Flags []string `json:"flags,omitempty"`
}

// UsageItemID is the ID of the usage item that reports on a model_call item.
func UsageItemID(call ItemID) ItemID { return "usage:" + call }

// ContextUsage is how full the model's context window is.
type ContextUsage struct {
	Used *int64 `json:"used,omitempty"`
	Size *int64 `json:"size,omitempty"`
}

// Cost is what a Usage cost. Basis says how the amount was worked out.
type Cost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Basis    string  `json:"basis"`
}

// Compaction replaces a span of the log in the model's context. The originals
// stay in the log.
//
// A compaction covers the log from its start up to Summarises.To, and whatever
// comes after that stays as it was. The latest one wins, as its summary was
// written from the one before. PrefixEpoch counts them: everything before the end
// of the frozen prefix is the same in every epoch, and the rest of the request is
// new. Keep lists the entries inside the span that the model still gets word for
// word, and it is here rather than worked out again so that a later build can't
// change what an old compaction sends.
type Compaction struct {
	Summarises   SeqRange `json:"summarises"`
	Summary      string   `json:"summary"`
	PrefixEpoch  int      `json:"prefixEpoch,omitempty"`
	Keep         []uint64 `json:"keep,omitempty"`
	Model        string   `json:"model,omitempty"`        // who wrote the summary
	TokensBefore int64    `json:"tokensBefore,omitempty"` // the context it replaced
	TokensAfter  int64    `json:"tokensAfter,omitempty"`  // an estimate, from bytes
	Requested    bool     `json:"requested,omitempty"`    // someone asked for it, and the loop didn't decide to
}

// SeqRange is an inclusive span of log entries.
type SeqRange struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
}

// Taint marks a session as having taken in untrusted content. Via says which way it
// came in and By what sort of content it was, each one of a few named values; Source
// is the detail, in the daemon's own words (which server, which host), for a person.
// A program reads Via (through Way) and By, and never parses Source.
type Taint struct {
	Reason string    `json:"reason"`
	Source string    `json:"source"`
	By     TaintKind `json:"by,omitempty"`
	Via    TaintVia  `json:"via,omitempty"`
	// Malformed says why a stored mark didn't decode, as for [Unknown]. It is never
	// written.
	Malformed string `json:"-"`
}

// TaintVia is the way outside content came into a session. Like every enum in the
// log it is open: a reader that doesn't know one treats the mark as it would any.
type TaintVia string

const (
	TaintViaNetwork    TaintVia = "network"    // a command ran with the network on
	TaintViaEgress     TaintVia = "egress"     // a command reached a host a person let it
	TaintViaMCP        TaintVia = "mcp"        // an MCP server's answer
	TaintViaBrowser    TaintVia = "browser"    // omni's browser showed a page
	TaintViaFile       TaintVia = "file"       // a file from outside the project was read
	TaintViaDocument   TaintVia = "document"   // an Office or PDF document from outside
	TaintViaAttachment TaintVia = "attachment" // a person attached a file
	TaintViaParent     TaintVia = "parent"     // the session that started this one is tainted
	TaintViaMessage    TaintVia = "message"    // another session's or client's words
	TaintViaSkill      TaintVia = "skill"      // a recorded skill's run
)

// Way is how the content came in: Via, or for a mark written before Via was, what
// its Source says. "" is a way nobody can tell.
func (t Taint) Way() TaintVia {
	if t.Via != "" {
		return t.Via
	}
	return TaintViaOf(t.Source)
}

// TaintViaOf reads the way in from a Source as the daemon has written it. It is for
// marks from before Via, and for the one writer whose caller names only a source.
func TaintViaOf(source string) TaintVia {
	switch {
	case source == "bash:network":
		return TaintViaNetwork
	case strings.HasPrefix(source, "bash:egress"):
		return TaintViaEgress
	case strings.HasPrefix(source, "mcp:"):
		return TaintViaMCP
	case strings.HasPrefix(source, "browser"):
		return TaintViaBrowser
	case strings.HasPrefix(source, "file:"):
		return TaintViaFile
	case strings.HasPrefix(source, "doc:"):
		return TaintViaDocument
	case source == "attachment":
		return TaintViaAttachment
	case source == "parent":
		return TaintViaParent
	case source == "skillrun":
		return TaintViaSkill
	}
	return ""
}

// TaintKind is what sort of outside content tainted a session. Only the daemon says,
// from how the content came in and never from what it says.
type TaintKind string

const (
	// TaintPage is a web page that omni's own browser showed the session, whether
	// through a browser server's answer or by being a browser session.
	TaintPage TaintKind = "page"
	// TaintPeer is anything another party wrote: a message, a child's result, the
	// task a tainted parent gave, an MCP server that isn't omni's browser. Words a
	// tainted model wrote are a peer's, whatever it read to write them.
	TaintPeer TaintKind = "peer"
	// TaintFile is a file a person attached.
	TaintFile TaintKind = "file"
)

// TaintKinds is every kind there is.
var TaintKinds = []TaintKind{TaintPage, TaintPeer, TaintFile}

// Known is the taint's kind, or peer for one the log doesn't say or omni doesn't
// know, as a log from before kinds has. Peer is the kind nothing is relaxed for.
func (t Taint) Known() TaintKind {
	if slices.Contains(TaintKinds, t.By) {
		return t.By
	}
	return TaintPeer
}

// NoticeForked is a Notice's Code for the first item of a fork's own. Everything
// before it was copied from the session it forked from.
const NoticeForked = "session_forked"

// NoticeWithdrawn is a Notice's Code for a message taken back before it was delivered.
// A schedule's prompt only goes in while its firing is live, with its limits on it.
const NoticeWithdrawn = "message_withdrawn"

// Notice is something a client should show, e.g. a tripped breaker or
// detected drift.
type Notice struct {
	Level string `json:"level"`
	Code  string `json:"code"`
	Text  string `json:"text"`
	// Breaker is set on a notice about a circuit breaker: one tripping, or a person
	// clearing one.
	Breaker *Breaker `json:"breaker,omitempty"`
	// DocumentAsk is set on a notice that a document needs a password from a
	// person. It never holds one.
	DocumentAsk *DocumentAsk `json:"documentAsk,omitempty"`
	// Route is set on a child's NoticeRouted: the model it would have run on, the one a
	// route sent it to, and the receipt that route stood on.
	Route *Route `json:"route,omitempty"`
	// Switch is set on a NoticeModelSwitched: the model the session ran on, and the
	// one it runs on from its next turn.
	Switch *ModelSwitch `json:"switch,omitempty"`
	// Tainted says Text holds words a peer chose (a question's topic or first
	// words), so a client shows them as quoted data, not as omni's.
	Tainted bool `json:"tainted,omitempty"`
	// Failure is set on a notice about a model call that failed: Text says it in plain
	// words, and this is what a client needs to offer a way to mend it.
	Failure *ModelFailure `json:"failure,omitempty"`
	// PutBack is set on a put back's notice: what it put back, so a client can
	// count a turn's changes as they now stand rather than as the turn left them.
	PutBack *PutBack `json:"putBack,omitempty"`
}

// PutBack is what a put back changed. Turn is the turn it undid, when it undid one
// (in whole or in part); a revert to a checkpoint names none. Paths are the files
// it put back, at both ends of a move, and never a folder; Partial says there were
// more than a notice names.
type PutBack struct {
	Turn    TurnID   `json:"turn,omitempty"`
	Paths   []string `json:"paths,omitempty"`
	Partial bool     `json:"partial,omitempty"`
}

// ModelFailure is a failed model call, for a client to act on. Nothing in it is a key.
type ModelFailure struct {
	// Why is one of: unreachable, dns, timeout, bad_key, out_of_credit, rate_limited,
	// busy, no_such_model, provider_error, other.
	Why string `json:"why"`
	// Provider is where the call went, as a person knows it: "OpenRouter", or a host.
	Provider string `json:"provider"`
	// Host is the address it went to, such as openrouter.ai.
	Host string `json:"host,omitempty"`
	// Family is the API's shape and key name ("anthropic", "openai"), which is where a
	// key for a provider of omni's own is kept. Gateway is the gateway's name when the
	// call went to one, which is where its key is kept instead.
	Family  string `json:"family,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	// Fix is what would mend it: replace_key, add_credit or pick_model. FixURL is where
	// to add credit, and is omni's own address, never one a server sent.
	Fix    string `json:"fix,omitempty"`
	FixURL string `json:"fixUrl,omitempty"`
	// RetryInMs is how long omni waits before it tries again, if it will.
	RetryInMs int64 `json:"retryInMs,omitempty"`
	// Detail is the error as the provider and the network gave it, for support. A
	// client shows it folded, and never in place of Text.
	Detail string `json:"detail,omitempty"`
}

// NoticeRouted is a child that runs on another model than its parent's, by a route.
const NoticeRouted = "routed"

// Route is a segment of work sent to another model on an eval's evidence. The
// ledger prices the child's usage at From as well as at To, to say what was saved.
type Route struct {
	Segment string `json:"segment"`
	From    string `json:"from"`
	To      string `json:"to"`
	// Receipt is the receipt's ID, and Evidence what it showed, in a line.
	Receipt  string `json:"receipt"`
	Evidence string `json:"evidence,omitempty"`
}

// NoticeModelSwitched is a person choosing another model for a native session, from
// its next turn on. Its Switch says which.
const NoticeModelSwitched = "model_switched"

// ModelSwitch is a session's change of model: From is what it ran on, To what it
// runs on from its next turn.
type ModelSwitch struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// NoticeDocumentPassword is a PDF a session read that needs a password, which only
// a person can give, through document.password. Its DocumentAsk says which.
const NoticeDocumentPassword = "document_password"

// DocumentAsk is a document waiting for a person's password: the file, and the hash
// of the bytes that need it, which the answer names. Wrong says the last one given
// didn't open it.
type DocumentAsk struct {
	Path  string `json:"path"`
	Hash  string `json:"hash"`
	Wrong bool   `json:"wrong,omitempty"`
}

// The Codes of notices about circuit breakers.
const (
	NoticeBreakerTripped = "breaker_tripped"
	NoticeBreakerCleared = "breaker_cleared"
	// NoticeBreakerStopped is omni stopping a wrapped agent whose trip no person
	// cleared in time.
	NoticeBreakerStopped = "breaker_stopped"
)

// Breaker is what a circuit breaker notice is about: which cap, its limit, and what
// had been reached. Limit and Value are in Unit: tokens, dollars, minutes or repeats.
type Breaker struct {
	Cap   string  `json:"cap"`
	Unit  string  `json:"unit"`
	Limit float64 `json:"limit"`
	// Value is what had been reached. It is nil when it can't be known, as a dollar
	// cap's can't once a call went to a model with no price.
	Value *float64 `json:"value,omitempty"`
	// NewLimit and Allow say how a person cleared the cap: a limit for the rest of the
	// session, or a one-off allowance on top of the limit there was.
	NewLimit *float64 `json:"new_limit,omitempty"`
	Allow    *float64 `json:"allow,omitempty"`
	By       string   `json:"by,omitempty"`
}

// FolderGrant gives a running session one more folder, or changes its access
// to one it has. The session's folders are what it was started with plus these,
// and the latest grant for a path wins. It is an item rather than an edit to
// the session's meta so that it reaches the model in the tail, and the frozen
// prefix, and with it the prompt cache, stays as it was.
//
// ReadOnly holds the paths inside Path that the repo's own rules keep read-only,
// and Names the links those rules went through to reach them, as AccessName has it.
// They are in this item, and not in items of their own, so that no log can hold
// the grant without them.
type FolderGrant struct {
	Path     string       `json:"path"`
	Access   FolderAccess `json:"access"`
	ReadOnly []string     `json:"readOnly,omitempty"`
	Names    []string     `json:"names,omitempty"`
}

// NetworkGrant turns a session's network on or off for every command it runs from
// here on, without escalating each one. A session starts with none, and the latest
// grant wins. Like FolderGrant it is an item, so it reaches the next command and the
// model's tail, and survives a restart, with the frozen prefix left as it was.
type NetworkGrant struct {
	Allow bool `json:"allow"`
}

// GitWriteGrant lets a session's commands write git's own settings in the
// repositories of its read-write folders: config and config.worktree, which is what
// git config, git remote add and git init over a repository need. Hooks, commondir,
// a linked worktree's gitdir and .git itself stay locked. The latest grant wins.
//
// git obeys its config outside the sandbox too, and config can name programs git
// runs, core.hooksPath and core.fsmonitor among them. So this is a person's grant
// to give, as much as editing the file by hand would be.
type GitWriteGrant struct {
	Allow bool `json:"allow"`
}

// What an MCPSignIn says a person can do about it.
const (
	RemedySignIn = "sign-in" // a sign-in through the client
	RemedyToken  = "token"   // a new static token, which only goes in at a terminal
	RemedyNone   = "none"    // nothing: the server still refuses after signing in
)

// MCPSignIn says a server this session uses is waiting for a person, for a client to
// offer what would fix it. Only the daemon writes one, and none of it is a server's
// or a model's: Server and URL are what the configuration says, and Text is the
// daemon's own sentence, with Server as its subject. It never reaches a model, whose
// answer is the tool result. It starts nothing: a sign-in begins with a person acting
// on this, through mcpAuth.begin.
type MCPSignIn struct {
	Server string `json:"server"`
	URL    string `json:"url"`
	Remedy string `json:"remedy"`
	// StepUp says the sign-in works but gave too little, so the server's other tools
	// still do.
	StepUp bool   `json:"stepUp,omitempty"`
	Text   string `json:"text"`
}

// The states of an MCPServer.
const (
	ServerRunning = "running"
	ServerStopped = "stopped"
)

// MCPServer says a stdio MCP server is running for this session, and how to find its
// process again if the daemon dies, so that a new run of the session can stop it.
// A server belongs to no call, so this is not one: it never reaches a model, and is
// not a tool call to a client. Only the daemon writes one. A later item with the
// same ID says the server has stopped.
type MCPServer struct {
	Server  string      `json:"server"`
	State   string      `json:"state"`
	Process *ProcessRef `json:"process,omitempty"`
}

func (UserMessage) ItemKind() Kind      { return KindUserMessage }
func (AssistantMessage) ItemKind() Kind { return KindAssistantMessage }
func (Reasoning) ItemKind() Kind        { return KindReasoning }
func (ToolCall) ItemKind() Kind         { return KindToolCall }
func (Diff) ItemKind() Kind             { return KindDiff }
func (Todo) ItemKind() Kind             { return KindTodo }
func (ApprovalRequest) ItemKind() Kind  { return KindApprovalRequest }
func (ApprovalDecision) ItemKind() Kind { return KindApprovalDecision }
func (PeerMessage) ItemKind() Kind      { return KindPeerMessage }
func (Task) ItemKind() Kind             { return KindTask }
func (ChildSession) ItemKind() Kind     { return KindChildSession }
func (Result) ItemKind() Kind           { return KindResult }
func (ModelCall) ItemKind() Kind        { return KindModelCall }
func (Usage) ItemKind() Kind            { return KindUsage }
func (Compaction) ItemKind() Kind       { return KindCompaction }
func (Taint) ItemKind() Kind            { return KindTaint }
func (Notice) ItemKind() Kind           { return KindNotice }
func (FolderGrant) ItemKind() Kind      { return KindFolderGrant }
func (NetworkGrant) ItemKind() Kind     { return KindNetworkGrant }
func (GitWriteGrant) ItemKind() Kind    { return KindGitWriteGrant }
func (MCPSignIn) ItemKind() Kind        { return KindMCPSignIn }
func (MCPServer) ItemKind() Kind        { return KindMCPServer }
func (ContextPrefix) ItemKind() Kind    { return KindContextPrefix }
func (ModelOutput) ItemKind() Kind      { return KindModelOutput }
func (Tombstone) ItemKind() Kind        { return KindTombstone }
func (Activity) ItemKind() Kind         { return KindActivity }
func (DocumentCheck) ItemKind() Kind    { return KindDocumentCheck }
