# omni desktop: UI design

**Status: draft for review, 2026-10-30.** Covers the desktop MVP. Protocol version 0.

Mockup of the main screen: [mockups/session.html](mockups/session.html).
Independent review, applied here: [reviews/2026-10-30-design-review.md](reviews/2026-10-30-design-review.md).

This doc designs the UI only. The daemon owns sessions, tools, approvals,
policy, cost and history. Packaging and signing are in the README, and the daemon
sidecar's behaviour is in §4.9. Each decision is marked **[DECIDED]** where earlier omni docs settled it
and **[PROPOSED]** where this doc is suggesting it.

---

## 1. What this app is for

The CLI shows one session in one terminal. The desktop app's job is to let a
person **run several agents at once and always know which one needs them**.

Three questions, in this order, shape every screen:

1. What needs me right now?
2. What are my agents doing?
3. What did they change, and what did it cost?

The audience includes semi-technical users who won't use a CLI. So the
app uses plain words, and raw detail (tool input, seq numbers, model calls) is
one click away and never in the way.

### Rules

| Rule | What it means here |
|---|---|
| **The log is the state** | The UI is a function of `session.entry` items plus snapshots. Nothing durable lives in the app |
| **No decisions in the client** | The app never works out a session's state, whether something needs approval, or a price. If it would have to, that is a daemon gap (§11) |
| **No private shortcuts** | Only the public protocol, the same one the CLI uses **[DECIDED]** |
| **Unknown is not zero** | A missing cost shows nothing, never `$0.00` and no warning. `unknown` state stays `unknown` |
| **Enums are open** | Every item kind, state, tool kind and subject type has a fallback row |
| **Agent text is hostile** | Anything a model or tool wrote is untrusted, however it is shown (§9) |
| **Never overstate safety** | `folderEnforcement: agent` is never drawn as a boundary. Taint is always visible |

### Not in this app

No editor, file tree, git client or embedded terminal. Wrapped agents keep their
own UI in their PTY **[DECIDED]**. No policy editing until the daemon has an API for it.

---

## 2. Where things live

| Concern | Daemon | Desktop |
|---|---|---|
| Sessions, turns, tools, sandbox | Owns | Shows |
| Session state, pending approvals, todo, tasks | Folds from the log | Shows the snapshot, applies newer entries |
| Approval outcome, first-wins race | Decides | Sends a decision, shows who won |
| Cost, usage, context size | Reports | Shows what is reported, never adds it up |
| History | Stores | Holds a window in memory, keeps nothing on disk |
| Item merge (latest wins by `item.id`) | | Reducer in the TS client, shared with the phone |
| Which session is open, pane sizes, theme, unsent drafts | | Local view state, in the app's own storage |
| Notifications, dock badge | Provides the data | Owns the OS integration |

---

## 3. Layout

One window, three columns. **[PROPOSED]**

```
┌────────────┬───────────────────────────────────────┬──────────────┐
│ Sidebar    │ shop-api / backend-orders   ● Needs you│ Changes  3   │
│            │ claude-sonnet-5 · sandboxed · 42% ctx  │ Plan    2/4  │
│ ⌘K Search  ├───────────────────────────────────────┤ Tasks    1   │
│ + New      │                                       │ Session      │
│            │  You                                  ├──────────────┤
│ NEEDS YOU 2│  Add a 422 for invalid orders         │ M orders.go  │
│  ● backend │                                       │   +41 −6     │
│  ● billing │  Reading api/orders.go and 3 others ▸ │ M orders_te… │
│            │  Edit api/orders.go           +41 −6 ▸│   +88 −0     │
│ shop-api   │                                       │ A errors.go  │
│  ◐ frontend│  ┌ Needs your approval ────────────┐  │   +12 −0     │
│  ○ cleanup │  │ Run with network access         │  │              │
│   └ ○ docs │  │ $ go test ./...                 │  │              │
│ billing    │  │ Agent says: needs the test db   │  │              │
│  ✓ refactor│  │ [Allow once]        [Reject]    │  │              │
│            │  └─────────────────────────────────┘  │              │
│            ├───────────────────────────────────────┤              │
│ daemon ●   │ Message backend-orders…        [Send] │              │
└────────────┴───────────────────────────────────────┴──────────────┘
```

- **Sidebar (252px, ⌘B hides it):** attention list, then sessions by project.
- **Centre (flexible, text column capped at 720px):** one-line header across the centre
  and rail, transcript, composer.
- **Rail (288px, ⌘\\ hides it):** compact cards for the current session.
- Below 1040px the rail starts hidden and floats when asked for, and below 760px the
  sidebar does too. What you chose for a wide window is kept.

One session shows at a time in the MVP, with no tabs or split view. The sidebar
and ⌘K are how you move. Split view waits until people ask for it.

---

## 4. Screens

### 4.1 Sidebar

**Needs you** sits at the top and appears only when non-empty. It lists sessions
in `requires_action`, plus `stuckWriter` sessions and sessions whose last turn
failed, oldest first so nothing gets buried. A count badge sits on the heading.
Clicking one opens the session, scrolled to the first pending approval.

**Pinned** comes next, when anything is pinned. Pinning is local view state.

**Projects** follow. Sessions sit under their project, newest activity first.
Child sessions nest under their parent, collapsed unless one needs attention. A
collapsed parent shows the worst state of its children, so an approval can't hide
inside a tree. Ended sessions collapse into "Ended (12)".

A row is: state glyph, name, and a right-aligned hint (time, or `tainted` in
amber). Sessions with no `projectId` go under "No project". Rows have a context
menu: Pin, Mark as read/unread, Mark as done, Fork, Cancel, Copy ID.

**Names.** Most sessions have no name today, and `Address` is never set. Until the
roster provides a title (G8), a row shows the name if there is one, otherwise a short
excerpt of the first prompt if the roster carries it, otherwise the relative start
time ("Session, 2h ago"). A blank row is never acceptable.

**Nesting** comes from `Session.parent`, not `child_session` items, which a windowed
transcript may never see.

**Wrapped session state.** `unknown` means no process is writing the session, or
its writer has stopped answering. Every call reports the same state, so a row
doesn't flip when clicked (G20, since closed).

**Finished is different from idle.** The state table can't tell "nothing to do"
from "just finished, go and look", so attention is a second channel beside state:

| Attention | Means | Shows | Cleared by |
|---|---|---|---|
| Blocked | Can't continue without you | Amber dot, in Needs you, counts on the dock | Answering it |
| Failed | The last turn failed or stopped early | Red dot, in Needs you, doesn't count on the dock | Opening it, or Mark as done |
| Unread | New entries since you last looked | Accent dot on the row, stays in place | Opening it, or Mark as read |

Unread is local: each session's last viewed `seq` compared with `lastSeq`. It
never counts as blocked, since reading is optional and approving isn't. Mark as
done only clears the dot, and it returns if the session needs you again. It
doesn't stop or archive anything.

| `state` | Glyph | Word | Colour |
|---|---|---|---|
| `requires_action` | ● filled | Needs you | Amber |
| `running` | ◐ animated | Running | Accent green |
| `waiting_for_capacity` (specified, nothing emits it yet) | ◐ static | Waiting for capacity | Muted |
| `idle` | ○ | Idle | Muted |
| `ended` | ✓ | Ended | Faint |
| `unknown` | ? | Not running | Muted |
| any other | · | The raw value | Muted |
| `stuckWriter` set (overrides) | ! | Not responding | Red |

State never relies on colour alone. The word is always available as the tooltip
and accessible name.

### 4.2 Home

Shown when no session is open, and at launch if the last session has gone. A heading
says what matters ("2 sessions need you"), then Needs you, Running and Recent, with New
session beside the heading. With no sessions at all, it shows that button, a sentence on
what omni does with a folder's files, and the two keys worth knowing. Below them, a short
list of office tasks to start from (src/renderer/src/examples.ts). A click opens New
session with the task's words in the prompt, where the person picks the folder, can change
the words, and sends it with Create: nothing runs from the list itself. That screen keeps
omni's own terms out (no taint, MCP or daemon), and each example says what not to touch.

### 4.3 New session

A small dialog over the current screen, not a page.

- **Project:** a picker of `project.list`, plus "Choose folder…". The native
  dialog returns a path and the app sends `project.resolve`, only to tell you what
  will happen: if it returns null, the dialog says "This creates a new project",
  because `session.create { path }` does that silently.
- **Model:** the project default, or blank for the daemon's default. Free text
  until the daemon lists models (gap G5).
- **Prompt:** optional. Enter creates and opens the session.
- `folder_too_broad`, `folder_taken` and `name_taken` show inline with what to do
  next.

This starts **native sessions only**, because `session.create` has no way to
start a wrapped agent. See question 1 in §13.

For a person who linked Claude Code or Codex, a control at the top offers them.
Picking one swaps the prompt and model for `agent.command`'s line, with Copy, to run
in their own terminal. The app starts nothing. The dialog stays open and opens the
session when `daemon.watch` shows it, by `kind`, `atMs` and project or folder, and
closing it only stops waiting. A roster match can't tell two sessions apart, so if
someone starts another one there at the same moment, it may open that one. A refusal
shows inline, like the folder ones, and a signed-out agent's gives the login command.

### 4.4 Session header

One line: state mark and session name, then the state word only when it's asking for
you. The name opens a menu with Transcript view, Show changes and Copy session ID. Fork
and Cancel join it when they're built. The rail toggle sits on the right. Stop moved to
the composer, next to where you act (§4.6), and model and containment moved under it
and into the rail. Context is in the rail only. The model shown is the one the last turn
was charged for, and the session's own before any turn has said.

Context shows tokens used ("101k") with no percentage until the daemon reports
`context.size`. Cost isn't shown at all until something sets it (G4), and it will never
read `$0.00` for unknown. Neither is estimated here.

| `folderEnforcement` | Shown as |
|---|---|
| `sandbox` | "Sandboxed", folders listed in the Session tab |
| `agent` | "Folders not enforced" with a tooltip: only as strong as the agent's own controls |
| any other | The raw value, never as enforced |

A tainted session gets a thin amber strip under the header: "This session read
untrusted content. Tools may need approval." It stays for the life of the
session and links to the `taint` item.

### 4.5 Transcript

Grouped by turn, in the position each item was first seen. An updated tool call
changes in place; it doesn't jump to the bottom.

Turns are seq ranges bounded by `turn_started` and the terminal notices, not
`turnId`. Items written through the API have no `turnId`, including the
`user_message` that starts a turn, decisions, interrupts and grants. They join the
open range.

