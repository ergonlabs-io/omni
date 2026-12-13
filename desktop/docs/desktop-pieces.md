# What a person sees: force stop, wrap, colour, closing, the disk image

Five small things that finish the desktop MVP. Each is checked in the built app by
`node scripts/check-pieces.mjs <omni-binary> <out-dir>` (real Electron, a real daemon on a
scratch home, a fake model on loopback), and by unit tests beside the code.

## Force stop

Stop (⌘.) asks the model's turn to end, and the turn ends when the daemon says it has. A turn
that doesn't end can be ended without asking it:

- **From the session menu**: the title in the session bar, then **Force stop…**. It's there
  while a turn is open and the connection is up.
- **From a stuck turn**: once Stop has been pending for 8 seconds, a line above the message
  box says "This turn hasn't stopped" and offers **Force stop…**.

Both ask first, in words: it ends the turn now, a step in the middle of running is cut off, a
question waiting for an answer is answered no, the turns of sessions it started stop too, the
browser stops loading, and the session stays and can be talked to again. **Cancel** leaves
everything as it was. Afterwards the same place says what happened, from what the daemon
answered: the turn was cut off (and how many sessions it started were too), the browser
stopped or wasn't running, or the turn had already ended. A failure says so and offers Try
again.

This is the daemon's `session.stop`, what `omni stop <session>` calls. It is not the older
**Force stop** for a session held by a process that stopped answering (a pid in someone's
terminal), which stays as it was and kills that process.

## Wrapping long lines in a diff

**Wrap** (or `W`) in the diff header. Off by default, and remembered on this Mac like the other
things you arrange. Wrapped, a long line continues on the next row, the line numbers stay beside
its first line, both sides of a side-by-side row stay level, and nothing scrolls sideways.
Unwrapped, long lines scroll sideways as before.

## Colour in diffs and code blocks

Keywords, strings, numbers and comments are told apart by weight and tone, never by hue,
because colour in omni means state. It's worked out in a worker, so a large file can't hold
up typing or scrolling: the text is drawn plain at once, and the colour arrives when it's
ready. If it takes longer than 3 seconds, fails, or the file is over 60,000 lines, it stays
plain. A line over 2,000 characters is left plain too. Languages: JavaScript and TypeScript,
JSON, Python, Go, Rust, C and its relatives, shell, Ruby, CSS, YAML/TOML and SQL.
Anything else is plain.

The worker returns positions, never markup, and the page draws the pieces as text, so nothing
in agent-written code is read as HTML.

Measured in the built app (`docs/measurements.jsonl`, kind `diff-highlight`): a 59,000-line
file sent to the worker takes the worker real time and the page has no long task and no slow
frame meanwhile; opening a 9,600-line diff while typing gives frames under 17 ms and key to
paint under 20 ms.

## The first time you close the window

If the window is closed while a session has a turn running, omni says once, in a sheet, that
closing the window doesn't stop anything: the daemon keeps your sessions going and omni still
tells you when one needs you. It says how to quit (omni ▸ Quit omni, ⌘Q), that this ends the
notifications but not the daemon or your sessions, and that Stop ends a turn. **Got it** closes
the window. It is never shown again: it's written down (`first-close.json` in the app's data
folder) before it's shown. Quitting with ⌘Q, or closing with nothing running, shows nothing and
uses nothing up.

There is no way to stop the daemon itself from the app. The note says only what's true.

## Running from the disk image

An omni opened from the mounted disk image (or from any other volume under `/Volumes`, which
ejects the same way) says so in a card at the bottom right, and:

- offers **Move to Applications**, which copies omni there, opens that copy and ejects the
  image. It never replaces an omni that's already in Applications; it says so instead.
- says how to do it by hand: drag omni into Applications in the Finder window, eject the
  image, and open omni from Applications.
- **starts no daemon**. A daemon started from the image would stop when it was ejected, and
  take your sessions with it. If a daemon is already answering (one started earlier, or
  yours), omni connects to it as usual, because that isn't ours to start. If none is, the
  window says "omni is running from the disk image" instead of "can't reach the daemon".

From Applications, or anywhere else that isn't a mounted volume, nothing changes.
