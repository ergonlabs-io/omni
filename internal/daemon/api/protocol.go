// Package api is the client protocol: JSON-RPC 2.0 over WebSocket on the
// daemon's Unix socket. The CLI, the desktop and the phone all speak exactly
// this, with no private shortcuts.
//
// A session's log is the state. Every command is either a read of it or an item
// added to it by the session's single writer, so a client that reconnects needs
// nothing but a cursor. session.subscribe replays from a seq and then tails, down
// one path.
//
// The types in this file are the wire form. schema.json is generated from them,
// and a test keeps it current, so a change to the protocol shows up in a diff.
//
// # What version 1 promises
//
// From protocol 1 on, within one major version:
//
//   - No method, notification or field a client can see is removed or renamed,
//     and no field a client sends becomes required. released-schema.json
//     is the schema of the last release, and a test fails on any such change.
//   - Additions are free: a client skips fields, item kinds and enum values it
//     doesn't know, and asks daemon.methods for what this daemon serves.
//   - error.data.code is what a client acts on. error.message is for a person and
//     may change; the JSON-RPC error.code only tells the protocol's own errors
//     (-32700 to -32603) from the rest (-32000).
//   - Method names are a singular namespace and a lowerCamel verb or noun, dotted:
//     session.grantFolder, project.config.get. A test holds every name to it.
//   - Methods marked experimental (x-stability in the schema, Stability in
//     daemon.methods) are outside this promise. They may change or go in a minor
//     release, and a daemon may not serve them at all.
//
// A daemon serves the majors from OldestProtocol to ProtocolVersion, so a client
// one major behind keeps working while it updates.
package api

import (
	"encoding/json"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	ckpt "github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
)

// ProtocolVersion is the newest major version of this protocol this daemon speaks.
// Additions don't change it: unknown fields and item kinds are skipped, and
// capabilities are strings.
const ProtocolVersion = 1

// OldestProtocol is the oldest major version this daemon still serves. Once there
// is a version 2 it stays at 1 for a release, so a client can update after the
// daemon does. Version 0 was before the freeze and is not served.
const OldestProtocol = 1

// ProtocolRange is the majors a daemon serves, both ends included.
type ProtocolRange struct {
	Oldest int `json:"oldest"`
	Newest int `json:"newest"`
}

// Protocols is the range this daemon serves.
func Protocols() ProtocolRange {
	return ProtocolRange{Oldest: OldestProtocol, Newest: ProtocolVersion}
}

// JSON-RPC 2.0's own error codes, and the one this protocol uses for the rest.
// What a client should act on is the string in error.data.code.
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternal       = -32603
	rpcServerError    = -32000
)

// The string codes a client acts on. Like every enum here they are open.
const (
	CodeVersionMismatch = "version_mismatch"
	CodeNotPermitted    = "not_permitted"
	CodeNotFound        = "not_found"
	CodeGone            = "gone"
	CodeAlreadyDecided  = "already_decided"
	CodeSessionBusy     = "session_busy"
	CodeWriterNotStuck  = "writer_not_stuck"
	CodeStaleEpoch      = "stale_epoch"
	CodeBudgetExceeded  = "budget_exceeded"
	CodeRateLimited     = "rate_limited"
	// CodeUnavailable is something this daemon wasn't started to do, such as a method
	// of a feature daemon.hello didn't list. The message says what is missing.
	CodeUnavailable = "unavailable"

	CodeNotInitialized = "not_initialized"
	CodeInvalidParams  = "invalid_params"
	CodeMethodNotFound = "method_not_found"
	CodeInvalidRequest = "invalid_request"
	CodeInternal       = "internal"
	CodeClientMsgReuse = "client_msg_id_reused"
	CodeTooManySubs    = "too_many_subscriptions"
	CodeNameTaken      = "name_taken"
	CodeFolderTaken    = "folder_taken"
	CodeTooBroad       = "folder_too_broad"
	// CodeProjectNotEmpty is a project that can't be removed while it has sessions.
	CodeProjectNotEmpty = "project_not_empty"
	CodeSignInFailed    = "sign_in_failed"
	CodeSettingLocked   = "setting_locked"
	CodeAgentNotReady   = "agent_not_ready"
	// CodeNotNative is something only a native session can do, asked of a wrapped one.
	// session.submit is one, as nothing carries a person's message to a wrapped agent,
	// and so are session.interrupt and session.cancel, as nothing tells it to stop.
	CodeNotNative = "not_native"
	// CodeCompactionFailed is a compaction that didn't happen. The session goes on as
	// it was, and the message says why.
	CodeCompactionFailed = "compaction_failed"
	// CodeAttachmentRefused is a file the daemon won't take. data.reasonCode says why,
	// and the message is written to be shown.
	CodeAttachmentRefused = "attachment_refused"
	// CodeSkillBusy is a recorded skill another run, generation or change holds for
	// now: asking again later can succeed.
	CodeSkillBusy = "skill_busy"
	// CodeLogDamaged is a session log that can't be read past some point: a record
	// is cut short or doesn't decode. The session's earlier entries still read.
	CodeLogDamaged = "log_damaged"
	// CodeSessionExists is a session made with an ID that is already taken.
	CodeSessionExists = "session_exists"
	// CodeNewerFormat is a session a newer omni wrote, in a format this daemon can't
	// read. Updating omni is the fix, and the message says so.
	CodeNewerFormat = "newer_format"
)

// What ErrorData.ReasonCode can be for session_busy. The code is what a client acts
// on (wait, or ask the person); the reason only says which kind of busy it is.
const (
	// ReasonLeaseHeld is another process holding the session's write lease: a
	// wrapped agent's launch process, or a stuck one (session.killWriter).
	ReasonLeaseHeld = "lease_held"
	// ReasonOpenElsewhere is a session another process has open.
	ReasonOpenElsewhere = "open_elsewhere"
)

// What ErrorData.Update can be for version_mismatch: the side that is older.
const (
	UpdateClient = "client"
	UpdateDaemon = "daemon"
)

// Error is a failed call.
type Error struct {
	RPC     int
	Message string
	Data    ErrorData
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Data.Code, e.Message) }

// ErrorData is error.data. Code is always set, and the rest belongs to one code.
type ErrorData struct {
	Code         string                  `json:"code"`
	Decision     *event.ApprovalDecision `json:"decision,omitempty"`  // already_decided: the winner
	Supported    []int                   `json:"supported,omitempty"` // version_mismatch: every major served
	Range        *ProtocolRange          `json:"range,omitempty"`     // version_mismatch
	Update       string                  `json:"update,omitempty"`    // version_mismatch: "client" or "daemon"
	RetryAfterMs int64                   `json:"retryAfterMs,omitempty"`
	ReasonCode   string                  `json:"reasonCode,omitempty"` // attachment_refused, session_busy, asks_paused, caller_unknown
	Loosened     []config.Loosening      `json:"loosened,omitempty"`   // confirmation_required
}

func fail(rpc int, code, format string, args ...any) *Error {
	return &Error{RPC: rpc, Message: fmt.Sprintf(format, args...), Data: ErrorData{Code: code}}
}

func invalidParams(format string, args ...any) *Error {
	return fail(rpcInvalidParams, CodeInvalidParams, format, args...)
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"` // absent on a notification
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *wireError      `json:"error,omitempty"`
}

type wireError struct {
	Code    int       `json:"code"`
	Message string    `json:"message"`
	Data    ErrorData `json:"data"`
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// ClientInfo says who is connecting. ID is what tells two copies of one client
// apart, so a client that may run more than once at a time sets it and keeps it
// across reconnects. Without it a clientMsgId is only unique among everything
// using that name.
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	ID      string `json:"id,omitempty"`
}