| Item | Rendering |
|---|---|
| `user_message` | "You" block. `source` of `parent`, `peer` or `system` gets its own label and muted treatment, because it wasn't typed by you. The `delivered:` copy of a `peer_message` is what the model read, so it only shows in Verbose |
| `assistant_message` | Sanitised markdown. `commentary` is quieter, `final_answer` is full weight |
| `reasoning` | Collapsed "Thought" line |
| `tool_call` | One grey line: icon by `toolKind`, `title`, how it ended if not well. Expands to the command, then output as text with ANSI stripped, the daemon's note, then exit code and time. Anything else stays as JSON, and Verbose always adds the raw JSON |
| `diff` | Attached to its tool row: per-file `+41 −6`. Opens in the Changes tab |
| `todo` | No row. Updates the Plan tab, with a small "Plan updated" line |
| `approval_request` | Approval card (§5), or a one-line record once decided |
| `approval_decision` | Folds into its request's line, by `approvalId`: "Allowed once by you". One decision can produce two entries with different item IDs, so never count by item |
| `peer_message` | Card, below. `body` is shown as untrusted text |
| `task` | One line, also in the Tasks tab |
| `child_session` | Card with name, state, and a link in. `result` shows inside it when done |
| `usage` | What the reply cost, once its turn is over, if every call of it had a price. The rail shows how full the context is, and the model |
| `compaction` | Divider: "Earlier messages summarised", expands to the summary. Originals stay reachable by scrolling |
| `taint` | Amber line with `reason` and `source` |
| `folder_grant` | One line: "Given read/write access to …" |
| `notice` | By `code` (below) |
| `model_call`, `context_prefix`, `model_output` | Hidden in Normal, shown in Verbose |
| unknown kind | Generic row: the kind and an expandable JSON view **[DECIDED]** |

**Three transcript views**, from the session menu, for that session only:

| View | Shows |
|---|---|
| **Normal** | The table above, with tool calls collapsed |
| **Thinking** | Normal plus `reasoning` expanded |
| **Verbose** | Every item expanded, raw kinds and `seq` numbers visible |

That gives developers the raw view with no separate screen, and keeps the default
plain for everyone else.

**Live strip.** It's the status line above the composer: a spinner, what's happening, and the elapsed time. While a session is `running`, a slim strip
sits directly above the composer, so you never have to open a tab to see what's
happening. It shows the latest in-progress tool's `title`, or the current todo step
once something produces todos, and how long the turn has been going. While a card waits it steps aside, because the header, the card and the pill already say
so. It's the only place elapsed time ticks. `model_retry` reads "Retrying…" here. After 60s with no new
entry it reads "No activity for 2m", which tells you to look, not that anything is
wrong.

**End of turn.** A turn that changed files ends with a one-line summary, "3 files
changed +141 −6", that opens Changes. Turn time sits beside it. The reply's cost
closes the turn, the session's sits under the composer, and today's is on Home.

**Since you were last here.** Opening a session with unread entries scrolls to a
"New since you left" divider at the last viewed `seq`, rather than the bottom. If
the turn has finished, the final answer is one click away from the divider.

**Runs of tool calls collapse.** Three or more consecutive finished `read`,
`search` or `think` calls become "Read 4 files, searched 2 times ▸". `edit`,
`delete`, `execute` and anything failed always stay visible, so a change can never
hide in a group. `in_progress` rows stay out of groups. So do `pending` ones: every
call in a step is logged as `pending` with `toolKind: other` before any of them run,
so grouping those would make labels flip.

**Notices.** `turn_started`, `turn_completed` and the `session_*` command notices
draw nothing or a quiet end-of-turn line. `turn_failed`, `turn_interrupted`,
`response_stopped`, `tool_outcome_unknown` and `sandbox_unavailable` are visible
rows. An unknown code shows its `text` at its `level`. The app must not depend on
this table to function.

**`ToolStatus` `unknown`** reads "May have run. Nothing recorded how it ended."
It is not shown as failed. A tool left `pending` or `in_progress` in a session with
no open turn reads "Not finished", never a spinner.
 A tool output is shown as text in a scrollable box,
with ANSI stripped, capped at a few hundred lines with "Show all".

**Scrolling.** The view sticks to the bottom only while you're at the bottom.
Scrolling up pauses it and shows a "Jump to latest" pill. A new approval never
moves your scroll position; the pill changes to "Needs your approval ↓".

**Streaming.** The entry for a streaming message only arrives after the response
ends, so a `session.delta` for an unknown `itemId` creates a **provisional row** at
the tail, keyed by `itemId` and `field`. Any entry with that ID replaces it, and a
terminal turn notice clears what's left. Deltas travel on a separate channel and can
arrive after the final entry, so a delta for an item that already has an entry, or a
turn that has ended, is ignored. Reasoning deltas carry the message's ID today, not
the reasoning item's (G19).

Provisional text renders plain. Markdown is only parsed at the end, or at most every
150ms, so a long reply can't stall typing. Motion is limited to a caret.

#### Messages between sessions

A `peer_message` is a card with a border of its own, because it was neither typed by
you nor written by omni. Display only: sending and an inbox are later work.

