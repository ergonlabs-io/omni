---
title: The browser
summary: Set up omni's browser, what an agent may do with it, its levels, and
  signing in to sites.
last_updated: 2026-12-17
related:
  - ../../configuration/permissions/
  - ../mcp-servers/
  - ../../agents/wrapped-protection/
---

# The browser

omni has a browser of its own for agents. It drives the Chrome or Edge you have
installed (on macOS, real sites use omni's own Chrome for Testing), in a profile of
omni's under `~/.omni/browser`, so it has none of your own browser's sign-ins. It is on
for native sessions unless you turn it off. It reaches public websites on ports 80 and 443. It never reaches your
own computer, a private network or a cloud's metadata address. Steps that matter, such as
signing in, deleting and paying, wait for you.

## Set it up

You need Chrome or Edge. In the desktop app there is almost nothing to set up: it
installs the browser driver itself, and on a Mac it offers Chrome for Testing.

1. Install the browser driver. omni says what it will download and asks first.

   ```sh
   omni setup browser
   ```

   On macOS, real sites run only in omni's own Chrome for Testing: about 200 MB
   from Google's storage, checked against a pinned hash. The desktop app offers it
   and downloads it only when you press Download; at a terminal it asks first:

   ```sh
   omni setup chrome
   ```

2. See whether the browser is on and ready, and which levels your version allows:

   ```sh
   omni status
   ```

   The browser is on by default. To turn it off, or to show it in a window, set this in `~/.omni/omni.conf`, and
   restart the daemon (`omni daemon restart`). Only that file can: a repository, an
   environment variable and a client can't.

   ```toml
   [native]
   first_party_servers = []   # turns the browser off
   browser_headed = true      # or: show it in a window; off by default, and only with signed_in
   ```

3. Use it. With Claude Code or Codex, add `--browser` to one launch:

   ```sh
   omni --browser claude
   ```

   A [native session](../native-sessions/) gets it without a flag, where its model is
   allowed to (see [Levels](#levels)).

When a step needs you, answer in the omni app, or from a terminal of your own. In the
signed omni app one press on Allow is the yes; anywhere omni can't confirm it's the
signed app, it confirms the step with you in a system dialog as well (see
[the desktop app](../desktop-app/#saying-yes-after-a-session-read-something-from-outside)):

```sh
omni approve
```

`omni activity <session>` lists what the browser did, and `omni stop <session>` stops it.

## Levels

What the browser may be used for comes in levels. A level is refused until omni has every
safeguard it needs, and no setting changes that: the safeguards come with updates.
`omni status` lists each level, and what a refused one is waiting for.

| Level | What it is | What it needs |
|---|---|---|
| `mock` | Practice sites on this computer | Nothing |
| `public_sites` | Real websites | Your rules, taint tracking and its gate, rules for each browser step, limits on addresses, and captures and old sessions removed on time. All in place |
| `signed_in` | Websites you've signed in to | A way to take the browser over, sign-ins kept under a key your computer holds (measured by a person), approvals only you can give, and a security review of the browser by someone other than its authors (done 2026-12-17, below). Waiting for the sign-ins to be measured |
| `real_model` | A hosted model driving the browser in a native session | A review of the sandbox by someone other than its author (done 2026-11-02: tested live on macOS, and on Linux with bubblewrap, without independent probing of system calls), and a review of the browser by someone other than its authors (done 2026-12-17: tested live on macOS against practice sites, without Linux or signed-in profiles). All in place |
| `real_chrome`, `computer_use` | Your own Chrome, and your other apps | Not offered |

Claude Code and Codex with `--browser` don't need `real_model`: they use the browser on
your own plan. A native session drives the browser with a hosted model as well as one on
your computer, signed out while `signed_in` waits. A provider's API on a key you added with
`omni key add` is a hosted model, as is any gateway, and a backend that sets headers.
omni takes any other backend on your computer that needs no key for a local model, but
can't tell where it sends what it gets: a local proxy may pass it on to a hosted model.

## Signing in to a site

This needs the `signed_in` level. A version that doesn't allow it yet refuses to hand you
the browser, and empties its profile each time it starts, so nothing a site set lasts.
It also never shows the browser in a window: the pane's pop-out is refused, and the
browser runs without one whatever `browser_headed` says, as you could sign in there.

With `signed_in`, a sign-in is yours to do, in the browser's own window, and belongs to
the project: every session in it shares one browser.

```sh
omni browser signin https://example.com
```

Sign in, then press Enter in that terminal, or run `omni browser done`. While you have the
browser the agent waits and sees nothing of the page, and omni keeps nothing you type in
a log, a recording or the session.

```sh
omni browser signins              # sites it holds cookies or storage for
omni browser signout example.com  # remove one site's, and every name under it
```

Cookies are encrypted with a key your computer holds. Other site storage, where many
sites keep their sign-in, isn't. `omni browser --help` has the rest.

## What it may do

It has eight tools: open a page, read it, find something on it, click, type, switch
to a tab a page opened, take a screenshot, and ask you to take over. Nothing else of
the browser can be reached.
Which steps ask you, and the rules you can write about them, are in
[Browser steps](../../configuration/permissions/#browser-steps).

- **Each step is judged on what it would do.** Before a click or anything else, omni
  works out the site it acts on and what it brings about, such as going to a page,
  typing, submitting a form or signing in, and your rules and omni's floor decide on
  that. Signing in, deleting and paying need you, from your own terminal. A step that
  omni can't classify is refused.
- **A step runs only on the page it was approved for.** If the page or the button
  changed while you were deciding, or where a link or form sends changed, it doesn't
  happen. For typing that ends with Enter, where the form sends is looked at again
  after the typing, just before Enter. What omni can't see is a page's own script
  that changes where it sends at the moment of the click or the submit itself, nor a
  link or button inside a closed shadow root, which a page keeps from every script
  but its own. omni reads the page as its scripts can, so a page can mislead it.
- **A tab a page opens stays apart.** The agent is told it opened, by its number, and
  goes on acting on its own tab. It moves to the new one only with a step of its own,
  judged like going to that tab's site.
- **You're shown the address a step goes to.** Going to a page, or clicking a link or
  a form's button, shows you the site and the address. The query, where data can
  travel, is kept for you apart from the session's log: `omni approve` shows it whole.
  A link's or form's address is the one the page gave, and a form that sends with GET
  replaces that address's query with what its fields hold. An address omni can't
  read, one that isn't a web page's, or one with a user name in it, isn't followed.
- **Some things it won't do.** It doesn't type into password, card or code fields, or
  click something you can't see: it asks you to take over instead. Takeover needs
  `browser_headed` and the signed-in level, and while you have the browser, the
  session sees nothing of it. Handing it back is yours to say, from your own terminal;
  the desktop app can only say you won't. The agent's reason is shown on one line,
  cut short, with any web address shortened.
- **The browser pane is yours.** Taking the browser over, typing into it, steering it
  and reading what it showed are refused to a command a session runs, and to anything
  on a session's terminal.
- **What it reads is trimmed.** Password and card values, and text you couldn't see on
  the page, are left out before the model gets it, and a long page is cut short. Treat
  what's left as untrusted all the same: a page can still try to talk the model into
  something.
- **Every connection goes through omni.** The browser reaches the network only
  through a proxy the daemon runs for it, which answers that browser alone. The proxy
  decides each connection on its own: a redirect, a page's own requests and a service
  worker's are checked the same as the page you opened. It looks names up itself and
  connects to the address it checked, so a name can't switch to another address in
  between. Anything it can't place is refused, and a refused request gets no answer.
  It refuses your own computer (`localhost`, `127.0.0.1` and names such as
  `.local` or `.internal`), private networks, cloud metadata addresses, a name that
  resolves to any of those even once, and any port but 80 and 443.
- **Its cookies don't last, and never touch your Keychain.** Until the signed-in
  level, the browser keeps no sign-ins: its profile is emptied every time it starts,
  it never shows a window, and its cookies go the next time the browser or omni
  starts. On macOS real sites run in omni's own Chrome for Testing, never in your own
  Chrome: macOS hands a link you click elsewhere to whichever copy of Chrome is
  running, so it could open in the agent's browser. Signed out, it uses Chromium's
  fixed key (a mock keychain), so it never reads or makes a login Keychain item, and
  a Chromium-based app that keeps "Chromium Safe Storage" is no reason for it not to
  start. Until its profile is emptied, anything that can read `~/.omni` can read
  those cookies. A browser that keeps sign-ins does so under Chrome for Testing's own
  Keychain item "Chromium Safe Storage", never your Chrome's "Chrome Safe Storage".
  If that item is already there and omni didn't make it, it doesn't start rather than
  share another app's key. A project browser an older omni kept under your Chrome's
  key doesn't start: clear the project's browser and sign in again. Practice sites still use your own Chrome, with a mock
  keychain. Chrome for Testing
  doesn't update itself: omni warns once it is 30 days old and stops keeping sign-ins
  in it at 90, until a newer omni pins a newer one. On Linux the key is in your
  keyring (Secret Service), and if no keyring answers on the session bus, the browser
  doesn't start. Only cookies are encrypted: what
  sites keep in localStorage, IndexedDB and Cache Storage, where many keep their
  sign-in, is not. `omni browser signins` lists both by site, and `omni browser
  signout` removes both, for the site and every name under it. Chrome's password
  manager and autofill are off, so the browser keeps no passwords, addresses or
  cards of its own.
- **What the browser shows is kept apart, for a week.** A page's text, a snapshot and
  a screenshot are captures. They are kept beside the session's log in omni's home,
  where commands can't read them, never in the session's folders, and the log holds a
  note in their place. After `sessions.capture_retention_days` (7 by default) they go,
  and so do the session's stored requests, which carried them to the model, even
  while the session runs or a client follows it. The session stays: its model is told
  the page is gone and can read it again, and anything that reads one of those
  requests later is told it was removed with the page. This is the one exception to
  omni keeping every request: what a page showed isn't kept for good.
- **Addresses are kept without their data.** Wherever omni writes down an address the
  browser went to, the query string and anything after `#` are left out, as tokens and
  codes travel there. The model's own words keep what it wrote.
- **Only you see the browser's captures.** A paired phone or any other client that
  isn't you on this computer gets the steps, not the captures: no page text, no
  screenshots, and every address in the session without its data. A copy of a session
  doesn't get the browser's captures either.
- **The model's own words can quote a page.** Its replies, its reasoning, its
  summaries, and the commands and edits it writes aren't captures. Anything it copied
  from a page, such as a code or a balance, is shown to whoever the session is shared
  with, and kept as long as the session (`sessions.retention_days`), not for the
  capture retention. Share a browsing session only with devices you'd show the page
  to. Lower `sessions.retention_days` to keep sessions for less time, and use
  `omni session scrub` to remove a value you know from everything omni keeps of a
  session.
- **One session at a time.** Until each project gets a browser of its own, a second
  session that wants the browser is told it's busy.

## In Claude Code and Codex

You can let a Claude Code or Codex session drive omni's browser too, for one launch:

```sh
omni --browser claude
omni --browser codex
```

The agent keeps its own browser tools, if it has any, and gets omni's as an MCP server
beside them. It's off unless you type `--browser`: no project setting, config file,
environment variable, repository file or model can turn it on, and a session a client
or another session starts never has it. It's refused when `omni.conf` turns the
browser off, as in [Set it up](#set-it-up).

- **What pages show goes to the agent's provider.** What the browser reads, finds and
  screenshots comes back to the agent as tool results, so it's sent to Anthropic or
  OpenAI as part of the conversation, under your own plan, the same as the agent's own
  browser tools' results are. omni keeps its copy apart and deletes it on time, but it
  can't take back what the agent has sent.
- **You answer in omni, never in the agent.** Every control above holds whoever calls
  the browser. A step that needs you is put to you in omni, with what it would do,
  where and with what, and only you can say yes, with `omni approve` from a terminal of
  your own. The agent's own permission prompt never decides a step: its bypass and
  auto modes, and tools you allow by name, only let the call reach omni, where it
  waits for you. omni allows the browser's tools in the agent by name for that reason,
  so you aren't asked twice. A program the agent runs can only say no.
- **Reading a page taints the session.** After that, omni's gate holds the agent's
  commands, edits and other tools until you say yes, as with the bridge.
- **It launches the way the bridge does.** omni refuses `--browser` with permission
  checks skipped or full access, keeps interactive shells and web search off for the
  whole session, and puts its gate in front of every tool, or doesn't start. It's
  refused in a recorded session too, as a recording would keep what pages showed for
  longer than a week: add `--no-record`. `--dry-run` says whether it would be on, and
  why not.
- **With the bridge on as well,** the agent's own browser and computer-use tools are
  off, as they are for any session with the bridge, and omni's browser is the one it
  uses. Without the bridge, the agent's own browser tools stay, and once the session
  is tainted they wait for you like any other tool that reaches the network.