// HelloParams opens a connection. Protocol is required: it is the major version
// the client speaks, and a daemon that doesn't serve it says which side to update.
// Capabilities are what the client can take that a daemon must not send unasked.
// None is defined in version 1, so the daemon reads none, and a client may send any.
type HelloParams struct {
	Credential   string     `json:"credential,omitempty"`
	Protocol     int        `json:"protocol"`
	Client       ClientInfo `json:"client"`
	Capabilities []string   `json:"capabilities,omitempty"`
}

// DaemonInfo says what is answering.
type DaemonInfo struct {
	Version string `json:"version"`
	Device  string `json:"device"`
}

// HelloResult is the handshake's answer. Protocol is the major this connection
// speaks, the client's own. Capabilities are the features this daemon serves (the
// Cap constants); a client hides what isn't there instead of failing with
// method_not_found, and daemon.methods lists the methods themselves. Capabilities
// never change how a session behaves. Grants are what this client may do.
type HelloResult struct {
	Protocol     int           `json:"protocol"`
	Protocols    ProtocolRange `json:"protocols"`
	Daemon       DaemonInfo    `json:"daemon"`
	Capabilities []string      `json:"capabilities"`
	Grants       []string      `json:"grants"`
}

// MethodsResult answers daemon.methods: every method this daemon serves now, by
// name. A method whose feature isn't set up here is left out.
type MethodsResult struct {
	Methods []MethodInfo `json:"methods"`
}

// MethodInfo is one method of daemon.methods. Allowed says this connection's grants
// let it call the method. Stability is "stable" or "experimental": see the package
// comment.
type MethodInfo struct {
	Name      string `json:"name"`
	Stability string `json:"stability"`
	Allowed   bool   `json:"allowed"`
}

// What MethodInfo.Stability can be.
const (
	StabilityStable       = "stable"
	StabilityExperimental = "experimental"
)

// What ModelStatus.ReasonCode can be. A client that doesn't know one still has
// Problem to show.
const (
	ReasonNoModel      = "no_model"          // nothing names a model
	ReasonConfig       = "config_unreadable" // omni.conf can't be read
	ReasonHeld         = "credentials_held"  // real provider credentials are refused
	ReasonNoCredential = "no_credential"     // the provider's key isn't set
	ReasonProvider     = "provider_unusable" // the model has no working provider
)

// What ProviderStatus.State can be.
const (
	ProviderReady        = "ready"
	ProviderNoCredential = "no_credential"
	ProviderHeld         = "held" // set up, and refused until real credentials are allowed
	ProviderUnusable     = "unusable"
)

// What LevelStatus.ReasonCode can be.
const (
	LevelControlsMissing = "controls_missing" // omni doesn't have what the level needs yet
)

// What SandboxStatus.State can be.
const (
	SandboxAvailable   = "available"
	SandboxUnavailable = "unavailable"
	// SandboxExternal is sandbox.external in omni.conf: new native sessions run, and
	// omni doesn't sandbox their commands. Ready can be true with it.
	SandboxExternal = "external"
)

// StatusResult says whether a native session would run now, without running one.
// It's the same check a run makes, so it can't say ready and then fail for one of
// these reasons. Ready is the whole answer, and the rest says what to fix.
type StatusResult struct {
	Ready     bool             `json:"ready"`
	Model     ModelStatus      `json:"model"`
	Providers []ProviderStatus `json:"providers"`
	Sandbox   SandboxStatus    `json:"sandbox"`
	// Destination says where the default model's prompts go. It's absent if nothing
	// would run. It has a host and no more of a URL.
	Destination *Destination `json:"destination,omitempty"`
	// Browser is each level of browser and computer use, from practice sites up, and
	// whether omni allows it. It's the same whatever config says, and it has no part
	// in Ready.
	Browser []LevelStatus `json:"browser"`
	// BrowserSetup says whether omni's browser is on for native sessions, which
	// omni.conf decides, and on macOS whether the Chrome for Testing it runs is
	// installed. It has no part in Ready. An older daemon doesn't send it.
	BrowserSetup *BrowserSetup `json:"browserSetup,omitempty"`
	// Relays is each relay in relay.urls, in order, and how this daemon's connection
	// to it stands. It's absent when none is configured, and it has no part in Ready.
	Relays []RelayStatus `json:"relays,omitempty"`
	// PeerInbound counts what came in from the relays since the daemon started. It's
	// absent when no relay is configured.
	PeerInbound *PeerInboundStatus `json:"peerInbound,omitempty"`
}

// RelayStatus is the daemon's connection to one relay. It carries the relay's url,
// as omni.conf has it, and nothing secret.
type RelayStatus struct {
	URL   string `json:"url"`
	State string `json:"state"` // RelayConnected, RelayConnecting, RelayBackingOff or RelayFailing
	// Since is when it came to this state, RFC 3339.
	Since string `json:"since"`
	// NextTry is when the daemon next dials, RFC 3339, while it's backing off or
	// failing.
	NextTry string `json:"nextTry,omitempty"`
	// Reason is why the last connection failed or ended, in the daemon's words.
	Reason string `json:"reason,omitempty"`
	// Failures is how many tries in a row have failed.
	Failures int `json:"failures,omitempty"`
}

// What RelayStatus.State can be. A client that doesn't know one treats it as
// RelayFailing.
const (
	RelayConnected  = "connected"
	RelayConnecting = "connecting"
	RelayBackingOff = "backing_off" // a try failed or the connection ended; it tries again at NextTry
	RelayFailing    = "failing"     // several tries in a row failed, or the relay refused the sign-in; it still tries at NextTry
)

// PeerInboundStatus counts envelopes from the relays: those stored in the inbox, those
// that were already there, those dropped, by why, and those left to come again.
type PeerInboundStatus struct {
	Stored     int64 `json:"stored"`
	Duplicates int64 `json:"duplicates"`
	// Dropped is keyed by reason: "malformed", "expired", "not_for_me", "unknown_key",
	// "undecryptable", "unknown_sender", "revoked", "bad_signature", "misaddressed",
	// "replay", "cloned", "too_large", "newer_version" (sealed with a protocol version
	// newer than this omni opens: update it), "old_version" (one it no longer opens),
	// "unknown_type" (a kind of message this omni doesn't take) or "over_quota" (its
	// sender has too much waiting here already).
	Dropped map[string]int64 `json:"dropped,omitempty"`
	// Held counts the times an envelope was left at the relay to come again, by why:
	// "clock" (its send time is out of range, as when this device's clock is wrong),
	// "inbox_full", "not_stored" (the inbox couldn't be written) or "paused" (omni peers
	// pause is on: nothing is opened until omni peers resume).
	Held map[string]int64 `json:"held,omitempty"`
	// Waiting is how many envelopes from paired devices are kept on this device to be
	// opened again, because their send time is out of range by its clock.
	Waiting int `json:"waiting,omitempty"`
	// Problem says, in the daemon's words, what holds messages up: a pause, this device's
	// clock, or a full inbox. It's absent when nothing does.
	Problem string `json:"problem,omitempty"`
	// Paused is true while omni peers pause is on: the daemon opens, stores and
	// acknowledges nothing from any paired device, and what comes waits at the relay.
	Paused bool `json:"paused,omitempty"`
	// PausedSince is when the pause began, RFC 3339. It is absent when not paused.
	PausedSince string `json:"pausedSince,omitempty"`
	// Delivered counts messages from sessions on paired devices that their target's
	// policy let in and that are on its log.
	Delivered int64 `json:"delivered,omitempty"`
	// Refused counts messages from sessions on paired devices kept out after they were
	// stored, by why: "not_paired" (the sender's pin is revoked or has run out since),
	// "malformed", "too_large" (over this daemon's budget.message_max_bytes),
	// "no_target" (no session at that address), "unreadable" (a wrapped agent with no
	// bridge), "ended", "policy" (the target's policy doesn't allow it) or "expired"
	// (it waited too long to be delivered). No session's log has any of them.
	Refused map[string]int64 `json:"refused,omitempty"`
}