- **The header is the daemon's.** Type, sender, authority (`Parent session`, `Child
  session`, `Other session`), `Urgent`, and `Sender tainted` in amber. Nothing the
  sender wrote reaches it. A word this build doesn't know shows as it came.
- **The sender is an address,** from `session.resolve`. Its name is only a fallback, and
  a title never stands in, because a prompt can write one. `gone` reads "a session
  that's gone", with the ID on hover. Until the daemon says, it's the ID. It's asked
  again when the roster's names change.
- **An answer links to its question.** The question went out from this session, so on
  this log it's a `message` tool call, matched on the ID in its result. The link goes to
  that row. If it's outside the window, the card says so.
- **Waiting is read from the log, as the daemon's inbox does.** A message with no
  `delivered:` copy hasn't reached a model, and the card says what it's waiting on. A
  fork keeps its source's log and none of its mail, so nothing before `session_forked`
  waits.
- **A sender's own row says how it went,** on the `message` tool call: `Refused` and
  open to the daemon's reason, `Left waiting`, or `Waiting for an answer`. A refusal
  never reaches the other log. A failed question stays `Failed`, because one to a parent
  can fail after it was sent.

### 4.6 Composer

A rounded box that grows to 38% of the window, with Send as an icon and Stop beside it
while a turn is open. Under it, read-only and quiet: containment, model and tokens. They
aren't controls, because the daemon has no way to change them (G15).

Multi-line, Enter sends, Shift+Enter is a newline.

**Attaching.** `+`, dragging onto the session, and pasting a file all add a chip above
what you're typing, with a name, a size and a remove. All the composer does is forward
the file and show what the daemon says: `artifact.check` gives the limits for the `+`
tooltip, and `artifact.begin` and `artifact.finish` refuse a file in words the chip
shows, before anything is sent. A refused file holds Send until it's taken off, so a
message never goes without something it looks like it's going with. A pasted screenshot
gets a chip and that refusal, because images aren't supported on native models yet. In
the transcript a file is a chip, not the daemon's note to the model.

| Session | Composer |
|---|---|
| `idle` | Send |
| `running`, `requires_action` | Send still reads Send, and the sent item carries the "Queued" marker. Stop sits beside it |
| `ended` | Replaced by a Resume button |
| `stuckWriter` | Replaced by the reason and a Force stop action. Its confirmation names the process, says it kills the agent in someone's terminal, and starts on Cancel. Then `session.killWriter` |
| `inputRefused` | Replaced by the daemon's words. It's set on a session in a terminal, whose agent reads that terminal and nothing else, so `session.submit` refuses it with the same words and `session.interrupt` refuses too, which turns ⌘. off as well. The app adds no reason of its own, and doesn't decide this from `kind` |
| `session_busy` on subscribe | "Another process has this session." Transcript unavailable, Retry offered |
| Grants lack `session.prompt` | Hidden, with "You can watch this session from here" |

**Sending is optimistic.** The message appears at once as "Sending…" under a
`clientMsgId`, and swaps to the real item when `session.submit` returns a `seq`
and that entry arrives. If the call fails the text stays, with Retry using the
same `clientMsgId`. Text is never lost: drafts save per session in local storage.

**Stop** sends `session.interrupt`, and the button reads "Stopping…" until
`turn_interrupted` arrives, because the turn doesn't end the moment you click.
**Cancel session** sends `session.cancel`, which ends children too, so it asks for
confirmation and says so.

**Queued messages** appear directly above the composer, marked "Queued", and stay
there until the session picks them up, so they read as yours and not yet seen. A queued message is already in the log,
so it can't be taken back today (gap G14). The UI says "Queued" rather than offering
an Undo it can't honour.

**Composer details.** Up in an empty composer recalls the last message you sent, so
a correction after Stop is one keypress. Esc, with the composer focused and the
session running, is Stop. The placeholder names the session ("Message
backend-orders…"), so you can tell where you're typing after switching. The composer
keeps focus across session switches.

### 4.7 Rail

Compact cards, always visible, each collapsible. This replaced tabs, because a tab hides
the thing you glanced over to see.

| Card | Contents |
|---|---|
| **Environment** | Project, folders with access, model, containment, whether it's in a terminal, session ID with Copy |
| **Context** | Tokens used, and a meter only if the daemon reports `context.size`. No card until there's a number. Cost joins it when something sets one (G4) |
| **Changes** | Total `+ −`, then files changed in the loaded range, latest diff per path, saying so if older history isn't loaded. Click for the diff view |
| **Plan** | Latest `todo`, once the turn is over. While it's open the plan is pinned under the latest message. Hidden when there's none, which is always in the MVP |
| **Tasks** | Live tasks. Hidden when there are none |

Nothing here opens itself or takes focus.

### 4.8 Diff view

Opens over the transcript and the rail, because code needs the width. The file list moves
into a menu on the path in its header, with previous and next beside it.
Side-by-side by default **[DECIDED, 10 Daemon and clients]**, unified below 900px
or by toggle. `J`/`K` move between files, `Esc` closes.

Rows are one height so a huge file can scroll, which means a long line can't wrap. The
body scrolls sideways instead, as wide as the longest line.

We only have `patch`, so there's no "expand context" until `workspace.read` exists
(gap G7). `binary` shows a one-line note, and `add`, `delete`, `move`, `copy` show
as labels. A change with no `patch` shows just its counts.

Large diffs are the performance risk: the app has to stay smooth on large sessions.
Rows are virtualised and highlighted off the main thread. A file over 5,000
changed lines opens collapsed.

### 4.9 Connection and error states

A daemon that restarts mid-turn doesn't carry on by itself, because that would spend
money with nobody asking. The turn stays open, the session reads idle with a
`stopped` hint in the sidebar, and a strip above the composer offers Continue, which
sends `session.resume`. Sending a message carries on too.

These are full-window only when nothing can work. Otherwise a slim bar sits under
the header and the content stays readable.

**The startup check.** Before each connection, the main process asks whether a daemon
answers on the socket. Anything that answers counts, whoever started it, and the app
never stops or replaces it. A protocol mismatch still counts as answering, and shows
as a mismatch. If nothing answers, the packaged app starts its bundled daemon.

- It starts detached, as `omni serve`, so it outlives the app: sessions belong to the
  daemon, and quitting the app stops nothing. A later launch finds it answering.
- It gets PATH from the login shell and nothing else from it, because an app opened
  from Finder has only launchd's PATH, and every command in a session inherits that.
- It's the only way to reach a start from the app, so a start must stay free of model calls.
  `npm run package` measures that on the binary it's about to ship.
- A daemon that dies within 30 seconds of being started isn't started again until
  someone presses Try again. One that dies later comes back by itself, so a crash
  while the window is closed doesn't silence notifications.
- A failure stands until someone retries, but the check keeps looking, so a daemon
  that appears or recovers clears the screen by itself.
- If it's held by a process that doesn't answer, the app doesn't touch it, and says
  which pid it is. It may be one the user started.

| Situation | UI |
|---|---|
| Connecting | Quiet spinner, only after 300ms |
| Daemon unreachable, in a build with no daemon of its own | Full window: what's wrong, Retry, details. Reconnects by itself with backoff |
| Bundled daemon missing or won't run | Full window: reinstall, Try again |
| Lock held, nothing answers | Full window: names the pid, leaves it alone, Try again |
| Daemon failed to start, or keeps dying | Full window: its last log lines, Try again |
| Lost the connection mid-session | Bar: "Reconnecting…". Transcript stays, composer holds text. Actions are disabled, never queued |
| `version_mismatch` | Full window saying which side is older and how to update it |
| `session.gap` | Silent resubscribe. One child's gap closes the whole tree subscription, so it resends every cursor. A visible bar only if it repeats |
| `gone` | "This session was deleted", and it leaves the sidebar |
| `not_permitted` | The control should already be hidden. If not, an inline message |
| `budget_exceeded` | Inline in the transcript, with the daemon's message |
| `rate_limited` | Waits `retryAfterMs` and retries once, then shows it |
| `internal` | Toast with a Copy details button |

Reconnect resumes on its own, with no user action, and the transcript must not
flash or re-scroll.

### 4.10 Command palette and shortcuts

⌘K searches sessions by name and project, runs actions, and, from two characters,
asks the daemon (`session.search`) for the sessions where the words were said or
done. Those come last, under **Said or done**, so an answer arriving moves nothing
already listed, each with its matching line and the lines around it. Opening one
loads history back to the match, opens the row that holds it and marks it.

| Key | Action |
|---|---|
| ⌘K | Palette |
| ⌘N | New session |
| ⌘1…9 | Jump to the nth item in Needs you. An entry keeps its number for as long as it's listed, so a number never changes under you |
| ⌘. | Stop |
| ⌘\ | Toggle inspector |
| ⌘B | Toggle sidebar |
| ⌘, | Settings |
| ⌘⇧D | Open Changes |
| Page Up, Page Down | Scroll the transcript, from the message box |
| `?` | Shortcut list |

There is **deliberately no global shortcut for approving** (§5).

**Focus.** Opening a session puts you in its message box, and so does closing the diff or
answering a card, so typing never goes nowhere. A card still never takes focus when it
arrives (§5). Every dialog holds Tab, closes on Esc and gives focus back (`useDialog.ts`).
The transcript is a Tab stop, so its own keys work once you're on it. Fields show the same
green as any other focus. Only the composer stays quiet, because it nearly always has it.

Sidebars in later phases (Peers, Ledger, Policy, Channels) appear only when the
daemon advertises the capability. The MVP shows no empty placeholders for them.

---

### 4.11 Settings

⌘, or the sliders button at the foot of the sidebar opens a modal in the style of Claude's
own: a list on the left, one section on the right. Everything that decides or stores
anything is the daemon's, and the CLI can do the same with `omni status`, `omni agents` and
`omni models`, `omni gateway`. The app draws what the daemon reports and forwards clicks.

| Section | Holds | Stored |
|---|---|---|
| General | Theme, the transcript view a session opens with, keep-awake and keep-awake on battery | This Mac |
| Notifications | Approvals (banner, badge, off), finished or failed (banner, off), sound, dock bounce (§6) | This Mac |
| Models & accounts | The default model, and a card per agent | The daemon |
| API providers | A row per provider omni can use, with its key and the projects it covers, a daily spend cap, then each gateway: add, test, use, remove | The daemon. Provider keys in the OS keychain, gateway keys in `~/.omni/credentials` |
| Sandbox & privacy | What confines a session, and what omni keeps. Read-only | The daemon |
| MCP servers | HTTP servers' sign-ins, from `mcpAuth.*` | The daemon, in the keychain |
| This project | The project's own settings, from `project.config.*` | The daemon, in the project's record |

Keep-awake and notifications live in the main process, in `prefs.json` under the app's
user data, because they work with no window open. Theme and the transcript view are the
renderer's, because they have to be there for the first paint.

**Agent cards.** One for Claude Code and one for Codex, from `agent.status`.

| State | Shows |
|---|---|
| Not installed | Says so, and Check again |
| Not signed in, or an answer omni can't read | The command to run in your own terminal, a Copy, and Check again |
| Signed in | How, and **Use Claude Code in omni**, beside the words that it runs on your account under the agent's own permission rules, not omni's sandbox |
| Linked | The same words, that starting it from the app isn't here yet, and Stop using in omni |

omni doesn't run logins, so there's no sign-in button. A card rechecks when the
window gets focus, because that's when someone has just been to their terminal, and a
turn that fails on an expired login shows the same command. The click is the link: it
records a choice with `agent.link` and starts nothing. Starting these agents isn't built yet.

**API providers.** One place answers what omni's own sessions can call, and with whose key, laid out like Claude Code's third-party provider settings. Each provider is a row, from `key.list` and the rest of `model.list`'s catalog: its name, whether a key is added and when, which projects it covers, and its actions. A provider that omni.conf sets up, such as a server on this machine, is a row with nothing to change. Gateways follow, under their own heading.

| State | Shows |
|---|---|
| No key | Add key |
| Adding | A password field, and this project (the default) or every project. With no session open there's no "this project", so it asks for one rather than guessing |
| Covers some projects | Their names, Enable or Disable in the open session's project, Every project, Replace, Remove |
| Covers every project | Every project, Only this project, Replace, Remove |
| The first key | What `[budget]` allows and a daily spend cap, through `budget.setDayCap`. While omni.conf sets the cap the field is read-only and the daemon's sentence says where |

**Provider keys.** Unlike a gateway's, a provider key never goes over the renderer's connection. The field is uncontrolled, so React state never holds it. On Add the page reads it once and empties it, and the preload's `keys.add` hands it to the main process, which opens its own connection, sends `key.add`, and answers with the daemon's result, which has no field for a key. An answer or error that quotes the key has it taken out, and the handler never throws, so Electron logs nothing. The main process also drops a frame on the shared connection that reads as a `key.add`, so the app's own code can't send a key there by mistake. That filter is a text check, not a boundary: the daemon trusts the renderer in full, so a renderer that runs hostile code can reach `key.add` (or anything else) however a frame is spelled. The boundary is that no agent text runs as code in the renderer (§9).

A session refused for a missing key (`session_cannot_run`, naming `omni key add` or `omni key enable`) gets a card under the notice. It checks `key.list` now, and offers to enable the key in the session's project with `key.scope`, or opens API providers on that provider and project to add one.

**Inference gateways.** The section opens on where prompts go now, in the daemon's sentence, and the same sentence is under Default model. It's also what a person reads and agrees to before **Use for new sessions** takes effect, and before the Default model picker moves to another backend. While real credentials are held the daemon's words for that sit under it.

| State | Shows |
|---|---|
| None | A sentence and Add a gateway |
| Adding or changing | Name, URL, default API style, how it gets a key, how the key is sent on an Anthropic-style gateway, models by hand, routing headers. **Save and test** saves, sends a key if one was typed, and tests |
| No key yet | A key field on the card |
| Waiting for real keys | Saved. Test says it didn't run and why, in amber, because nothing failed |
| Ready | A model, Use for new sessions, Test, Replace key, Edit, Remove |
| In use | The same, with Stop using |
| Declared in omni.conf | Test and Use only, and says to change it there |

The app decides nothing here. It sends what was typed: `gateway.save` reads headers and refuses a URL, and every problem, sentence and note is the daemon's, shown as it is. A failed test is red, and a card keeps the result until its key or settings change. Colour stays state: nothing is green until a call has worked.

**Keys.** A key is typed in a password field in this page, goes in `gateway.setKey`, and is dropped. No answer has a field for one, so the app can't show it again. This page also draws agent text, so a compromised page could read a key while it's being typed. The user chose that on 2026-11-02 over a window of its own in the main process, because this app is only an interface. An MCP token still goes through a terminal.

**This project.** Settings for one project, over `project.config.get`, `.set`, `.unset`, `.replace` and `.history`. It opens on the project of the session that's open, and a menu picks another. The groups are Model, Budget, Permissions, Sandbox, Skills, Sessions and child sessions, Bridge and nudge, and Schedules, then MCP servers and per-model limits (a table per name, added by name), then **Edit as text**, the change history and Sharing. Every scalar key the daemon lists in `keys` has a field, and `native.backend`-style global-only keys have none. `[[route]]` rules and anything else with no field are written in Edit as text, through `project.config.replace`.

| Part | Shows |
|---|---|
| A field | Its label, a chip with the layer the value comes from (Built-in default, Global, Repo file, Project, Environment, Command line; the title is the daemon's own source, with file and line), and the control. **Save** shows once the text changed. **Reset to inherited** shows when the project itself holds the key, and sends `project.config.unset` |
| A refusal | The daemon's sentence, under the field it was for, in red, with the field marked invalid. The app validates nothing: a number goes as typed, so the daemon says it isn't one |
| Kept tighter | `tightened` from the daemon, in amber: the project asked for a looser value and a lower layer's stricter one still applies |
| A loosening | Every write is sent without `confirm`. If the daemon answers `confirmation_required`, a card says what becomes allowed, in a sentence per `data.loosened` entry with the daemon's `path: from → to` under it. **Allow this** sends the same write with `confirm`; **Cancel** sends nothing. The app never classes a change itself, and a card with nothing to list can't be allowed |
| Stale | `settings_changed` writes nothing. The settings are read again and the person makes the change again. Every write carries `ifRev` |
| History | `project.config.history`, newest first: who, how, when, and what each change loosened and whether it was confirmed |
| Sharing | A heading and a sentence, no controls. It waits on sharing in the daemon |

The project's own text is read in the renderer (`toml.ts`) only to show what the project holds, because the daemon's `entries` print lists and rules as text or a count. Anything that reader can't make out (an inline table, a date, a `[[route]]`) is marked "can't edit" and left to Edit as text, rather than guessed at.

**MCP servers.** A sign-in shows the host it goes to, and waits for a yes, before
`mcpAuth.open`. The browser then opens only if the address really is at that host, and
the screen moves on when `mcpAuth.status` says so. A token stays out of this app: it would
cross the renderer, so the section gives the `omni mcp token` command instead.

A session offers the same sign-in where it's needed. The daemon writes an `mcp_sign_in`
item when a server wants a person, and the row draws that item and nothing a model or a
server said. The row runs the same steps as this section: **Sign in** starts `begin`, the
yes comes after it, and nothing opens without both clicks. A step-up is the same row with
**Sign in again**. A token gets the command, quoted for a shell, and a server signing in
can't satisfy gets no button. Only the newest row for a URL shows.

## 5. Approvals

Approvals are the one place a UI mistake has real consequences, so they get the
strictest rules in the app.

**Where they show.** Inline in the transcript at the item's position, in Needs
you, and as a count on the dock. There is one card per request, wherever it
appears: same component, same state.

**The card shows, in order:**

1. **What it grants, in the app's voice**, from `subject.escalation` once the daemon
   sends it (G18). "Grants: network" or "Grants: writes outside the session's
   folders". Today the scope exists only in the agent-facing `title`, which is the
   weakest place for the most important line.
2. The exact subject: for `tool`, the tool and full `command` in monospace. There is
   **no inner scroll**: the card grows, and the buttons sit under the last line, so
   reaching them means passing the whole command. Runs of more than two blank lines
   collapse into a visible "⋯ 170 blank lines", and a line count sits beside "Exact
   command". Tabs, `\r` and zero-width characters render visibly.
3. Why it was raised, always as a quoted "The agent says: …" block, including `title`
   and `reason`. `reason` is the model's own text today, so a value that looks like a
   code gets no special treatment. Plain sentences for daemon reasons wait for G10.
4. Buttons for exactly the listed `options`, and nothing else. Labels are mapped
   from the known values, and an unknown option shows its raw value. Where a reject
   option exists, there's also **Reject and tell it why**: reject, then focus the
   composer. No daemon change needed.
5. A countdown when `expiresAtMs` is set.

**Button weight.** Allow once and Reject once are equal. `allow_always` is a
secondary action with a confirmation that says what it covers. Reject is never the
visually loudest, and neither is Allow, so the layout doesn't steer the answer.

**Guarding against accidents:**

- A card appearing never takes focus, so typing in the composer can't answer it.
- Enter and Space do nothing on a card until the user has moved focus there.
- A new approval never moves your scroll position, even when you're stuck to the
  bottom: the view stops following and the pill appears, so a card can't slide under
  the pointer. That replaces a click delay, which only teaches double-clicking.
- Tainted sessions show the taint strip inside the card too, from `Session.tainted`
  only, never from `reason`.
- Who may answer is the daemon's rule. `Session.approvalRefused` says what it would
  refuse from a client with no token, so the card offers only `answers`, shows `reason`
  as it came, and gives `command` to copy. There's no way to get a token from here, and
  there shouldn't be. A question drops its form the same way, since nothing
  filled in could be sent.

**A turn that ended.** A request can outlive its turn today (G17), so a Stop leaves a
live card for a command that will never run. The daemon has to fix that. The UI must
not guess from turn notices, and this blocks M2.

**After deciding.** `approval.decide` always sends `sessionId`, or the daemon reads
every log to find the approval. The button shows pending until it returns.
`already_decided` isn't an error: the card reads "Already answered: allowed once by
your phone". It collapses to one line on the matching `approval_decision`.

**Subject types.**

| `subject.type` | Card |
|---|---|
| `tool` | As above |
| `message` | The outbound text to read, and where it's going. Nothing produces this yet, so fallback only for the MVP |
| `ask` | A question from an MCP server: who's asking from `subject.source`, its words quoted, a form from `responseSchema` (flat, with string, number, boolean and enum fields), and that the answer goes to the server. **Send answer** waits for a complete form. A form it can't draw shows raw and can only be declined |
| any other | `title` and raw JSON, marked as unrecognised. Buttons still follow `options` |

---

## 6. Notifications

The main process watches for sessions entering `requires_action`, ending, or
failing, so they work with the window closed.

- An OS notification fires only when the window isn't focused, or the session
  isn't open. Clicking opens that session at the approval.
- There are two kinds now, each set separately to banner, badge or off: approvals
  and finished or failed. Questions (`ask`) become a third when something emits them. Sound and dock bounce are separate
  settings, with bounce off by default. Finished has no badge level, because the
  badge means "blocked on you".
- Text is the session name and a fixed sentence ("backend-orders needs your
  approval"). Agent-written text never goes in a notification. It would reach the
  lock screen, and a crafted title could impersonate the system.
- No Approve button in the notification: a decision needs the full subject (§5).
- The dock badge is the count of pending approvals.

Closing the window doesn't stop anything, since sessions belong to the daemon. The
first time, the app says so once. macOS keeps the app in the dock. On Linux, where
tray support varies, closing the window quits the app and the daemon carries on.

**Keeping the machine awake.** A laptop that idle-sleeps stops the agents on it. The
main process holds a power-save block while any session is `running`, and lets go
shortly after. It's on by default, with a separate setting for battery, and never
overrides a closed lid.

---

## 7. Data flow

```
daemon ─ Unix socket ─ Electron main ─ preload bridge ─ renderer
                       │                                │
                       one connection                   @ergonlabs/omni-client reducer
                       roster + notifications           per-session store → React