// LevelStatus is one level of browser or computer use. A refused level waits on
// controls omni doesn't have yet, which come with updates, so nothing a person sets
// lifts it.
type LevelStatus struct {
	Level      string `json:"level"` // "mock", "public_sites", "signed_in", "real_model", "real_chrome" or "computer_use"
	Title      string `json:"title"` // what the level is, in a person's words
	Allowed    bool   `json:"allowed"`
	ReasonCode string `json:"reasonCode,omitempty"`
	Problem    string `json:"problem,omitempty"` // why, and what can be done meanwhile
	// Missing names each control the level waits for, in a person's words.
	Missing []string `json:"missing,omitempty"`
}

// BrowserSetup is whether omni's browser is on, and ready to start.
type BrowserSetup struct {
	// On says native sessions have omni's browser. It is on unless omni.conf turns it
	// off; whether each level is allowed is StatusResult.Browser.
	On bool `json:"on"`
	// Off says, when it is off, what turned it off and how to turn it back on.
	Off string `json:"off,omitempty"`
	// Chrome is omni's own Chrome for Testing, which real websites need on macOS:
	// ChromeInstalled, ChromeMissing or ChromeChanged. It is ChromeApp for the omni
	// app's own daemon, which runs real websites in the browser the app carries and
	// needs none. It is empty where none is needed: on other systems, or when the
	// browser is off.
	Chrome string `json:"chrome,omitempty"`
	// Problem is what Chrome being missing or changed means, in the daemon's words.
	Problem string `json:"problem,omitempty"`
}

// What BrowserSetup.Chrome can be.
const (
	ChromeInstalled = "installed"
	ChromeMissing   = "missing"
	// ChromeChanged is a Chrome for Testing whose files aren't what was installed,
	// which omni won't run; installing it again replaces it.
	ChromeChanged = "changed"
	// ChromeApp is the omni app's own daemon, whose browser runs in the app's own
	// browser, omni Browser, so nothing is to be installed.
	ChromeApp = "app"
)

// ModelStatus is the model a session that names none gets, and whether it can run.
type ModelStatus struct {
	Default    string `json:"default,omitempty"`
	Ready      bool   `json:"ready"`
	ReasonCode string `json:"reasonCode,omitempty"`
	Problem    string `json:"problem,omitempty"` // says what to do, in the daemon's words
}

// ProviderStatus is one way of reaching a model. It carries no key, URL or header.
type ProviderStatus struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`   // "family", a provider's own API, or "backend"
	Active bool   `json:"active"` // new sessions use this one
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// SandboxStatus says whether this machine can confine a session's tools.
type SandboxStatus struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// What AgentStatus.State can be. A client that doesn't know one treats it as
// AgentUnknown.
const (
	AgentNotInstalled = "not_installed"
	AgentSignedOut    = "signed_out"
	AgentSignedIn     = "signed_in"
	AgentUnknown      = "unknown" // it ran, and gave no answer omni could read
)

// AgentStatusResult answers agent.status.
type AgentStatusResult struct {
	Agents []AgentStatus `json:"agents"`
}

// AgentStatus is one coding agent on this machine, as the agent itself reports. It
// has no field for an account's email, organisation or key.
type AgentStatus struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Path    string `json:"path,omitempty"`
	Method  string `json:"method,omitempty"` // how it's signed in: "claude.ai", "chatgpt", "api_key"
	Plan    string `json:"plan,omitempty"`
	// Login is what a person runs in their own terminal to sign in. omni never
	// runs it.
	Login string `json:"login"`
	// Linked says a person chose to use this agent in omni, which stays true if it
	// signs out, so that signing back in needs nothing else.
	Linked bool `json:"linked"`
}

// AgentLinkParams is agent.link's. Linked false takes the link away.
type AgentLinkParams struct {
	Agent  string `json:"agent"`
	Linked bool   `json:"linked"`
}

// AgentCommandParams is agent.command's. It takes one of Path and ProjectID.
type AgentCommandParams struct {
	Agent     string          `json:"agent"`
	Path      string          `json:"path,omitempty"`
	ProjectID event.ProjectID `json:"projectId,omitempty"`
}

// AgentCommandResult answers agent.command with what a person runs in their own
// terminal. Nothing has started. A client that wants to know when it has looks for a
// session of this Kind, in this project or covering this Path, with a CreatedAtMs of
// AtMs or later.
type AgentCommandResult struct {
	Command string            `json:"command"` // one line for a POSIX shell
	Path    string            `json:"path"`    // the folder it runs in, canonical
	Kind    event.SessionKind `json:"kind"`
	// ProjectID is the project the session lands in. It's empty when the folder has
	// none yet, and the session then makes one.
	ProjectID event.ProjectID `json:"projectId,omitempty"`
	AtMs      int64           `json:"atMs"`
}

// ModelListResult answers model.list: what config offers, and what new sessions get.
type ModelListResult struct {
	Default string `json:"default,omitempty"`
	Backend string `json:"backend,omitempty"` // what the default runs on, if not its provider's API
	// Destination says where the default's prompts go.
	Destination *Destination `json:"destination,omitempty"`
	// Source says where the default was set: "config" for omni.conf or the
	// environment, "app" for a client, and nothing if it isn't set.
	Source string `json:"source,omitempty"`
	// Locked says omni.conf sets the default, so daemon.setModel is refused.
	Locked bool        `json:"locked"`
	Models []ModelInfo `json:"models"`
	// Providers is each provider the models come from, in the order a picker groups
	// them, with where its list came from. A provider with no models is here too, so a
	// picker can say why.
	Providers []ModelProvider `json:"providers"`
	// Agents are Claude Code and Codex, when a person has linked them. Choosing one
	// starts a session with session.create { agent }: daemon.setModel refuses one.
	Agents []ModelAgent `json:"agents"`
}

// What ModelProvider.List can be. A client that doesn't know one treats it as
// ModelsConfig.
const (
	ModelsListed = "listed" // what the provider listed at its last refresh
	ModelsStale  = "stale"  // what it listed before, kept because a refresh since failed, or it's old
	ModelsConfig = "config" // only what config names: it hasn't been listed, or has no list
)

// What ModelProvider.ReasonCode can be, besides a gateway.test reasonCode for a
// refresh that failed. It is open.
const (
	ListNotRefreshed = "not_refreshed" // nothing has asked it for its list yet
	ListNoList       = "no_list"       // it answered, and has no list of models: not a failure
	ListHeld         = "held"          // listing sends a key, and real credentials are held
	ListNoCredential = "no_credential" // it has no key to list with
	ListUnusable     = "unusable"      // config for it can't be used
)

// ModelProvider is one provider in model.list. It has no key or URL.
type ModelProvider struct {
	Name  string `json:"name"`  // as ModelInfo.Provider
	Kind  string `json:"kind"`  // "family" for a provider's own API, "backend" or "gateway"
	Label string `json:"label"` // what a person calls it
	// State and Detail are the provider's, from daemon.status.
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	List   string `json:"list"`
	// ListedAt is when it last listed its models, in RFC 3339, if it ever has.
	ListedAt   string `json:"listedAt,omitempty"`
	ReasonCode string `json:"reasonCode,omitempty"`
	// Problem says why the list is config's or stale, in the daemon's words and never a
	// server's.
	Problem string `json:"problem,omitempty"`
}

// ModelAgent is Claude Code or Codex in model.list.
type ModelAgent struct {
	Agent string `json:"agent"` // what session.create { agent } takes
	Label string `json:"label"`
	State string `json:"state"` // agent.status's
	// Ready says a session can start with it now: it's installed and signed in.
	Ready bool `json:"ready"`
	// Login is what a person runs in their own terminal to sign in. omni never runs it.
	Login string `json:"login"`
}

// ModelRefreshParams is model.refresh's: one provider, by ModelProvider.Name, or every
// one if it's left out.
type ModelRefreshParams struct {
	Provider string `json:"provider,omitempty"`
}

// ModelInfo is one model a session can be given. Its state is the provider's, from
// daemon.status.
type ModelInfo struct {
	Model    string `json:"model"`
	Backend  string `json:"backend,omitempty"` // to pass to daemon.setModel
	Provider string `json:"provider"`
	Default  bool   `json:"default"`
	// Listed says the provider listed it. Otherwise config names it.
	Listed bool   `json:"listed"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// Images says a session on it would be shown pictures.
	Images bool `json:"images,omitempty"`
	// Destination says where prompts would go on a backend or gateway, for a client to
	// show before anyone chooses it.
	Destination *Destination `json:"destination,omitempty"`
}

// SetModelParams is daemon.setModel's. Backend must be one omni.conf declares, or a
// saved gateway, and no
// URL or key can come this way.
type SetModelParams struct {
	Model   string `json:"model"`
	Backend string `json:"backend,omitempty"`
}

// SettingsResult answers daemon.settings: what this daemon does with a session's
// work. All of it is read-only.
type SettingsResult struct {
	Sandbox SandboxSettings `json:"sandbox"`
	Data    DataSettings    `json:"data"`
}

// SandboxSettings says how native sessions are confined.
type SandboxSettings struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	Kind   string `json:"kind,omitempty"` // "seatbelt" or "bubblewrap"
	// RealCredentials says native sessions may use real provider keys, which only
	// omni.conf can allow.
	RealCredentials bool `json:"realCredentials"`
	// Rules are what always holds, in sentences for a person.
	Rules []string `json:"rules"`
}

// DataSettings says what omni keeps on this machine.
type DataSettings struct {
	Home     string `json:"home"`
	Sessions int    `json:"sessions"`
	Bytes    int64  `json:"bytes"`
	// Partial says Bytes stopped short because counting took too long, so it's a floor.
	Partial   bool `json:"partial"`
	Recording bool `json:"recording"` // agents' model traffic is recorded
	Redact    bool `json:"redact"`    // credential headers are stripped from recordings
}

// VersionResult answers daemon.version, which works before hello, so a client can
// see whether it can talk to this daemon at all. Protocol is the newest major.
type VersionResult struct {
	Protocol  int           `json:"protocol"`
	Protocols ProtocolRange `json:"protocols"`
	Version   string        `json:"version"`
}

// Session is what a client sees of a session.
type Session struct {
	ID                event.SessionID   `json:"id"`
	Address           string            `json:"address,omitempty"`
	Name              string            `json:"name,omitempty"`
	ProjectID         event.ProjectID   `json:"projectId,omitempty"`
	Folders           []event.Folder    `json:"folders"`
	FolderEnforcement string            `json:"folderEnforcement"`
	Kind              event.SessionKind `json:"kind"`
	State             string            `json:"state"`
	Parent            *event.ParentRef  `json:"parent"`
	Model             string            `json:"model,omitempty"`
	Tainted           bool              `json:"tainted"`
	CreatedAtMs       int64             `json:"createdAtMs"`
	LastSeq           uint64            `json:"lastSeq"`
	// Title is what to call the session in a list. See Title.
	Title Title `json:"title"`
	// LastActivityAtMs is when the session's log last grew, or when the session was
	// created if nothing has been written to it.
	LastActivityAtMs int64 `json:"lastActivityAtMs"`
	// LastTurn is how the latest finished turn ended. It is absent until one has.
	LastTurn *LastTurn `json:"lastTurn,omitempty"`
	// StuckWriter is set while the process writing this session has stopped
	// answering. It is what session.killWriter needs.
	StuckWriter *StuckWriter `json:"stuckWriter,omitempty"`
	// UnverifiedWriter is set while the process writing this session and this daemon
	// can't show each other they are this home's. It says nothing of whether the
	// writer is alive, which StuckWriter does: a writer is stuck, and can be killed,
	// only when the process holding the lease stops answering on the socket.
	UnverifiedWriter *UnverifiedWriter `json:"unverifiedWriter,omitempty"`
	// InputRefused is why session.submit refuses this session, in words a client
	// shows a person. It is absent on a session that can read a message. Whatever has
	// it can't be interrupted either: nothing on the log reaches its agent.
	InputRefused string `json:"inputRefused,omitempty"`
	// ApprovalRefused is what approval.decide refuses on this session from a client
	// with no token. It is absent while any client can answer. A client that isn't at
	// a terminal offers only what this leaves open.
	ApprovalRefused *ApprovalRefusal `json:"approvalRefused,omitempty"`
	// Network says the session's commands reach the network, by a grant on its log.
	// A single command can still escalate for it without one.
	Network bool `json:"network"`
	// GitWrite says its commands may write git's config in its repositories, by a
	// grant on its log. Hooks stay locked either way.
	GitWrite bool `json:"gitWrite"`
	// Watchers is who follows the session through sharing now: named clients and
	// paired devices, each once, for a client to show. The owner's own clients aren't
	// listed, and a shared client is never told who else is watching.
	Watchers []Watcher `json:"watchers,omitempty"`
	// Spend is what the session's own model calls cost, at list price. It is absent
	// until a session omni runs has made a call, and subtasks are their own sessions.
	Spend *SessionSpend `json:"spend,omitempty"`
}

// SessionSpend is what a session's model calls cost in US dollars. A figure with a
// call omni has no price for is absent, since a sum without it would read as the whole.
type SessionSpend struct {
	USD *float64 `json:"usd,omitempty"`
	// TodayUSD is the calls that ended today, where the daemon is.
	TodayUSD *float64 `json:"todayUsd,omitempty"`
}

// Watcher is one shared client or paired device following a session.
type Watcher struct {
	// Kind is "client" for a named local client, or "device" for a paired device
	// over the relay.
	Kind string `json:"kind"`
	// Name is the client's enrolled name, or this device's name for the paired one.
	Name string `json:"name"`
}

// ApprovalRefusal is what a client with no token can't answer, and what a person
// does instead.
type ApprovalRefusal struct {
	// Reason is the words of the refusal, for a client to show as they are.
	Reason string `json:"reason"`
	// Command lists what's waiting from a terminal, for a person to copy. It's one
	// line for a POSIX shell, and it holds nothing the session wrote.
	Command string `json:"command"`
	// Answers are the options that still work with no token. Anything else is refused,
	// including an option added after this client was built.
	Answers []event.ApprovalOption `json:"answers"`
}

// Title is a session's label. Source says where Text came from, which is what lets
// a client treat the two differently: a name was given to the session on purpose,
// but a prompt is text a person or an agent typed, and a client shows it as
// that, never as something the daemon is saying. With TitleNone, Text is empty.
type Title struct {
	Text   string `json:"text"`
	Source string `json:"source"`
}

// Where a title came from. The set is open.
const (
	TitleName   = "name"   // the session's name
	TitlePrompt = "prompt" // an excerpt of the first human prompt: not a daemon fact
	TitleNone   = "none"   // no name and no prompt yet, so Text is empty
)

// LastTurn is how a turn ended and when.
type LastTurn struct {
	Outcome string `json:"outcome"`
	AtMs    int64  `json:"atMs"`
}

// How a turn can end. The set is open.
const (
	TurnCompleted   = "completed"
	TurnInterrupted = "interrupted" // someone asked it to stop
	TurnFailed      = "failed"
	TurnStopped     = "stopped" // it ended short with no error: the response was cut off, or the session died
)

// StuckWriter is a writer that is alive and not answering. PID is zero if the
// process didn't say who it is.
type StuckWriter struct {
	PID int `json:"pid"`
}

// UnverifiedWriter is a writer that answers and couldn't be verified, and Reason why.
type UnverifiedWriter struct {
	Reason string `json:"reason"`
}

// GCParams asks to remove what has been kept past retention.
type GCParams struct {
	// OlderThanDays is used in place of sessions.retention_days for this run. Zero
	// means the setting.
	OlderThanDays int `json:"olderThanDays,omitempty"`
	// DryRun says what would go, and removes nothing.
	DryRun bool `json:"dryRun,omitempty"`
}