```

- **Main** holds the only connections, and passes the renderer's frames through the
  narrow preload bridge **[DECIDED]**. It keeps a second one of its own for the
  roster, because notifications have to work with the window closed. It generates a
  stable `client.id` per install, and says hello with it.
- **Renderer** uses the client's IPC transport. It has no Node, no socket, and no
  way to reach anything but the allowed methods.
- **Store per open session.** The reducer takes entries, keeps the latest for each
  `item.id` at the position it was first seen, and ignores any `seq` at or below the
  cursor. An update to an item that began before the window shows as "started
  earlier". Deltas are handled as in §4.5.
- **Subscribe** with `tree: true`, `deltas: true`, and one cursor per session.
  `from` is inclusive in the code, so the client resumes at `cursor + 1`, and passes
  child cursors in `cursors`.
- **Warm sessions.** Keep the last 5 native subscriptions open so switching back is
  instant; unsubscribe beyond that. A wrapped session can stay warm too: a
  subscription takes no lease, so it doesn't stop a terminal resuming it (G3, closed
  since). Followed from its files, it gets no deltas, and entries can arrive
  about 100ms late.
- **Windowed history.** Subscribe from `lastSeq − 500`, not `from: 0`, with a list
  virtualised for variable heights. Scrolling above that needs gap G2. The snapshot
  covers approvals, todo, tasks, taint and folders. Latest usage and last turn outcome
  come from the roster, so a window never has to contain them.
- **Replay pace.** A renderer stalled for 30s on a big replay gets disconnected and
  repeats the same replay (`writeTimeout`), so the open-session budget in §10 is a
  correctness limit as well as a speed one.
- **Commands** carry a `clientMsgId` created before the first attempt, and a retry
  reuses it.

No TanStack Query or Redux. There is one external store per session, read through
`useSyncExternalStore`, so a delta re-renders only its own row.

---

## 8. Visual language and stack

**Look.** A quiet charcoal, with colour spent only on state, set next to Claude Code's
desktop app and kept deliberately plain (§17). The tokens are in
[tokens.css](../src/renderer/src/tokens.css), and nothing in `styles.css` uses a raw
colour, size or shadow that belongs there.

| Token | Dark | Light | Use |
|---|---|---|---|
| `--sidebar`, `--inset` | `#121315`, `#111214` | `#f3f3f1` | Sidebar, code and commands |
| `--canvas` | `#17181a` | `#fbfbfa` | Window |
| `--surface`, `--overlay` | `#1e1f22`, `#232529` | `#fff` | Cards and composer, then menus and dialogs |
| `--text`, `--text-2`, `--text-3` | `#eeeeef`, `#bcbec2`, `#93969b` | `#1b1c1e`, `#484b50`, `#686b71` | Primary, secondary, labels. All AA |
| `--solid` | `#eceded` | `#232427` | The one loud neutral: Send and a primary button |
| `--green` | `#4ade80` | `#15803d` | Running, added lines, focus |
| `--amber` | `#f5b83d` | `#8a5606` | Needs you, taint |
| `--red` | `#f87171` | `#c92a2a` | Failed, not responding, removed lines |

- **Type.** Inter for everything a person reads as interface or prose. JetBrains Mono
  only for code, commands, paths and IDs. Six sizes: 11, 12, 13, 14 (reading, on 23px),
  15 and 20.
- **Space.** A 4px grid. The reading column is 720px, and the composer is 28px wider so
  its text lines up with the prose.
- **Shape and depth.** Radii 6, 8, 12 and 16. Hairlines do most of the work, and shadows
  are only for things that float: menus, dialogs and panes over the session.
- **Icons.** One set in `Icon.tsx`, on a 16px grid with a 1.4 stroke, plus drawn state
  marks. No icon font, and no text glyphs standing in for icons.
- **Motion.** 110 to 170ms, fades and small rises, nothing that moves content you're
  reading. `prefers-reduced-motion` turns all of it off, including spinners and the caret.