// GCResult says what session.gc removed. Removed has the top of each tree that
// went, its children with it. Skipped has the trees old enough to go that had to
// stay, and why.
type GCResult struct {
	CutoffMs    int64             `json:"cutoffMs"`
	Removed     []event.SessionID `json:"removed"`
	Skipped     []GCSkip          `json:"skipped"`
	Checkpoints int               `json:"checkpoints"` // checkpoint stores removed
	Blobs       int               `json:"blobs"`       // blobs no session referred to
	BlobBytes   int64             `json:"blobBytes"`
	// Captures are a browser's captures older than the capture retention, and
	// CaptureRequests the sessions whose stored requests went with them.
	Captures        int `json:"captures"`
	CaptureRequests int `json:"captureRequests"`
}

// GCSkip is a tree session.gc left, and why.
type GCSkip struct {
	SessionID event.SessionID `json:"sessionId"`
	Reason    string          `json:"reason"`
}

// ReadCaptureParams asks for one capture a session's log names: the text of a
// call's Capture, or a picture whose Capture is set. It is how a person sees one,
// item by item: nothing else sends a capture to a client.
type ReadCaptureParams struct {
	SessionID event.SessionID `json:"sessionId"`
	SHA256    string          `json:"sha256"`
}

// ReadCaptureResult is a capture's bytes. Gone says the capture retention has
// removed it, or it was never this session's.
type ReadCaptureResult struct {
	Data []byte `json:"data,omitempty"`
	Gone bool   `json:"gone,omitempty"`
}

// ScrubParams asks to remove a secret from everything kept of a session. It never
// reaches a log or the daemon's own log.
type ScrubParams struct {
	Token     string          `json:"token,omitempty"`
	SkillHash string          `json:"skillHash,omitempty"`
	SessionID event.SessionID `json:"sessionId"`
	Secret    string          `json:"secret"`
}

// ScrubResult says what session.scrub did. Tombstoned has the entries that kept
// their seq and lost their content. NoRoom has entries that held it and were too
// small for a tombstone. Removed and StillHeld are files, relative to the session's
// directory: the first are gone, and the second still hold it and weren't safe to
// delete. CheckpointsRemoved says the session's checkpoint store went, so revert has
// nothing to go back to.
type ScrubResult struct {
	Tombstoned         []uint64 `json:"tombstoned"`
	NoRoom             []uint64 `json:"noRoom"`
	Removed            []string `json:"removed"`
	StillHeld          []string `json:"stillHeld"`
	Blobs              int      `json:"blobs"`
	CheckpointsRemoved bool     `json:"checkpointsRemoved"`
}

// KillWriterParams asks to end a stuck writer. PID is the one the session showed,
// so a kill can't land on whatever replaced it since.
type KillWriterParams struct {
	SessionID event.SessionID `json:"sessionId"`
	PID       int             `json:"pid"`
}

// KillWriterResult says which signal ended it.
type KillWriterResult struct {
	Signal string `json:"signal"`
}

// The states a session is in. The set is open.
const (
	StateIdle           = "idle"
	StateRunning        = "running"
	StateWaiting        = "waiting_for_capacity" // running, with a model request queued
	StateRequiresAction = "requires_action"
	StateEnded          = "ended"
	StateUnknown        = "unknown" // no process is writing it, or the one that was has stopped answering
)

// How far a session's folder list can be trusted. The set is open.
const (
	EnforcedBySandbox = "sandbox"
	EnforcedByAgent   = "agent" // only as strong as the agent's own controls
	// EnforcedExternally is a native session whose commands omni doesn't confine,
	// because omni.conf says the machine is already isolated. Its read and edit tools
	// still keep to the folders, but its commands are only as held as the host is.
	EnforcedExternally = "external"
)

// Input is what a client sends a session. On the wire it is {"content": [...]},
// or a bare string as shorthand for one text part.
type Input struct {
	Content []event.Part `json:"content"`
}

// UnmarshalJSON reads either form.
func (in *Input) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		in.Content = []event.Part{{Type: event.PartText, Text: text}}
		return nil
	}
	type plain Input
	return json.Unmarshal(data, (*plain)(in))
}

type (
	// SessionRef names a session.
	SessionRef struct {
		SessionID event.SessionID `json:"sessionId"`
	}
	// SessionResult carries one session.
	SessionResult struct {
		Session Session `json:"session"`
	}
	// SeqResult says where a command landed in a session's log.
	SeqResult struct {
		Seq uint64 `json:"seq"`
	}
	// Empty is the result of a call with nothing to say.
	Empty struct{}

	// ListSessionsParams narrows session.list.
	ListSessionsParams struct {
		ProjectID event.ProjectID `json:"projectId,omitempty"`
		State     string          `json:"state,omitempty"`
		Parent    event.SessionID `json:"parent,omitempty"`
		Limit     int             `json:"limit,omitempty"`
		Cursor    string          `json:"cursor,omitempty"`
	}
	// ListSessionsResult is a page of sessions. nextCursor is empty on the last.
	ListSessionsResult struct {
		Sessions   []Session `json:"sessions"`
		NextCursor string    `json:"nextCursor,omitempty"`
		// SharingNotes, for the owner's clients only, are the sharing entries of the
		// listed sessions' projects, and of their own lists, that reach nobody now.
		SharingNotes []SharingNote `json:"sharingNotes,omitempty"`
	}
	// SearchSessionsParams asks for the sessions that hold every word of query, in
	// what was said or done in them or in their name. A word matches inside a
	// longer one, in any case.
	SearchSessionsParams struct {
		Query     string          `json:"query"`
		ProjectID event.ProjectID `json:"projectId,omitempty"`
		Limit     int             `json:"limit,omitempty"`
		// Cancel ends the search this client has running, and searches for nothing.
		Cancel bool `json:"cancel,omitempty"`
	}
	// SearchSessionsResult is the newest matches first, one to a session.
	SearchSessionsResult struct {
		Hits []SearchHit `json:"hits"`
		// More says there may be older matches than these.
		More bool `json:"more,omitempty"`
		// Unread is how many sessions' logs couldn't be read, and weren't searched.
		Unread int `json:"unread,omitempty"`
		// Partial says not every session was read: the search ran out of time, or
		// a later one from the same connection replaced it.
		Partial bool `json:"partial,omitempty"`
	}
	// SearchHit is a session and the entry of it that holds most of the words, as
	// session.read would give it to this client. A session found by its name alone
	// has no entry, and atMs is when it was last active.
	SearchHit struct {
		Session Session      `json:"session"`
		AtMs    int64        `json:"atMs"`
		Seq     uint64       `json:"seq,omitempty"`
		ItemID  event.ItemID `json:"itemId,omitempty"`
		Kind    event.Kind   `json:"kind,omitempty"`
		Line    string       `json:"line,omitempty"`
		Before  string       `json:"before,omitempty"`
		After   string       `json:"after,omitempty"`
	}
	// CreateSessionParams starts a session in a project, or in the project path
	// resolves to, which is created if there is none.
	CreateSessionParams struct {
		ClientMsgID string          `json:"clientMsgId"`
		ProjectID   event.ProjectID `json:"projectId,omitempty"`
		Path        string          `json:"path,omitempty"`
		Model       string          `json:"model,omitempty"`
		Name        string          `json:"name,omitempty"`
		Input       *Input          `json:"input,omitempty"`
		// Agent is who runs the session: empty or "native" for omni's own loop, or
		// "claude" or "codex" for that agent, on the person's own login, with no
		// terminal. Such an agent has to be linked and signed in (agent.status), and
		// picks its own model, so Model is refused with it.
		Agent string `json:"agent,omitempty"`
	}
	// ResumeParams reopens an ended session, and carries on a turn that stopped.
	ResumeParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
		// Retry runs the last turn again, if it failed and nothing has been said
		// since, with no new message. Only a person's own client may ask.
		Retry bool `json:"retry,omitempty"`
	}
	// ForkParams copies a session's log, up to fromSeq if given, to a new session.
	// Access the source has lost since fromSeq is granted away at the end of the copy.
	ForkParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
		FromSeq     *uint64         `json:"fromSeq,omitempty"`
		Model       string          `json:"model,omitempty"`
		// Path is an absolute folder for the fork to work in, in place of its
		// source's: it gets that folder as a session started there would, and
		// nothing its source could write. Write access the copied history granted
		// elsewhere is taken back at the end of the copy. The folder may not be the
		// source's own, or inside it, or around it.
		Path string `json:"path,omitempty"`
	}
	// RebuildEstimate is what a fork's first model call has to send again without
	// the parent's cache. A missing field means unknown.
	RebuildEstimate struct {
		ContextTokens *int64 `json:"contextTokens,omitempty"`
	}
	// ForkResult is the new session.
	ForkResult struct {
		Session Session         `json:"session"`
		Rebuild RebuildEstimate `json:"rebuild"`
	}
	// SubmitParams gives a session input.
	SubmitParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
		Input       Input           `json:"input"`
		Urgent      bool            `json:"urgent,omitempty"`
		// Mode is when the input reaches the model: steer (the default) at the next
		// request, after what is running finishes, or now, which cuts off the
		// response being written and the calls that are safe to stop. Only a native
		// session takes now.
		Mode event.InputMode `json:"mode,omitempty"`
	}
	// SubmitResult says the writer has it.
	SubmitResult struct {
		Accepted bool   `json:"accepted"`
		Seq      uint64 `json:"seq"`
	}
	// InterruptParams asks a session to stop its turn.
	InterruptParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		TurnID      event.TurnID    `json:"turnId,omitempty"`
		ClientMsgID string          `json:"clientMsgId,omitempty"`
	}
	// CompactParams asks a native session to compact. See call.sessionCompact.
	CompactParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
	}
	// CompactResult says what was done. With compacted false there was nothing to
	// compact, and nothing was spent. The tokens are of the context, and the second is
	// an estimate. Failing to compact is an error.
	CompactResult struct {
		Compacted    bool  `json:"compacted"`
		TokensBefore int64 `json:"tokensBefore,omitempty"`
		TokensAfter  int64 `json:"tokensAfter,omitempty"`
	}
	// StopParams is a person's stop: see call.sessionStop.
	StopParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
	}
	// StopResult says what a stop reached. Interrupted are the sessions whose turn
	// was told to stop, the one named first. Browser is what became of its project's
	// browser: stopped, not_running, or none for a session that has no browser.
	StopResult struct {
		Interrupted []event.SessionID `json:"interrupted"`
		Browser     string            `json:"browser"`
	}
	// CancelParams ends a session and every session below it.
	CancelParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
	}
	// CancelResult lists the sessions that were ended.
	CancelResult struct {
		Cancelled []event.SessionID `json:"cancelled"`
	}

	// SubscribeParams starts following a session. Omitting from skips history.
	// With tree, child sessions come too, and cursors gives a start for any of
	// them a client has seen. A child with no cursor starts at its beginning if
	// from was given, and at its tail if not. A session the daemon doesn't run is
	// never held for this, so a subscription doesn't stop anything resuming it, and
	// it carries on through whatever writes the session next.
	SubscribeParams struct {
		SessionID event.SessionID            `json:"sessionId"`
		From      *uint64                    `json:"from,omitempty"`
		Tree      bool                       `json:"tree,omitempty"`
		Cursors   map[event.SessionID]uint64 `json:"cursors,omitempty"`
		Deltas    bool                       `json:"deltas,omitempty"`
	}
	// SessionState is one session's state at one seq. The writer takes it in one
	// step, so an entry with a seq above HeadSeq supersedes it and nothing at or
	// below it can be missing from it.
	SessionState struct {
		Session          Session                 `json:"session"`
		PendingApprovals []event.ApprovalRequest `json:"pendingApprovals"`
		Todo             *event.Todo             `json:"todo"`
		TodoStale        bool                    `json:"todoStale,omitempty"`
		Tasks            []event.Task            `json:"tasks"`
		HeadSeq          uint64                  `json:"headSeq"`
		WriterEpoch      uint64                  `json:"writerEpoch"`
	}
	// SubscribeResult is the snapshot. Entries follow it. Tree has the same for
	// each child session known at the time, because cursors are per session.
	SubscribeResult struct {
		SubscriptionID string `json:"subscriptionId"`
		SessionState
		Tree []SessionState `json:"tree,omitempty"`
	}
	// ReadParams asks for a stretch of a session's log. Limit is how many entries at
	// most, and the daemon may return fewer, so a client carries on from Next.
	ReadParams struct {
		SessionID event.SessionID `json:"sessionId"`
		From      uint64          `json:"from"`
		Limit     int             `json:"limit,omitempty"`
	}
	// ReadResult is entries From on, oldest first. Next is the seq to ask for after
	// them. Nothing in it is a snapshot, so it says nothing of the session's state.
	ReadResult struct {
		Entries []event.Entry `json:"entries"`
		Next    uint64        `json:"next"`
	}
	// UnsubscribeParams ends a subscription.
	UnsubscribeParams struct {
		SubscriptionID string `json:"subscriptionId"`
	}

	// CheckpointInfo is one state of a session's working tree. Turn is the turn's
	// number, from 1, and absent for a state no turn made.
	CheckpointInfo struct {
		ID         string           `json:"id"`
		Kind       ckpt.Kind        `json:"kind"`
		Turn       int              `json:"turn,omitempty"`
		TurnID     event.TurnID     `json:"turnId,omitempty"`
		ToolCallID event.ToolCallID `json:"toolCallId,omitempty"`
		AtMs       int64            `json:"atMs"`
	}

	// TodoResult is a session's todo list as it stands, with what each step has come
	// to. Steps is empty for a session with no list. Stale says clients were told the
	// list has fallen behind, and Other is what no step on the list accounts for.
	TodoResult struct {
		Steps []TodoRow `json:"steps"`
		Stale bool      `json:"stale,omitempty"`
		Other StepUsage `json:"other"`
	}
	// TodoRow is one step of a TodoResult. Task is the background task it links to,
	// as it stands now.
	TodoRow struct {
		event.TodoStep
		Task  *event.Task `json:"task,omitempty"`
		Usage StepUsage   `json:"usage"`
	}
	// StepUsage is the ledger's account of a step: the model calls made while it was
	// in progress. CostUSD is absent if none of them could be priced, and Partial
	// says it is a floor, because some of them couldn't.
	StepUsage struct {
		Calls   int      `json:"calls"`
		CostUSD *float64 `json:"costUsd,omitempty"`
		Partial bool     `json:"partial,omitempty"`
	}

	// CheckpointsResult lists a session's states, oldest first, and says how many
	// turns it has had.
	CheckpointsResult struct {
		Checkpoints []CheckpointInfo `json:"checkpoints"`
		Turns       int              `json:"turns"`
	}

	// RevertParams says where to take a session's working tree. Naming nothing undoes
	// the latest turn still in effect. Only dryRun can leave clientMsgId out.
	// UndoTurn puts back only what that turn changed, and leaves what other turns
	// changed to other files. Paths limits a revert to some paths, relative to the
	// session's folder: with UndoTurn, it puts back one file of a turn.
	RevertParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId,omitempty"`
		AfterTurn   *int            `json:"afterTurn,omitempty"`
		TurnID      event.TurnID    `json:"turnId,omitempty"`
		Checkpoint  string          `json:"checkpoint,omitempty"`
		UndoTurn    event.TurnID    `json:"undoTurn,omitempty"`
		Paths       []string        `json:"paths,omitempty"`
		Force       bool            `json:"force,omitempty"`
		DryRun      bool            `json:"dryRun,omitempty"`
	}

	// SetSessionModelParams gives a native session another model from its next turn.
	// The model runs on the backend sessions use now, and has to speak the API the
	// session's history is in.
	SetSessionModelParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		Model       string          `json:"model"`
		ClientMsgID string          `json:"clientMsgId"`
	}

	// SessionModelsResult is what a session's model menu shows. Models are the ones it
	// could go on with, grouped by Providers, with its own marked default. Switchable
	// false says why in Reason: a wrapped agent (Agent) picks its own model.
	SessionModelsResult struct {
		Current    string `json:"current,omitempty"`
		Switchable bool   `json:"switchable"`
		Reason     string `json:"reason,omitempty"`
		Agent      string `json:"agent,omitempty"`
		Backend    string `json:"backend,omitempty"`
		// Effort is the reasoning effort config asks of Current, which a switch
		// takes from config for the new model. Read-only here.
		Effort    string          `json:"effort,omitempty"`
		Models    []ModelInfo     `json:"models"`
		Providers []ModelProvider `json:"providers"`
	}

	// RenameSessionParams gives a session a name. The one it had stays as an alias,
	// and so does its address.
	RenameSessionParams struct {
		SessionID event.SessionID `json:"sessionId"`
		Name      string          `json:"name"`
	}
	// ResolveAddressParams asks what session an address means. A bare session name
	// means this device.
	ResolveAddressParams struct {
		Address string `json:"address"`
	}
	// ListProjectsParams pages through projects.
	ListProjectsParams struct {
		Limit  int    `json:"limit,omitempty"`
		Cursor string `json:"cursor,omitempty"`
	}
	// ListProjectsResult is a page of projects. nextCursor is empty on the last.
	ListProjectsResult struct {
		Projects   []project.Project `json:"projects"`
		NextCursor string            `json:"nextCursor,omitempty"`
	}
	// ProjectRef names a project.
	ProjectRef struct {
		ProjectID event.ProjectID `json:"projectId"`
	}
	// ProjectResult carries one project.
	ProjectResult struct {
		Project project.Project `json:"project"`
	}
	// ResolveParams asks which project holds a path.
	ResolveParams struct {
		Path string `json:"path"`
	}
	// ResolveResult is null if no project does.
	ResolveResult struct {
		Project *project.Project `json:"project"`
	}
	// CreateProjectParams makes a project.
	CreateProjectParams struct {
		ClientMsgID string         `json:"clientMsgId"`
		Name        string         `json:"name"`
		Folders     []event.Folder `json:"folders"`
	}
	// UpdateProjectParams changes a project. A field left out stays as it is, and
	// folders replaces the whole list. defaults is the first shape of project settings
	// (see project.config.*): it sets native.model, bridge and nudge, and turning the
	// bridge on through it needs confirm, as through project.config.set.
	UpdateProjectParams struct {
		ProjectID event.ProjectID   `json:"projectId"`
		Name      *string           `json:"name,omitempty"`
		Folders   []event.Folder    `json:"folders,omitempty"`
		Defaults  *project.Defaults `json:"defaults,omitempty"`
		Confirm   bool              `json:"confirm,omitempty"`
	}
	// GrantFolderParams gives a session a folder. On a tainted session only a person
	// can add a folder or give write where there was none: Token is what
	// approval.decide takes. Narrowing needs none.
	GrantFolderParams struct {
		SessionID   event.SessionID    `json:"sessionId"`
		ClientMsgID string             `json:"clientMsgId"`
		Path        string             `json:"path"`
		Access      event.FolderAccess `json:"access"`
		Token       string             `json:"token,omitempty"`
	}
	// GrantNetworkParams turns a session's network on or off, for every command from
	// the next. On a tainted session only a person can turn it on: Token is what
	// approval.decide takes.
	GrantNetworkParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
		Allow       bool            `json:"allow"`
		Token       string          `json:"token,omitempty"`
	}
	// GrantGitWriteParams lets a session's commands write git's config, or stops
	// them, with the same rule for a tainted session.
	GrantGitWriteParams struct {
		SessionID   event.SessionID `json:"sessionId"`
		ClientMsgID string          `json:"clientMsgId"`
		Allow       bool            `json:"allow"`
		Token       string          `json:"token,omitempty"`
	}

	// ListApprovalsParams narrows approval.list.
	ListApprovalsParams struct {
		SessionID event.SessionID `json:"sessionId,omitempty"`
	}
	// PendingApproval is a request still waiting, and where it came from.
	PendingApproval struct {
		SessionID event.SessionID       `json:"sessionId"`
		Request   event.ApprovalRequest `json:"request"`
		// Digest names this exact request, as the daemon has it. A yes that needs a
		// person names it back, so it answers what was shown and nothing that has
		// since taken the same approval ID. It is keyed with a secret of the
		// daemon's, so it says nothing about what a client wasn't shown.
		Digest string `json:"digest"`
	}
	// ListApprovalsResult is every pending request in scope.
	ListApprovalsResult struct {
		Approvals []PendingApproval `json:"approvals"`
	}
	// ListInboxParams narrows inbox.list.
	ListInboxParams struct {
		SessionID event.SessionID `json:"sessionId,omitempty"`
	}
	// PendingMessage is a message a session has received and not read. Text is what
	// the sender wrote, so it proves nothing. The rest is the daemon's word.
	PendingMessage struct {
		Hop       int64           `json:"hop,omitempty"`
		SessionID event.SessionID `json:"sessionId"`
		From      string          `json:"from"`
		Type      string          `json:"type"`
		Authority string          `json:"authority"`
		Urgent    bool            `json:"urgent,omitempty"`
		Tainted   bool            `json:"senderTainted,omitempty"`
		// Schedule says a schedule sent it, and who wrote that schedule's prompt.
		Schedule *event.ScheduleFiring `json:"schedule,omitempty"`
		Text     string                `json:"text"`
	}
	// ListInboxResult is every message waiting in scope, oldest first in each session.
	ListInboxResult struct {
		Messages []PendingMessage `json:"messages"`
	}
	// DecideParams answers a request. sessionId is optional, and saves the daemon
	// looking through every session for it.
	DecideParams struct {
		ApprovalID  event.ApprovalID     `json:"approvalId"`
		ClientMsgID string               `json:"clientMsgId"`
		Decision    event.ApprovalOption `json:"decision"`
		SessionID   event.SessionID      `json:"sessionId,omitempty"`
		AmendPolicy json.RawMessage      `json:"amendPolicy,omitempty"`
		// Response answers an "ask". Anything else takes none.
		Response json.RawMessage `json:"response,omitempty"`
		// Token is what approval.authenticate gave. Saying yes to a tainted session's
		// approval needs one, or approval.confirm.
		Token string `json:"token,omitempty"`
		// RequestDigest is the digest approval.list gave for the request this answers.
		// With it, the answer goes in only if that request is still the one waiting.
		RequestDigest string `json:"requestDigest,omitempty"`
		// Message is what the person tells the agent with a no, which it reads with
		// the refusal. Only a no takes one, from a client on this device that no
		// session started.
		Message string `json:"message,omitempty"`
		// Stop says the person, with this no, asks the agent to stop trying: nothing
		// more runs in the turn, and the model answers them in words. It takes the
		// same clients as Message, and only a native session that is nobody's child.
		Stop bool `json:"stop,omitempty"`
	}
	// ConfirmParams asks the daemon to ask the person, in a prompt of its own, whether
	// to say yes to one approval that only a person may answer.
	ConfirmParams struct {
		ApprovalID  event.ApprovalID     `json:"approvalId"`
		ClientMsgID string               `json:"clientMsgId"`
		Decision    event.ApprovalOption `json:"decision"`
		SessionID   event.SessionID      `json:"sessionId,omitempty"`
		// RequestDigest is the digest approval.list gave for the request shown.
		RequestDigest string `json:"requestDigest"`
		// Response answers an "ask". The prompt shows it.
		Response json.RawMessage `json:"response,omitempty"`
		// Pressed is the desktop app's word that the person pressed its Allow for this
		// request, in its window, just now. The daemon takes it, in place of its own
		// prompt, only from the signed app itself (appsig), on the connection
		// approval.challenge gave Challenge on, and only for the requests the signed
		// app's press may answer (onePress). From anything else it changes nothing:
		// the daemon asks the person in its prompt.
		Pressed bool `json:"pressed,omitempty"`
		// Challenge is what approval.challenge gave on this connection, for this
		// approval.
		Challenge string `json:"challenge,omitempty"`
	}
	// ChallengeParams names the one approval a challenge is for, and the answer: the
	// button the person pressed. approval.confirm takes the press, with the
	// challenge, only for that approval and that answer.
	ChallengeParams struct {
		ApprovalID event.ApprovalID `json:"approvalId"`
		SessionID  event.SessionID  `json:"sessionId,omitempty"`
		// Decision is the option on the button pressed.
		Decision event.ApprovalOption `json:"decision"`
	}
	// ChallengeResult is one challenge for one approval.confirm on this connection.
	ChallengeResult struct {
		Challenge string `json:"challenge"`
	}
	// AuthenticateResult is a token for answering a tainted session's approvals. It
	// works only from the terminal it was given to, and only for a few minutes, so
	// keep it in memory and ask again.
	AuthenticateResult struct {
		Token string `json:"token"`
	}

	// ListTasksParams narrows task.list. With no state it returns the tasks that
	// haven't finished.
	ListTasksParams struct {
		SessionID event.SessionID `json:"sessionId,omitempty"`
		State     string          `json:"state,omitempty"`
	}
	// ListTasksResult is the tasks in scope.
	ListTasksResult struct {
		Tasks []event.Task `json:"tasks"`
	}
	// TaskRef names a task.
	TaskRef struct {
		TaskID event.TaskID `json:"taskId"`
	}
	// TaskResult carries one task.
	TaskResult struct {
		Task event.Task `json:"task"`
	}
	// WriteStdinParams sends a task input.
	WriteStdinParams struct {
		TaskID      event.TaskID `json:"taskId"`
		ClientMsgID string       `json:"clientMsgId"`
		Data        string       `json:"data"`
	}
	// ReadOutputParams reads a task's output.
	ReadOutputParams struct {
		TaskID event.TaskID `json:"taskId"`
		Offset int64        `json:"offset,omitempty"`
		Limit  int          `json:"limit,omitempty"`
	}
	// ReadOutputResult is a piece of a task's output.
	ReadOutputResult struct {
		Data       string `json:"data"`
		NextOffset int64  `json:"nextOffset"`
	}
)