- **Theme.** Follows the OS until someone picks one, and the choice stays on this Mac.

**Stack [PROPOSED].** Electron **[DECIDED]**, React, TypeScript, Vite, and plain CSS
over the tokens. M0 didn't need Tailwind, so it's left out until something does.
Radix primitives come in for menus, dialogs and tooltips when M1 needs them. Fonts
are bundled, not fetched.

- **Transcript:** custom, not assistant-ui. Projecting items to
  Vercel `UIMessage` parts would reuse components, but nearly every row here is
  omni-specific (approvals, taint, trees, activity groups, stable in-place updates),
  and generic chat components don't virtualise this way. We'd take the one reusable
  piece, markdown rendering, directly. This drops `itemsToUIMessages` from the TS client.
- **Markdown:** a sanitising renderer with raw HTML off and an allow-list of
  elements (§9).
- **Highlighting:** Shiki in a worker, loaded on demand.

---

## 9. Agent text is untrusted

Models and tools write most of what's on screen, and a tainted session's text may
be written by an attacker. The renderer has a bridge to the approval API, so:

- **No raw HTML** in markdown, ever. No `dangerouslySetInnerHTML` outside the
  sanitiser.
- **No remote images.** `img-src` is limited to the app and `data:`. A markdown
  image is the classic way to exfiltrate data through a URL, so it renders as a
  link-styled placeholder.
- **Links** show where they go before they open: the host is drawn beside a link
  whose text doesn't already spell out its address (`your bank (other.example)`), in
  its punycode form. Only an `https` link opens, through main, which takes it only
  from the window's own page; anything else is drawn as plain text. Nothing asks
  again before a link opens, tainted session or not.
- **Strict CSP**: no remote scripts, `connect-src` closed. The renderer talks only
  through the bridge **[DECIDED]**. The built page is served from `app://omni/`, a
  scheme of the app's own that serves only the renderer's folder, and every answer on
  it carries the policy as a header. The built `index.html` carries it as a `<meta>`
  too. With no `file://` page, the `grantFileProtocolExtraPrivileges` fuse is off.
  `verify:install` checks the installed app refuses an inline script and reports it.
- **No permissions.** Every permission request and check is refused, and no device
  is offered. Copy writes the clipboard through main (`clipboard:write-text`,
  `clipboard:write-image`), as Electron files a page's clipboard write under
  `clipboard-read`. A packaged app ignores `ELECTRON_RENDERER_URL`.
- **Approvals mark what can't be seen.** The command, title, justification and
  grant, and a server question's text, fields and choices, show control, bidi,
  zero-width and other hidden characters as marks, so what you read is what runs.
  A line break in a title shows as a mark too. Tool output has ANSI stripped.
- **Macro-enabled Office files** (`.docm`, `.pptm`, `.xlsm`) open only after a
  question naming the file. A file an agent wrote has no download mark, so Office
  would open it without Protected View.
- **Approval chrome can't be spoofed.** Agent text renders in a visibly different
  container from app-authored text, and only the app draws buttons.
- **Peer `body`** is plain text, and never markdown. It goes through the same
  formatter as a command, so control and bidi characters show and a blank run can't
  hide what's below it. Past 24 lines it's cut, with a Show all.

---

## 10. Quality bar

**Accessibility.** Everything works by keyboard, with visible focus, and
`scripts/live-keys.mjs` checks that with real key events. The transcript is a labelled
log, with its own reading turned off, because a log would read out every streamed word.
A status line beside it announces what needs you. Reduced-motion is respected. Glyphs
carry text alternatives.

**Performance budgets (checked in CI where possible).**

| Measure | Target |
|---|---|
| Cold start to usable | Under 2s |
| Switch to a warm session | Under 100ms |
| Open a 10,000-entry session | Under 500ms to the tail |
| Scroll and streaming | 60fps, no input lag while streaming |
| Idle memory, 5 warm sessions | Budget set at M1 and tracked. `npm run measure` records it in `measurements.jsonl`, by hand for now |
| Installer size | The same. Budget not set yet |

`npm run measure:long` measures all but cold start on a real session in real Electron, and
adds a line to `measurements.jsonl`. §20 has the latest numbers.

**Testing.**

- A **state gallery** of every item kind, state and error, rendered from fixture
  logs, with visual snapshots. It's also how unknown kinds and open enums stay
  covered.
- Reducer tests live in the TS client, and include out-of-order trees, repeated
  entries and gaps.
- Contract tests run against a real daemon in CI **[DECIDED]**.
- A few end-to-end Electron tests: create, send, approve, reconnect.
- `scripts/live-history.mjs` walks a long session from its newest entry to its first by key,
  checks the row being read holds its place as older rows arrive, and restarts the daemon
  partway.
- `scripts/live-surfaces.mjs` reaches an MCP question, an MCP sign-in and a message
  between sessions on a real daemon. `scripts/live-keys.mjs` uses the keyboard.
- `npm run verify:install` runs the built dmg from install to a real turn, and through
  every state in the startup check.

---

## 11. Daemon gaps

**Status, 2026-10-31.** G5 (`model.list`) and G16 (`daemon.status`, `daemon.settings`) are closed in the daemon, and Settings and first run read them.

**Status, 2026-10-30.** Closed in the daemon: G0, G1, G3, G4, G10, G13, G17, G18 and G20, and G8 for titles only. The app reads these fields now. The rows below keep the original reasoning.

Things the UI needs that the daemon doesn't provide today. All belong in omni, and
none should be worked around in the client. Blocking means the MVP can't honestly
ship without it.

| # | Gap | Today | Needed | Blocks |
|---|---|---|---|---|
| G1 | **No global feed** | `session.subscribe` is per session. `session.list` and `approval.list` read every session's whole log unless it's already open, so polling them costs the sum of all logs | A roster subscription: session changes and pending approvals across the daemon, pushed. E.g. `daemon.watch` | **Blocking.** Sidebar, Needs you, badge, notifications |
| G2 | **No history paging** | Closed: `session.read { from, limit }`, entries only, read from the files. The view loads the last 2,000 entries and `follow().earlier()` reads the stretch before them as you near the top | | Was blocking for large sessions |
| G0 | **No approval producer** | `tools.Gate` has no implementation and the loop never sets `Env.Gate`, so every escalation fails and no native session reaches `requires_action` | Wire the gate | **Blocking** M2 verification. The UI can be built on fixtures |
| G3 | **Viewing locks the session** | `subscribe` takes a `Hold`, which keeps out every other holder. Harmless for native. An open view of an idle wrapped session stops the terminal resuming it. A wrapped session with a live holder and no socket returns `session_busy` | Read-only subscribe for sessions the daemon doesn't drive | **Blocking** for wrapped sessions. §7 limits the damage until then |
| G4 | **Session summary fields** | `Session` has `createdAtMs` only, and no totals. The loop writes `context.used` but never `size`, and nothing sets `cost`. Tasks have no label | `lastActivityAtMs`, cumulative `usage`, `context.size`, cost, a task title, and a `requestedAtMs` on `PendingApproval` | `lastActivityAtMs` is **blocking** for sort order. The rest show `—` until then |
| G5 | **Model list** | None, so model is free text | `model.list`, with defaults | Soft |
| G6 | **Attachments** | Text and code files work on native sessions, through `artifact.*`. Images and PDFs are refused, and wrapped sessions take none | Images and PDFs, wrapped sessions, and attaching from the new session dialog | Soft |
| G7 | **`workspace.read`** | Specified, not built | Full file by hash, for diff context | Soft |
| G8 | **Names, archive, delete** | `Name` is only what `session.create` was given, and `Address` is never assigned, so most rows have no label | A title in the roster, first-prompt excerpt at minimum. Then `session.update` (name, archived) and delete | Title is **blocking** M1. The rest soft, but the sidebar fills up fast |
| G9 | **Readable decider** | `ApprovalDecision.by` is `len:name:id` | A display name for the client or device. Until then the client rebuilds its own key to say "by you" | Soft |
| G10 | **Trusted reason** | `reason` is the model's text on escalation, but the protocol means it as a code | Separate daemon `reasonCode` from agent `justification` | Soft. §5 treats it as untrusted until then |
| G11 | **Task operations** | `task.cancel`, `write_stdin`, `read_output` all return `not_found` (no processes yet) | Comes with process support | Tasks tab is read-only |
| G12 | **Full-text search** | `session.search`, used by ⌘K | | Done |
| G13 | **Last turn outcome** | A failed turn folds to `idle`, the same as a finished one. There's no per-session status line | `lastTurn { outcome, atMs }` on `Session`, so Failed doesn't need a log scan | **Blocking.** Without it a failed background session looks fine |
| G14 | **Queued input** | `session.submit` writes straight to the log, so it can't be withdrawn. `urgent` is accepted and ignored by `sessionSubmit` | Decide the semantics: when input is consumed, a way to say so, and whether `urgent` means interject | Soft. Honest labels work until then |
| G15 | **Change settings mid-session** | No way to change a running session's model. The only route is `session.fork { model }` | `session.update { model }`, or accept fork as the answer | Soft |
| G16 (closed) | **Readiness** | Nothing says a provider is configured until a turn fails | `daemon.status` covering providers and sandbox | Soft for M1, needed for first run (W1) |
| G17 | **Pending approvals outlive their turn** | The fold clears `pending` only on a decision. An interrupt or failure writes none, so the session stays `requires_action`, and a decision is accepted for a command that never ran | On turn end, write an automatic decision, or drop the turn's requests in the fold | **Blocking** M2 |
| G18 | **Escalation scope** | `subject` has no scope. It's only in `title` | `subject.escalation`, stated by the daemon | **Blocking** M2. This is the line an approval most depends on |
| G19 | **Reasoning delta ID** | Reasoning deltas use the message's item ID, and the `reasoning` entry has its own | Use the reasoning item's ID | Soft, one line |
| G20 | **Wrapped `unknown`** | Means "not open here", so subscribing turns it to `idle` | Report whether a writer process exists | Soft |
| G21 | **Who sent a message** | `user_message` has `source: human` and no client | A `client` field | Soft. W12 needs it |
| G22 | **Retry** | No API. Resending is a new `user_message`, so the model sees it twice | Either accept that, or add `session.retry` | Soft |

---

## 12. Scope and milestones

**MVP:** local daemon, native and observed wrapped sessions, sidebar,
transcript, approvals, diffs, composer, notifications.

**Proposed change to the MVP:** its acceptance includes "a remote one via relay", but
the relay isn't built. Move remote to a follow-up, so the MVP can finish.