type (
	// ArtifactCheckParams asks what a file could do, before sending any of it. A
	// session says what it is for, or a model does for a session not started yet.
	// With no name it only asks for the limits.
	ArtifactCheckParams struct {
		SessionID event.SessionID `json:"sessionId,omitempty"`
		Model     string          `json:"model,omitempty"`
		Name      string          `json:"name,omitempty"`
		Size      int64           `json:"size,omitempty"`
		MediaType string          `json:"mediaType,omitempty"`
	}
	// ArtifactCheckResult is what the daemon holds clients to, and its word on the file
	// if one was named.
	ArtifactCheckResult struct {
		Limits  artifacts.Limits   `json:"limits"`
		Verdict *artifacts.Verdict `json:"verdict,omitempty"`
	}
	// ArtifactBeginParams starts an upload, or finds the one this clientMsgId started,
	// which is how a client carries on after a dropped connection. The file itself
	// comes through artifact.write: a client never gives the daemon a path.
	ArtifactBeginParams struct {
		ClientMsgID string          `json:"clientMsgId"`
		Name        string          `json:"name"`
		Size        int64           `json:"size"`
		MediaType   string          `json:"mediaType,omitempty"`
		SessionID   event.SessionID `json:"sessionId,omitempty"`
		Model       string          `json:"model,omitempty"`
	}
	// ArtifactBeginResult says where to write from, and how much at a time.
	ArtifactBeginResult struct {
		ID            event.ArtifactID `json:"id"`
		Next          int64            `json:"next"`
		MaxChunkBytes int              `json:"maxChunkBytes"`
	}
	// ArtifactWriteParams adds a chunk at offset, in base64.
	ArtifactWriteParams struct {
		ID     event.ArtifactID `json:"id"`
		Offset int64            `json:"offset"`
		Data   []byte           `json:"data"`
	}
	// ArtifactWriteResult says where the file has got to.
	ArtifactWriteResult struct {
		Next int64 `json:"next"`
	}
	// ArtifactFinishParams ends an upload. sha256 is optional, in hex.
	ArtifactFinishParams struct {
		ID     event.ArtifactID `json:"id"`
		SHA256 string           `json:"sha256,omitempty"`
	}
	// ArtifactFinishResult is the file as the daemon sees it, ready to be referred to.
	ArtifactFinishResult struct {
		Artifact event.Artifact `json:"artifact"`
	}
	// ArtifactRef names an upload.
	ArtifactRef struct {
		ID event.ArtifactID `json:"id"`
	}
)

type (
	// WatchResult is every session, person escalation and pending approval, which
	// is the state a client starts from. Changes follow it. approvals stays empty for
	// a client without approval.decide.
	WatchResult struct {
		SubscriptionID string            `json:"subscriptionId"`
		Escalations    []Escalation      `json:"escalations"`
		Sessions       []Session         `json:"sessions"`
		Approvals      []PendingApproval `json:"approvals"`
	}
	// UnwatchParams ends a daemon.watch.
	UnwatchParams struct {
		SubscriptionID string `json:"subscriptionId"`
	}
	// WatchSessionParams is daemon.session: a session changed, or is new. It replaces
	// everything the client holds for session.id, its approvals included, so an
	// approval that has cleared is one that is no longer listed.
	WatchSessionParams struct {
		SubscriptionID string            `json:"subscriptionId"`
		Session        Session           `json:"session"`
		Approvals      []PendingApproval `json:"approvals"`
	}
	// WatchRemovedParams is daemon.sessionRemoved: a session has gone from disk.
	WatchRemovedParams struct {
		SubscriptionID string          `json:"subscriptionId"`
		SessionID      event.SessionID `json:"sessionId"`
	}
	// WatchResyncParams is daemon.resync: the client fell behind and the watch is
	// closed. daemon.watch gives it the whole state again, so it loses nothing the
	// log holds, only the steps in between.
	WatchResyncParams struct {
		SubscriptionID string `json:"subscriptionId"`
	}
)

// EntryParams is session.entry: a durable entry, ordered and replayable.
type EntryParams struct {
	SubscriptionID string      `json:"subscriptionId"`
	Entry          event.Entry `json:"entry"`
}

// DeltaParams is session.delta: an ephemeral preview, dropped under load and
// never replayed. The final item has the full content.
type DeltaParams struct {
	SubscriptionID string `json:"subscriptionId"`
	event.Delta
}

// GapParams is session.gap: the subscription is closed, and the client
// resubscribes from the last seq it saw of each session.
type GapParams struct {
	SubscriptionID string          `json:"subscriptionId"`
	SessionID      event.SessionID `json:"sessionId"`
	LastSeq        uint64          `json:"lastSeq"`
}

// UnfollowedParams is session.unfollowed: the subscription goes on, without this
// child. Code and Message say why, as they would for a failed call. A client can
// subscribe to the child by itself, or with another cursor.
type UnfollowedParams struct {
	SubscriptionID string          `json:"subscriptionId"`
	SessionID      event.SessionID `json:"sessionId"`
	Code           string          `json:"code"`
	Message        string          `json:"message"`
}

// Notification names, and the parameter type of each, for the schema.
const (
	NotifyEntry = "session.entry"
	NotifyDelta = "session.delta"
	NotifyGap   = "session.gap"

	NotifyUnfollowed = "session.unfollowed"

	NotifyRosterSession = "daemon.session"
	NotifyRosterRemoved = "daemon.sessionRemoved"
	NotifyRosterResync  = "daemon.resync"
)