**Not in the MVP:** remote, sending to peers, ledger views, policy, channels, artifacts, split
view, checkpoints/revert.

**Built as fallback rows only, not as features:** nothing produces `todo`,
`child_session`, `result`, `compaction`, `ask` and `message` subjects,
`allow_always` or `expiresAtMs` today, and the native tools are read, edit, bash and
search. So the Plan tab, child cards and nesting (W9), `ask` cards and the countdown
stay out of M1–M3. Their rows stay in the gallery, so older apps cope when they
arrive. Tasks has a producer, through bash background processes, so it stays.

| Milestone | Delivers | Needs |
|---|---|---|
| **M0** | Shell, tokens, state gallery on fixture logs, including provisional rows, mid-turn windows and a ghost approval | Nothing; can start now with types generated locally |
| **M1** | Connect, sidebar, read-only transcript, connection states | The TS client, G1, G3, G13, G8's title, G4's `lastActivityAtMs` |
| **M2** | Composer, approvals, new session, resume, fork | G0, G17, G18 |
| **M3** | Changes tab, diff view, notifications | Changes: G2, or `from: 0` while it's small. Notifications: G1, G13 |
| **M4** | Accessibility pass, budgets, packaging | Certificate for signing, and a budget from `measurements.jsonl` |

M0 is worth doing first regardless: the gallery exercises every item from real
logs, and doing it before the TS client tests the schema and may change what the client
needs to expose.

---

## 13. Open questions

1. **Can the desktop start Claude Code or Codex?** Decided: native sessions only
   at launch. `session.create` only makes native sessions, and wrapped agents need
   a PTY somewhere. Wrapped sessions started elsewhere still show in the app, but
   it can't start one. The daemon launching wrapped agents headless, or the app
   opening a terminal running `omni claude`, can come later.
2. **Other systems.** The desktop app ships for macOS only. omni itself also runs
   on Linux.
3. **Light theme at launch?** Proposed yes, as it's cheap with tokens from day one.
4. **Brand name in the window?** "omni" alone, or "Ergon omni"? Proposed "omni".

---

## 14. Workflows

Each one is a test of the design: what you do, what you see, and what must not
happen.

**W1. First run.** Open the app, and it connects with no setup. If no provider is
configured, it says that before you type a prompt, not after a failed turn (G16).
Choose a folder, type a task, and you're in a session. One screen, no tour. Must not
ask for anything the daemon already knows.

**W2. Start a task and walk away.** ⌘N, choose a project, type, Enter. The dialog
closes straight away and the session opens, with the live strip running. You switch
to another app. When it finishes you get one notification, and the row shows Unread.
Must not make you wait in the dialog for `session.create`, or notify on every step.

**W3. Several at once.** Three sessions are running. One asks for approval, and it
moves to Needs you, with the dock badge at 1. ⌘1 opens it at the card. You answer,
and it leaves Needs you. ⌘[ takes you back to where you were, with scroll position,
draft and inspector tab as you left them. Must not reorder rows under your cursor:
a click aimed at one row can't land on another because a list moved. Rows re-sort
only when the pointer isn't over the sidebar.

**W4. Approval from a notification.** You're in your editor. A banner says
backend-orders needs approval. Click it, read the whole card, answer. Focus stays in
the app, and no other session opens. If another client answered first, the card says
who did. Must not show a stale card with live buttons.

**W5. Change course mid-turn.** You spot it going wrong. Either type a correction and
send (Queued, picked up at the next chance), or press Esc, "Stopping…", Up to recall
your message, edit, send. Must not lose text in either path.

**W6. Review the changes.** The turn ends with "3 files changed +141 −6". Click it,
and the diff opens with the file list beside it. `J`/`K` through files. Back to the
transcript at the same scroll position. Follow-up goes in the composer, which stays
visible. omni has no revert yet, so the app doesn't imply one.

**W7. Something failed.** A background session's turn fails. It gets a red dot and a
notification. Opening it shows the failure as a row with the daemon's text, and the
composer ready. "Try again" fills the composer with your last message to edit or send,
because a resend is a new message the model sees as well as the original (G22). `tool_outcome_unknown`
says the tool may have run, so you check before retrying. `model_retry` stays in the
live strip and doesn't alarm anyone.

**W8. Back the next morning.** Several sessions ended overnight. Sidebar shows which
are Failed, blocked or Unread. Each opens at "New since you left". Mark as done
clears the ones you don't need. Must not make you scroll a whole transcript to find
where you stopped reading.

**W9. An agent starts helpers (after the MVP).** `child_session` cards appear in place, with state.
The children nest in the sidebar. An approval in a child surfaces at the top of Needs
you, labelled `parent › child`. Click in, answer, and a breadcrumb takes you back.
Cancel on the parent says how many children end with it.

**W10. A session started in a terminal.** `omni claude` in iTerm shows up in the
sidebar with a `terminal` label, and nothing needs importing. Its transcript and
approvals work here, and a note says it's running in a terminal. If that terminal
closes, the row reads "Lost contact" and the transcript stays readable. Leaving the
view drops the subscription straight away, so the app never stops that terminal
resuming the session (G3).

**W11. Try another route.** Hover any turn and choose "Fork from here", which sends
`session.fork { fromSeq }`. The new session opens in the sidebar under the same
project, and a notice shows what it costs to rebuild the context, from `rebuild`. The
original is untouched.

**W12. Two clients on one session.** You're watching in the app, and typing in `omni
chat`. Your messages show here in order, labelled by client once the daemon says which
sent them (G21). Grants hide anything this client can't do. Approvals follow first-wins
(§5).

---

## 15. Small details

**Session switching**
- Each session keeps its own scroll position, draft, expanded rows and inspector tab
  for the life of the app.
- ⌘[ and ⌘] go back and forward through sessions you've viewed.
- `omni://session/<id>` opens a session, so notifications and links share one path.
- Switching never flashes: warm sessions render from memory, and cold ones show the
  header straight away, with rows filling in.

**Transcript**
- A path or `path:line` anywhere is a link that opens in your editor, through main,
  and only inside the session's folders after resolving symlinks, because the agent
  writes the text.
- Code blocks have Copy. Agent-written shell commands get Copy, not Run: a one-click
  Run is too much trust for text a tainted session might have written.
- Hover a message for its time, Copy as markdown, and Fork from here.
- Selecting text offers "Quote in reply", which fills the composer.
- A tool row shows elapsed time only after 3s, so quick calls don't flicker. Any
  failure expands by default.
- Rows never change height unless you asked, apart from streaming at the very end.

**Timing**
- Nothing flashes for under 300ms. Spinners wait, and "Sending…" only appears if the
  call is slow.
- Times are relative under a day ("9m"), absolute on hover.

**Text and input**
- Pasted text over 2,000 characters collapses to a chip you can expand.
- IME composition is respected: Enter during composition never sends.
- ⌘F searches the loaded transcript. It says so if older entries aren't loaded.
- ⌘+ and ⌘− scale the whole UI.

**Window**
- Window size, pane widths and last session restore at launch.
- Traffic-light spacing is respected on macOS, and the title bar is draggable.
- Offline or disconnected, everything already on screen stays selectable and copyable.

**Empty and quiet states**
- No Plan tab without a plan, no Tasks tab without tasks, no Needs you heading
  without anything needing you.
- Every empty state says what would fill it, once, in a sentence.

---

## 16. Claude desktop as a reference

Claude desktop's Code tab solves the same problem, so this doc borrows from it. This
comes from the app's own settings and session tools plus working inside it. Its
window can't be captured, so pixel-level details weren't checked.

| Borrowed | Here |
|---|---|
| Status dots for needs input, failed and unread, with Mark as completed | §4.1 attention |
| Pinned section, grouping, row menus | §4.1. Group-by and custom groups wait |
| Normal, thinking and verbose transcript views | §4.5 |
| Task list pinned near the latest message | §4.5 live strip, with tool titles until something produces todos |
| Separate notification kinds at banner, badge or off | §6 |
| Keep awake while working, with a battery setting | §6 |
| Side panes that never take focus from your work | §4.7: tabs show a count and don't open themselves |
| Option cards with free text for structured questions | §5 `ask`, once something emits them |
| Rejecting with a reason | §5 Reject and tell it why |

| Deliberately different | Why |
|---|---|
| No Run button on agent-written commands | Taint: omni assumes some text is hostile |
| No keyboard shortcut for approving | Hostile text plus a habit of pressing Enter is how the wrong thing gets approved |
| Queued messages can't be withdrawn | They're in the log already (G14), so the UI doesn't offer it |
| No end-of-turn recap written for the UI | The daemon doesn't produce one. Native sessions could later |
| No permission-mode switch | Policy belongs to the daemon, and there's no API for it |
| No archive yet | No API (G8). Ended sessions collapse instead |
| No terminal, file or PR panes | Outside the app's job (§1) |

---

## 17. Visual critique against Claude Code desktop, 2026-10-30

Taken from the running app: fixtures in Chrome, then built Electron on a scratch home
with a fake model. The reference is a screenshot of Claude Code's desktop app. Ranked by
how much each change improves what a person sees most. Before pictures are in
[screens/before](screens/before), and after pictures in [screens/after](screens/after).

| # | Screen | What's wrong next to the reference | Fix |
|---|---|---|---|
| 1 | Everything | Pure black, with eight kinds of bordered box. Mono is on labels, hints, headers and footers, so the page reads as a terminal dump. There's no hierarchy of type, only size and grey | Lift the canvas to a quiet charcoal. Sans for all UI, and mono only for code, commands and paths. A real token set |
| 2 | Transcript | Tool rows are full-width buttons with a right-hand ✓ and hard-to-read icons. Text sits at the left of a wide column. "You" is a mono label, so turns don't separate. Every gap is 10px, so nothing groups | Tool activity as one grey line with its caret beside the words. A soft bubble for you. Tight gaps inside a run of tools, generous gaps between prose |
| 3 | Tool output | A failed tool opens to raw JSON of its input and output, and pushes the turn off screen. `exitCode`, `wallMs` and the sandbox's note are all noise until you want them | Show the command, then the output as text, then the exit code and note. Failures open to a short block, not a page |
| 4 | Composer | A flat outlined box under a full-width rule, with a word "Send". The session's model and context are in the header, far from where you act. Stop is in the header | A rounded, raised composer that sits on the transcript. Icon Send, Stop beside it, and model and context quietly underneath |
| 5 | Live state | "Working" and a static glyph. Elapsed time, §4.5's only ticking number, was never built | One status line with a spinner, the current step and elapsed time. A task list above it when a plan exists |
| 6 | Sidebar | Mono caps headers, 46px of empty title bar, Search as an outlined input, Gallery and theme buttons in the footer, a hostname that wraps in two lines. Text glyphs (◐ ○) don't line up | Quiet action rows, collapsible projects in sentence case, drawn state marks, nesting from `Session.parent`, one line of footer |
| 7 | Right rail | Tabs hide everything but one list. Half the rail is empty. Session facts are a third click away | Compact cards: Environment, Context, Changes, Plan, Tasks, always visible |
| 8 | Header | Two lines, a native `<select>`, a metadata line in mono. "10 context" reads as nonsense | One line: state mark, title, a menu for the transcript view, pane toggles at the right |
| 9 | Approval card | Right rules, wrong voice: amber band, "Grants" and title almost repeat, three identical-weight buttons, a mono tag | Keep the order and the equal weight. Drop the band, make Grants the headline, mark the agent's words as a quotation, and step Reject and tell it why down |
| 10 | Empty and first run | "Pick a session." at 60% opacity. No home. A first turn fails with an error about omni.conf | A real Home from §4.2. Set up guidance before the failure, from `session.model` being empty |
| 11 | Diff | Dark green and red on black, hunk rows the same as gutters, a button that says "Esc". The fixture preview didn't even open it | Softer tints, a real toolbar, previous and next, a segmented Split and Unified |
| 12 | Dialogs | Native select, form-first layout, no elevation, no motion. Palette is one list with no groups | Prompt first, soft shadow and a short fade, groups and key hints |
| 13 | Narrow windows | The rail disappears with no way to reach it. Below 760px the sidebar is unreachable | Rail and sidebar become overlays you can toggle |
| 14 | Connection | Plain text in a black window, and "Connecting" flashes on every start | An icon, the same voice as Home, and a delay before anything shows |

Bugs found on the way:

- **The built app breaks its own CSP.** Vite inlines the smallest font subsets as `data:`
  URLs, which `font-src 'self'` blocks, so every launch logs six errors and those
  characters fall back. Fix: inline no assets, and leave the CSP alone.
- **The window starts `#050505`,** which won't match a lifted canvas or a light theme.
- **Diff and offline fixtures** only worked inside the Gallery, because the fixture app
  dropped `openFile` and `offline`.
- **Style drift.** `.main.empty`, `.frame` and others were appended over time, and `.tab`,
  `.step` and friends go with the rail.

Not changing, because they're right already: the order of the approval card, the follow
and pause rules, Continue, the live window of warm sessions, and the amber and red
"only loud colours" rule.

## 18. First run

The app asks `daemon.status` as soon as it connects, every 2 seconds while something is
missing and every 30 once it's ready. A hidden window doesn't ask. So what's wrong shows
before anyone types, and the screen moves on by itself when it's fixed. Nothing here
judges for itself: it shows the daemon's own words.

| `daemon.status` says | Home, with no sessions | A session |
|---|---|---|
| Ready | The usual start, naming the model new sessions use | Nothing |
| `no_model` | A checklist, with the setting to copy | A note above the composer, with the same setting |
| Any other reason (`credentials_held`, `no_credential` and so on, known or not) | The checklist, with the daemon's text | The same, unless the session names a model of its own |
| Sandbox unavailable | A step of its own, with the daemon's text | A note, because no session here can run |
| No such call, on an older daemon | The usual start | The note for a blank `session.model`, as before |

With sessions already there, Home shows the same note above the lists, so a setting that
breaks later doesn't stay hidden.

While a model is missing, the checklist's model step also has the agent cards (§4.11) and
a way into Models & accounts. A linked agent doesn't clear the step, because the app can't
start one yet.

**New session stays on,** because a model named in the dialog can work when no default
exists, and the daemon's own message says so. The dialog shows the default as its
placeholder, and says when there isn't one. A prompt sent with no model can still fail
once.

**Still needed for a first run with no file editing:**

| Need | Why | Gap |
|---|---|---|
| `model.list` | A picker instead of free text in the new-session dialog | G5 |
| A way to write `native.model` and pick a backend | Otherwise a semi-technical user still has to edit `omni.conf`. This is what decides whether "installs one thing" is true | New |
| A decision on credentials | While real keys are held back, a packaged app can only reach a loopback backend, so a picker would have nothing real to offer | Credentials |

---

## 19. Independent review, 2026-10-30

A reviewer with no context, given only screenshots and the reference, ranked ten
problems and four bugs. Acted on: clipped diff lines (they scroll sideways now), the pill
over a visible card, three ways of saying "needs approval", empty rail cards, phantom
gaps in sidebar rows, amber and red sharing a glyph, a disabled button that read as
enabled, a placeholder that wrapped, palette and tool-output edges, and one anatomy for a
tool row.

Declined, with reasons:

- **Drop the taint banner.** §4.4 says it stays for the life of the session, and taint is
  always visible by rule (§1).
- **Grants and the title repeating each other.** §5 shows the daemon's scope and its own
  title separately, and they only repeat when the daemon's words do.
- **Hide the trailing marks in sidebar rows behind one slot.** They mean different
  things, and a tainted row must say so without a hover.
- **Make Try again the primary action.** A resend is a new message the model sees (G22),
  so it fills the composer instead of acting, and it doesn't earn that weight.

## 20. Screen-by-screen review, 2026-11-01

All 79 Gallery screens in dark and light, then the built app on a real daemon.
Contact sheets are in [screens/review](screens/review): `dark-*` and `light-*` are the
Gallery after the fixes, and `live-*` are from the runs below.

**Fixed.**

| Screen | What was wrong | Now |
|---|---|---|
| Stuck session | Force stop had no handler, so the one button there did nothing. The line above it said Working beside Not responding | It asks, names the process, then calls `session.killWriter`. The status line steps aside |
| Dialogs | Tab left every dialog for the session behind the scrim. The shortcuts took no focus. Closing one dropped focus on the page | `useDialog` |
| Session | Opening one, closing the diff and answering a card all left focus on nothing, so typing went nowhere | Focus lands in the message box (§4.10) |
| Transcript | Not a log, and §10's announcement didn't exist. Keys couldn't scroll it from the box | A real log, a status line, and Page Up and Down |
| Transcript | A shrinking view stopped following, so a smaller window lost the end | It stays at the end |
| Settings | Selects and the MCP field had no focus mark at all | The same green as everything else |
| Pill | Said "Needs your approval" over a question, and sat over one you could already read. Fixtures hid this | It uses the card's own word, and knows both kinds of card |
| Banner | A daemon refusal stayed after the turn it was about had ended | It goes when the session moves on |
| First run | New session was below the fold behind the checklist | At the top, as on Home |
| First run | Said to edit `omni.conf`, though Settings can set a model | Settings first, and the file as the other way |
| Tool rows | A tool with no icon showed a plus, which reads as add | A wrench, and a message shows a message |
| Streaming | Every streamed piece redrew every row, which cost half the frame rate on a long session | Only the streaming line draws (`useSettled`) |
| Streaming | A reply showed raw markdown, then jumped to the formatted text when it finished | Parsed every 150ms, as §4.5 always allowed |
| Cards | An MCP request was called an exact command. The ask form's checkbox was browser blue | "Exact request", and the neutral `--solid` |
| Words | Daemon messages started in lower case where they stood alone | `sentence()`, which leaves omni's name alone |
| Fixtures | A reason code was drawn as what the agent said | A real reason code and a real sentence |

**Checked and left alone.** Light and dark both hold up, so no token changed. Opening and
scrolling a long session were inside budget already, so there's still no virtualisation.
§17 and §19 still stand.

**Live.** `live-shots` reaches attachments and the refused composer on a terminal session.
`live-surfaces` reaches the MCP question, the MCP sign-in as far as the question before a
browser opens, and a message between sessions in both directions. Each was only ever seen
on fixtures before. Not reached live: `stuckWriter`, which needs a writer that has really
hung, so Force stop has been seen in the Gallery and has never killed a real process
through the app.

**Long session,** 10,000 real entries, 2,000 of them loaded, on an arm64 Mac with 16GB.
Full lines are in [measurements.jsonl](measurements.jsonl). The window ran at 120Hz, so
8.3ms is a frame kept.

| Measure | Budget | Before `b52c618` | After `f39f0a4` |
|---|---|---|---|
| Open, click to the tail on screen | Under 500ms | 167ms | 170ms |
| Warm switch, median | Under 100ms | 44ms | 57ms |
| Scroll, fps and worst frame | 60fps | 120, 32ms | 120, 25ms |
| Streaming, fps | 60fps | 60 | 120 |
| Streaming, frame p95 | | 25.3ms | 10ms |
| Streaming, key to paint, median and p95 | No lag | 27ms, 37ms | 10ms, 15ms |
| Long tasks in all of the above | | 0 | 0 |

Open and warm switch move by tens of milliseconds between runs of the same code (62 to
211ms and 31 to 64ms), so those two rows show no change either way. The daemon took about
a second from the message to the first model request. Streaming covers the first 8 seconds of
a reply, about a third of the 18KB it sends, so parsing near the end of a very long reply
wasn't measured.

**Filed.** On a tainted session, the daemon refuses Allow and Reject from
the app, and nothing tells the card so beforehand. Who may answer is the daemon's rule, so
the renderer doesn't guess, and the card needs the daemon to say. And nothing in the app
reaches entries before the loaded 2,000. Done, below.

### Reading all of a long session

`session.read` and `follow().earlier()` load history in front of the 2,000-entry window as you
near the top of the transcript, holding the row you're reading. 10,000 real entries, same Mac.
Lines are in [measurements.jsonl](measurements.jsonl): `82d2d00` is before, the next is after.

| Measure | Budget | Before | After, window only | After, all 10,000 loaded |
|---|---|---|---|---|
| Open, click to the tail | Under 500ms | 71ms | 98 to 209ms | 203ms (the window; the same open) |
| Warm switch, median | Under 100ms | 33ms | 34 to 36ms | 57ms |
| Scroll | 60fps | 120 | 120 | 114 (was 44 to 47 in four runs) |
| Streaming | 60fps | 120 | 120 | 115 (was 49 to 51) |

Keyed Home presses reached entry 1 in 24 to 33 presses and 6 to 9 seconds
(`scripts/live-history.mjs` also holds the place check and a daemon restart.)

**The fully loaded run.** The drop wasn't the 6,000 rows. The full `measure:long` run
started its windowed streaming phase and didn't wait for the reply to end, so the reply was
still streaming while the run read back to entry 1 and scrolled. Every streamed piece
re-parsed the whole preview, which had grown to about 16,000 characters, and made a layout
that had to reach every row; with 6,000 rows that is more than a frame. A cut-down script
that waited held 119fps. Three changes, none of them virtualisation, so selecting across the
whole transcript and the keyboard keep working with no row missing from the page:

- A streaming reply is parsed in paragraphs, and only the last one is parsed again.
- `Markdown` is memoised, so a re-render with the same text costs nothing.
- Each row has `contain: layout style`, so a changed row lays out alone, and the scroll
  handler reading `scrollHeight` doesn't lay out the page.

`measure:long --only=loaded` runs just the fully loaded phase, and the full run now waits for
the earlier reply to end before it reads back. Loaded: 114fps scroll, 115fps streaming, 24ms
p95 from key to paint, on 6,600 rows and 24,800 nodes.

## 21. Browser pane

The session's browser shows in a pane beside the chat, like Claude Code's and Codex's.
The daemon's Chrome is the browser, its project's. The pane draws the frames the
daemon streams and sends input only while the person has taken over. It holds no browser
logic, so the CLI keeps the same browser with no pane. Protocol: `browser.*`,
under `browser.view`, which a phone doesn't hold.
Screens: [screens/browser-pane](screens/browser-pane), `dark-*` and `light-*` from fixtures
and `live-*` from the built app on a real daemon.

**Where it lives.** In the rail's place, so opening it moves nothing in the session: the
header stays across the centre, and the transcript keeps its column. The globe in the
header and ⌘⇧B open and close it. Asking for the details closes it and brings the rail
back. Its width is local view state (600 to start), dragged at its left edge or moved with
the arrow keys there. Below 1040px it floats over the session, as the rail does.

**The page fills the pane.** While a pane watches, every page takes the pane's size
(`browser.resize`), as a browser window's would, so a dev server shows its own layout for
that width. With no pane it goes back to 1280x800, which is the agent's. Frames are drawn at
the top and scaled to fit only while a resize settles. Steps and banners float over the
page's foot, never above it, so a step coming and going never resizes the page.

**Header.** Tabs, with the agent's marked by a spark and said so to a screen reader,
close on hover, and +. Then back, forward, reload, the address and Take over. The address
shows the real origin in full text colour and the path quieter, and becomes the whole URL to
edit on focus. A bare `localhost:3000` reads as http; the daemon judges the rest.

**States.** Every one is drawn, none is a toast:

| State | What shows |
|---|---|
| Empty | What the browser is for, the address, and "Preview your app" for each loopback server the daemon found working in the project's folders |
| Starting | The same place, with a spinner |
| Browsing | Tabs and the page |
| Agent step | A floating line with the step in the daemon's words, from the action the policy judged, and Stop, which is `session.interrupt`. A ring shows where it clicked. A finished step stays four seconds |
| Waiting for approval | The same line in amber, worded as the approval card, and "Answer in chat", which scrolls to the card. The pane never answers |
| Taken over | Take over turns into Done. A green line says you have control and the agent sees nothing, and the page gets a green edge. Back, forward, reload and the address wait until you hand it back |
| Taken over elsewhere | Another of your windows, or `omni browser signin` in a terminal, has control. A line says so, with Hand back: any of your windows can hand it back, and only the one that took it can type |
| Takeover left | The window that took control closed. Closing never hands back: the line says the agent waits, with Hand back, and Take over picks it up here |
| Sign-ins | The shield in the header lists the sites the project's browser keeps cookies for, by site and never by cookie, each with Sign out, and the daemon's sentence on how they're kept on disk |
| Another session's turn | The page, and a line naming the session that's using the project's browser |
| Refused by the daemon's rule | The daemon's sentence in full, with no address field |
| Address refused | The daemon's sentence over the page, until dismissed or the next step |
| Stopped | The daemon's sentence, and Start it again |
| Disconnected | The session's own Reconnecting banner, and the pane says the browser keeps running in omni |

**Sign-in.** Handing back is always said: Done here, Hand back on a takeover held
elsewhere or left, or `omni browser done`. What you typed while you had control stays
hidden from the agent afterwards, in fields, page text, its pictures and addresses: the
daemon does that, not the pane. Screenshots: `{dark,light}-held-elsewhere`,
`{dark,light}-held-left`, `{dark,light}-sign-ins`.

**Input.** Only while you have control, from this window. Clicks, wheel and keys go to
Chrome by name, moves are coalesced at about 30 a second, and IME text goes as text. The
page takes focus on a click. F6 goes back to the address, as in a browser. Without control
nothing is sent at all.

**Frames** are decoded off the main thread one at a time, always the newest, so a slow
moment skips ahead instead of falling behind. Nothing is kept but the bitmap on screen.

**Measured** with `scripts/live-browser.mjs`: built Electron, a daemon on a scratch home,
headless system Chrome, the mock app in `scripts/mock-app`, arm64 Mac with 16GB. The line is
in [measurements.jsonl](measurements.jsonl).

| Measure | Result |
|---|---|
| Frame rate, on a page animating every frame | 60fps |
| Click to the frame that shows it, while taken over, 20 clicks | 54ms median, 114ms p95 |
| Preview to first frame, cold | 11.5s: staging the pinned bundle and starting Chrome. Starting covers it |
| A password typed through the pane | In no file in the omni home, its log included |

**The agent driving it**, with `scripts/live-browser-agent.mjs`: the built app, a real daemon,
headless Chrome, the mock app, and a scripted model on loopback that navigates, reads,
clicks a link, fills in a form, submits it and starts one more step. Each yes is given with
`omni approve` under script(1), since a tainted session takes one only from a terminal.
It checks, from the pane's DOM, with a screenshot each (`live-agent-*`):

| Check | |
|---|---|
| The pane follows the agent's navigation: one tab, marked as the agent's, origin in the address, the page drawn | Pass |
| A read and a click each wait with the approval's words, and the click's step reads "Going to …" with the ring on the link | Pass |
| A submit waits in amber with the card in the chat; once approved, the form reaches the mock app | Pass |
| Stop in the pane ends the run with no model call, and the step goes | Pass |
| A second session in the project is told the browser is busy, and its pane names the session using it | Pass |
| The model's own words never appear in the pane, and no image is in any session's files | Pass |

16 checks, six runs out of six, three of them with omni's test suites running beside it (load
average 8 to 12). About 15 seconds a run. The agent's own request to take over isn't run: it
needs a headed browser, which puts a Chrome window on the screen.

**Left.** Signing in through the pane is possible for a loopback mock site, but the
decision about real sign-in is still open. The agent's own request
to take over is still an approval in the chat. The first frame's 11.5s is mostly staging,
which was measured earlier and which a later launch avoids only while the browser stays up.

## 22. Document pane

The daemon checks every Office file a turn changes, and this pane is how a person sees
what the agent did to their document. It follows the browser pane (§21): the daemon does the
work, and the app shows it. Pages are drawn by the sandboxed document worker from the turn's
checkpoints, never by the app or the daemon, and come back in the reply to
`document.pages`, under `document.view`, which a phone doesn't hold. They are captures: the
main process passes them to the renderer as data (`data:` images, which the CSP already
allows), and nothing keeps them. Screens: [screens/document-pane](screens/document-pane),
`dark-*` and `light-*` from fixtures. Every document in them is synthetic, and the pages,
patches and findings are the worker's own output for those documents.

**Where it lives.** The rail's place, like the browser pane, and one of the two at a time:
opening one closes the other, and asking for the details closes both. The file icon in the
header (shown once a turn has changed an Office file) and ⌘⇧E open and close it. Each
"Checked plan.docx" line in the transcript opens it on that turn and file. Width is local
view state, dragged at its left edge. Below 1040px it floats over the session.

**What it shows**, top to bottom, for one file of one turn (the menu in the head picks
another):

| Part | What shows |
|---|---|
| Head | The file's name, Open in Word (or PowerPoint, Excel), and close |
| omni's check | A verdict (`2 problems`, `Opens, nothing lost`, `Not checked yet`), then each finding with its kind and omni's own sentence. A check that couldn't run says so quietly |
| Pages it changed | The daemon's sentence on accuracy, always shown: approximate, 0.82 against Word and 0.91 against PowerPoint as measured, watermarks left out. Then each page or slide the diff names, before and after side by side. A click enlarges one, and Before / After (or ← →) flips it in place |
| What changed | The turn's Office diff, change by change, with where each is on each side |

**Which pages.** The pages the turn's diff names (`page 2 (preview)`, `slide 3`), joined
by number, up to eight. With none named, as for a file the turn made, the first page. A side
the file wasn't on says so ("Not there before this turn"). A workbook has no pages: the
section goes, and the diff says why.

**States**, each drawn: changed with findings, a clean deck, a new file, a workbook, still
checking with pages coming, the worker refusing (its sentence once, in place of the pages),
disconnected (nothing drawn, what the log says still shows), and no documents yet.

**Open in Word** is one click. The renderer names the session and the path, never a file:
the main process asks the daemon on its own connection where the session works, resolves
the path there, follows links, and opens only an Office file inside that folder, with the
system's opener (`shell.openPath`). So it opens in whatever opens `.docx` from Finder. It
opens the file as it is now, not as the turn left it.

**Left.** No live run of the built app against a daemon with a model turn yet: the pane is
checked with fixtures, the daemon side with its own tests, and the worker's drawing with the
pinned engine. Changes aren't marked on the page itself: the diff names the page, not the
place on it.

**A PDF's password.** A `document_password` notice shows a form above the composer, naming the file, with a masked field that opts out of autofill and password managers. What waits comes from `document.passwordAsks`, asked again on each such notice and on reconnect; the notice is only the cue. The password is read once from an uncontrolled field, which is emptied then, and goes through the main process's own `documents:unlock` call to `document.password`, as a provider key goes through `keys:add`. The password is never in the renderer's state, logs, prefs or anything the app forwards. The shared connection drops a frame that reads as a `document.password`, as it does a `key.add`: a guard against the app's own mistakes, not a boundary (§9). `wrong_password` shows the daemon's sentence and leaves the field for another try; once the file opens the app says to ask the agent to read it again. The gallery's *A PDF that needs a password* uses a fixture password.
